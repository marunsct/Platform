# SPDX-License-Identifier: Apache-2.0
"""Celery for a multi-tenant app (technical specification §7.9.8): the broker and result backend from the app binding
of a ``valkey`` service, and every task run for the organisation it was published for. Needs ``pip install
matura[celery]``.

.. code-block:: python

    api = SyncMaturaAPI(url, "notes", client_id, client_secret)
    jobs = MaturaCelery("notes", api=api, broker="queue", results="queue", database=SyncTenantRouter(api))

    @jobs.task
    def count_notes() -> int:
        with jobs.session() as db:                       # the tenant's storage, scoped as in a request
            return db.scalar(select(func.count()).select_from(Note))

    with jobs.acting_for(principal):                     # in a request handler
        count_notes.delay()

A task takes its tenant from the message headers this module writes, never from its arguments. The worker runs it
only after maturad says the organisation uses the app and is not suspended or deleted.

**Who can publish chooses the tenant.** The headers are not signed: anybody who holds the broker's login (the app's
own, in the ``shared`` mode of the service) can publish a task for any organisation that uses the app, publish one
again, or revoke and inspect tasks. A tenant with a Valkey user of its own cannot reach the broker.

The module subclasses parts of kombu's Redis transport, which is why the versions of Celery and kombu are bounded.
"""

from __future__ import annotations

import itertools
import logging
import os
import re
import threading
import time
import uuid
from collections.abc import Callable, Iterator
from contextlib import contextmanager, nullcontext
from contextvars import ContextVar
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Any, ClassVar

import redis
from celery import Celery
from celery.app.task import Task
from celery.backends.redis import RedisBackend
from celery.exceptions import Ignore, ImproperlyConfigured, Reject
from celery.signals import task_postrun, task_prerun
from kombu.transport import redis as kombu_redis
from redis.credentials import CredentialProvider

from .cache import _renewing, _tls
from .placements import NoTenant, TenantError, TenantNotReady, TenantSuspended, classify, tenant_id_of

__all__ = ["CrossTenant", "JobContext", "MaturaCelery", "MaturaTask"]

log = logging.getLogger("matura.celery")

#: The message headers a task's tenant, workspace and user travel in.
TENANT_HEADER = "matura_tenant"
WORKSPACE_HEADER = "matura_workspace"
USER_HEADER = "matura_user"
_HEADERS = (TENANT_HEADER, WORKSPACE_HEADER, USER_HEADER)

#: Celery's own tasks that belong to no tenant.
_TENANTLESS_BUILTINS = ("celery.backend_cleanup",)

#: How many tenants' tasks ``for_each_tenant`` publishes over one connection to the broker.
_PUBLISHED_TOGETHER = 500

_NAME = re.compile(r"[a-z][a-z0-9_-]{0,30}")
_transports = itertools.count(1)


class CrossTenant(TenantError):
    """A task carrying one organisation's headers was published while acting for another."""

    status = 403
    problem = "cross-tenant"


@dataclass(frozen=True)
class JobContext:
    """Whom a task runs for. It has the attributes of a :class:`matura.Principal` that routing reads, but no roles or
    permissions: check those where the task is published."""

    tenant_id: str
    workspace_id: str | None = None
    user_id: str | None = None

    def headers(self) -> dict[str, str]:
        out = {TENANT_HEADER: self.tenant_id}
        if self.workspace_id:
            out[WORKSPACE_HEADER] = self.workspace_id
        if self.user_id:
            out[USER_HEADER] = self.user_id
        return out

    @classmethod
    def of(cls, principal: Any) -> JobContext:
        """From a principal, a tenant id or another context. Raises :class:`matura.NoTenant`."""
        tid = tenant_id_of(principal)
        if isinstance(principal, (str, uuid.UUID)):
            return cls(tid)
        return cls(tid, _plain(getattr(principal, "workspace_id", None)), _plain(getattr(principal, "user_id", None)))


def _plain(value: Any) -> str | None:
    """A workspace or user id fit to become a database setting."""
    if value is None or value == "":
        return None
    text = str(value)
    if len(text) > 200 or not text.isprintable():
        raise NoTenant(f"{text[:64]!r} is not a workspace or user id")
    return text


# whom the code running now acts for: set by acting_for in a request, and around every task on the worker
_current: ContextVar[JobContext | None] = ContextVar("matura_job", default=None)


def _header(request: Any, name: str) -> Any:
    """A custom header of a task request: an attribute of it on a worker, in ``headers`` when run eagerly. Two values
    that disagree are no answer."""
    nested = request.headers if isinstance(getattr(request, "headers", None), dict) else {}
    found = [v for v in (getattr(request, name, None), nested.get(name)) if v is not None]
    if len(found) == 2 and found[0] != found[1]:
        raise NoTenant(f"the task carries two values of {name}")
    return found[0] if found else None


def _context_of(request: Any) -> JobContext:
    tenant = _header(request, TENANT_HEADER)
    if not isinstance(tenant, str) or not tenant:
        raise NoTenant("the task names no organisation")
    return JobContext(tenant_id_of(tenant), _plain(_header(request, WORKSPACE_HEADER)),
                      _plain(_header(request, USER_HEADER)))


# --- the app binding -------------------------------------------------------------------------------------------------


class _AppLogin(CredentialProvider):
    """The login of a service's app binding: asked of maturad when a connection is made, kept for ``max_age`` seconds,
    asked again at once when the server refuses it, and used while maturad cannot be reached."""

    STALE = 3600.0

    def __init__(self, api: Any, app: str, service: str, max_age: float, tls: dict[str, Any]):
        self.api = api
        self.app = app
        self.service = service
        self.max_age = max_age
        self.tls = tls
        self.given = ""
        self._lock = threading.Lock()
        self._held: dict[str, Any] | None = None
        self._refresh_at = 0.0
        self._stale_until = 0.0

    def __repr__(self) -> str:
        return f"<app binding of {self.app}/{self.service}>"

    def prefix(self) -> str:
        """What every key and channel of the app starts with in this service."""
        return f"{self.app}:{self.service}:"

    def current(self) -> dict[str, Any]:
        """The credentials now. A failure to get them is a connection error, which Celery retries."""
        with self._lock:
            now = time.monotonic()
            if self._held is not None and now < self._refresh_at:
                return self._held
            try:
                answer = self.api.app_binding_credentials(self.service)
            except Exception as exc:  # noqa: BLE001 - every failure becomes one the transport retries
                _, passing = classify(self.service, exc)
                if passing and self._held is not None and now < self._stale_until:
                    log.warning("matura: cannot refresh the app binding of %r, using the one held: %s", self.service,
                                exc)
                    self._refresh_at = min(now + 5.0, self._stale_until)
                    return self._held
                self._held = None
                raise redis.exceptions.ConnectionError(
                    f"matura: no app binding of the service {self.service!r} yet (it exists once an organisation "
                    f"shares storage of it): {exc}") from exc
            self._check(answer)
            self._held = answer
            expires = answer.get("expires_at")
            left = (datetime.fromisoformat(str(expires)) - datetime.now(UTC)).total_seconds() if expires else 0.0
            left = min(max(left, 0.0), self.STALE)
            self._refresh_at, self._stale_until = now + min(self.max_age, left), now + left
            return answer

    def _check(self, answer: dict[str, Any]) -> None:
        if answer.get("type") != "redis" or not all(answer.get(k) for k in ("host", "port", "username", "password")):
            raise ImproperlyConfigured(f"matura: the service {self.service!r} is no valkey service with a login")
        prefix = str(answer.get("key_prefix") or "")
        if prefix.startswith("{"):
            raise ImproperlyConfigured(f"matura: the service {self.service!r} is on a cluster, which Celery's Redis "
                                       "transport does not support: give the broker an instance that is not one")
        if prefix != self.prefix():
            raise ImproperlyConfigured(f"matura: the app binding of {self.service!r} has the key prefix {prefix!r}, "
                                       f"not {self.prefix()!r}: is api made for this app?")

    def get_credentials(self) -> tuple[str, str]:
        c = self.current()
        self.given = c["password"]
        return (c["username"], c["password"])

    def refused(self) -> None:
        with self._lock:
            if self._held is not None and self._held["password"] == self.given:
                self._refresh_at = 0.0

    def connection(self, base: type) -> type:
        """``base`` that asks for the password again when the server refuses it."""
        return _renewing(base, self)

    def ssl(self, credentials: dict[str, Any]) -> dict[str, Any]:
        mode = str(credentials.get("sslmode") or "verify-full")
        return {} if mode == "disable" else {**_tls(mode), **self.tls}


# --- the broker ------------------------------------------------------------------------------------------------------


class _Pipeline(kombu_redis.PrefixedRedisPipeline):
    PREFIXED_SIMPLE_COMMANDS: ClassVar[list[str]] = [*kombu_redis.PrefixedRedisPipeline.PREFIXED_SIMPLE_COMMANDS, "EXISTS"]


class _Client(kombu_redis.PrefixedStrictRedis):
    # kombu leaves EXISTS (a passive queue declaration) without the prefix, which the server then refuses
    PREFIXED_SIMPLE_COMMANDS: ClassVar[list[str]] = [*kombu_redis.PrefixedStrictRedis.PREFIXED_SIMPLE_COMMANDS, "EXISTS"]

    def pipeline(self, transaction: bool = True, shard_hint: Any = None) -> Any:
        return _Pipeline(self.connection_pool, self.response_callbacks, transaction, shard_hint,
                         global_keyprefix=self.global_keyprefix)


def _transport(login: _AppLogin, keyprefix: str) -> str:
    """kombu's Redis transport for one app binding.

    It differs in three ways: the address and login come from the binding; every key and channel starts with
    ``keyprefix``; and fanout channels (remote control, events) are subscribed by name. kombu subscribes them as
    patterns, and Valkey lets a user subscribe to a pattern only when it is the user's whole channel pattern.
    """

    class Channel(kombu_redis.Channel):
        # properties, so that no transport option can take the prefix or the plain channel names away
        global_keyprefix = property(lambda self: keyprefix, lambda self, value: None)
        fanout_patterns = property(lambda self: False, lambda self, value: None)

        def _get_client(self) -> Any:
            super()._get_client()  # its check of the redis-py version
            return lambda *args, **kwargs: _Client(*args, global_keyprefix=keyprefix, **kwargs)

        def _connparams(self, asynchronous: bool = False) -> dict[str, Any]:
            c = login.current()
            at = self.connection.client
            at.hostname, at.port, at.ssl = c["host"], int(c["port"]), login.ssl(c) or False
            params = super()._connparams(asynchronous=asynchronous)
            params.pop("username", None)
            params.pop("password", None)
            params["credential_provider"] = login
            params["connection_class"] = login.connection(params["connection_class"])
            return params

        def _subscribe(self) -> None:
            topics = [t for queue in self.active_fanout_queues for t in self._get_subscribe_topics(queue)]
            if not topics:
                return
            client = self.subclient
            if client.connection._sock is None:
                client.connection.connect()
            self._in_listen = client.connection
            client.subscribe(*topics)

        def _unsubscribe_from(self, queue: str) -> None:
            client = self.subclient
            if client.connection and client.connection._sock:
                client.unsubscribe(*self._get_subscribe_topics(queue))

    # given to Celery by name: it reports the transport in ``inspect stats``, which carries JSON only
    name = f"_Transport{next(_transports)}"
    globals()[name] = type(name, (kombu_redis.Transport,), {"Channel": Channel})
    return f"{__name__}:{name}"


class _Results(RedisBackend):
    """Celery's Redis result backend on one app binding: ``app.matura_results`` is its login."""

    def _add_global_keyprefix(self) -> None:
        prefix = self.app.matura_results_prefix
        self.task_keyprefix = f"{prefix}{type(self).task_keyprefix}"
        self.group_keyprefix = f"{prefix}{type(self).group_keyprefix}"
        self.chord_keyprefix = f"{prefix}{type(self).chord_keyprefix}"

    def _create_client(self, **params: Any) -> Any:
        login: _AppLogin = self.app.matura_results
        c = login.current()
        tls = login.ssl(c)
        for key in ("username", "password"):
            params.pop(key, None)
        base = redis.SSLConnection if tls else redis.Connection
        params.update(tls, host=c["host"], port=int(c["port"]), credential_provider=login,
                      connection_class=login.connection(base))
        return super()._create_client(**params)


# --- admission -------------------------------------------------------------------------------------------------------


class _Dropped(Exception):
    """The task must not run, now or later."""


class _Later(Exception):
    """Whether the task may run cannot be said yet."""


class _Admission:
    """Whether an organisation's tasks may run: it has a binding of the broker service that gets credentials (it uses
    the app and is not suspended or deleted), and with a database router its ``matura_tenant`` row does not say
    otherwise. A yes is remembered for ``max_age`` seconds, and used while maturad cannot be reached."""

    STALE = 3600.0

    def __init__(self, api: Any, service: str, database: Any, max_age: float):
        self.api = api
        self.service = service
        self.database = database
        self.max_age = max_age
        self._lock = threading.Lock()
        self._allowed: dict[str, tuple[float, float]] = {}  # tenant -> (ask again, give up) in monotonic seconds

    def forget(self, tenant: str) -> None:
        with self._lock:
            self._allowed.pop(tenant, None)

    def check(self, context: JobContext) -> None:
        """Return when the tenant's tasks may run; raise :class:`_Dropped` or :class:`_Later` otherwise."""
        tid, now = context.tenant_id, time.monotonic()
        with self._lock:
            held = self._allowed.get(tid)
        if held and now < held[0]:
            return
        try:
            self._ask(tid)
            if self.database is not None:
                self._row(context)
        except (_Dropped, _Later):
            self.forget(tid)
            raise
        except TenantSuspended as exc:
            self.forget(tid)
            raise _Dropped(f"the organisation is suspended: {exc.detail}") from exc
        except Exception as exc:  # noqa: BLE001 - what cannot be checked is not run now
            verdict, passing = classify(tid, exc)
            if isinstance(verdict, TenantSuspended):
                self.forget(tid)
                raise _Dropped(f"the organisation is suspended: {verdict.detail}") from exc
            if passing and held and now < held[1]:
                log.warning("matura: cannot check organisation %s, going by the last answer: %s", tid, exc)
                with self._lock:
                    self._allowed[tid] = (min(now + 5.0, held[1]), held[1])
                return
            self.forget(tid)
            raise _Later(str(exc)) from exc
        with self._lock:
            self._allowed[tid] = (now + self.max_age, now + self.STALE)

    def _ask(self, tid: str) -> None:
        try:
            self.api.binding_credentials(tid, self.service)
        except Exception as exc:
            verdict, _ = classify(tid, exc)
            if not isinstance(verdict, TenantNotReady):
                raise
            # not ready now, or never again?
            try:
                state = str(self.api.binding(tid, self.service).get("state"))
            except Exception as again:
                if getattr(getattr(again, "response", None), "status_code", None) == 404:
                    raise _Dropped("the organisation does not use the app") from again
                raise
            if state in ("retiring", "deleted"):
                raise _Dropped(f"the organisation is being deleted (binding {state})") from exc
            raise _Later(verdict.detail) from exc

    def _row(self, context: JobContext) -> None:
        from sqlalchemy import text

        with self.database.tenant_session(context) as db:
            status = db.execute(text("SELECT status FROM matura_tenant WHERE id = :id"),
                                {"id": context.tenant_id}).scalar()
        if status in ("suspended", "deleting", "deleted"):
            raise _Dropped(f"matura_tenant says the organisation is {status}")
        if status is None:
            raise _Later("matura_tenant has no row for the organisation yet")


# --- tasks and the app -----------------------------------------------------------------------------------------------


class MaturaTask(Task):
    """The base of every task of a :class:`MaturaCelery`. ``tenantless=True`` declares a task that belongs to no
    tenant: it may be published without one, and runs without one whatever its message says."""

    tenantless = False

    def __call__(self, *args: Any, **kwargs: Any) -> Any:
        request = self.request
        if request.called_directly:  # an ordinary function call, in the caller's context
            return super().__call__(*args, **kwargs)
        context = self.app._admit(self, request)
        token = _current.set(context)
        try:
            following = super().__call__
            if getattr(following, "__func__", None) is Task.__call__:
                # Task.__call__ would hide the message's request from the task when it runs eagerly
                return self.run(*args, **kwargs)
            return following(*args, **kwargs)
        finally:
            _current.reset(token)

    def apply_async(self, args: Any = None, kwargs: Any = None, *rest: Any, **options: Any) -> Any:
        if not self.app.conf.task_always_eager:
            return super().apply_async(args, kwargs, *rest, **options)  # send_task adds the headers
        if rest:
            raise TypeError("give apply_async's further options by name")
        options["headers"] = self.app._stamp(self, options.get("headers"))
        return self.apply(args, kwargs, **options)

    def apply(self, args: Any = None, kwargs: Any = None, *rest: Any, **options: Any) -> Any:
        options["headers"] = self.app._stamp(self, options.get("headers"))
        return super().apply(args, kwargs, *rest, **options)


# The context is set around the whole of a task's trace, so that what Celery publishes after the body (the next of a
# chain, callbacks, errbacks, a chord's body) belongs to the same tenant. Enforcement is in MaturaTask.__call__:
# Celery logs and ignores what a signal handler raises.
@task_prerun.connect(weak=False)
def _enter(task: Any = None, **_: Any) -> None:
    if not isinstance(task, MaturaTask):
        return
    context = None
    if not task.tenantless:
        try:
            context = _context_of(task.request)
        except TenantError:
            pass
    task.request._matura_token = _current.set(context)


@task_postrun.connect(weak=False)
def _leave(task: Any = None, **_: Any) -> None:
    if isinstance(task, MaturaTask):
        token = getattr(task.request, "_matura_token", None)
        if token is not None:
            _current.reset(token)


class MaturaCelery(Celery):
    """A Celery application whose broker, results and task context come from Matura.

    :param api: a :class:`matura.SyncMaturaAPI` of the app.
    :param broker: the ``valkey`` service whose app binding holds the queues. Its manifest needs the ``shared`` mode
        and ``manager: platform``.
    :param results: the ``valkey`` service of the result backend, the same or another; ``None`` for none.
    :param database: a :class:`matura.db.SyncTenantRouter`, for :meth:`session`. With it the worker also reads the
        organisation's row of ``matura_tenant`` before a task (``check_contract=False`` for an app that keeps no
        contract tables).
    :param keyspace: what the Celery keys are called inside the services' key space; two Celery applications that
        share a service need two.
    :param dedicated_queues: ``True`` publishes the tasks of a tenant with a dedicated binding to the queue
        ``t.<tenant id>``; start a worker for each (``-Q t.<tenant id>``), or its tasks wait. A function of the tenant
        id decides itself.
    :param max_age: how long, in seconds, a login and a worker's "this tenant may run" are trusted.
    :param admission_retries: how often a task whose tenant cannot be checked yet is put back, with growing delays up
        to 5 minutes, before it is dropped. These count as retries of the task.
    :param tls: further redis-py TLS arguments, for example ``{"ssl_ca_certs": path}``.

    Other arguments go to :class:`celery.Celery`. Only JSON is accepted.
    """

    def __init__(self, main: str | None = None, *, api: Any, broker: str, results: str | None = None,
                 database: Any = None, check_contract: bool = True, keyspace: str = "celery",
                 dedicated_queues: bool | Callable[[str], bool] = False, max_age: float = 60.0,
                 admission_retries: int = 20, tls: dict[str, Any] | None = None, **celery: Any):
        for name in ("CELERY_BROKER_URL", "CELERY_BROKER_READ_URL", "CELERY_BROKER_WRITE_URL",
                     "CELERY_RESULT_BACKEND"):
            if os.environ.get(name):
                raise ImproperlyConfigured(f"matura: unset {name}, which would replace the app binding")
        if not _NAME.fullmatch(keyspace):
            raise ImproperlyConfigured("matura: keyspace is a lower-case letter followed by letters, digits, _ or -")
        task_cls = celery.pop("task_cls", MaturaTask)
        if not (isinstance(task_cls, type) and issubclass(task_cls, MaturaTask)):
            raise ImproperlyConfigured("matura: task_cls must be a subclass of MaturaTask")
        super().__init__(main, task_cls=task_cls, **celery)
        app = getattr(api, "app", None)
        if not app:
            raise ImproperlyConfigured("matura: api must name its app (matura.SyncMaturaAPI)")
        self.matura_api = api
        self.database = database
        self.matura_broker = _AppLogin(api, app, broker, max_age, dict(tls or {}))
        self.matura_results = _AppLogin(api, app, results, max_age, dict(tls or {})) if results else None
        self.matura_results_prefix = f"{app}:{results}:{keyspace}:" if results else ""
        self.admission_retries = admission_retries
        self._admission = _Admission(api, broker, database if check_contract else None, max_age)
        self._dedicated = dedicated_queues
        self._dedicated_seen: dict[str, tuple[float, bool]] = {}
        self._max_age = max_age
        self._testing = False
        # the address is a placeholder: the transport and the backend ask the binding where to connect
        self.conf.update(
            broker_url=f"redis://{broker}.{app}.matura.invalid:6379/0",
            broker_transport=_transport(self.matura_broker, f"{app}:{broker}:{keyspace}:"),
            result_backend=(f"{__name__}:_Results+redis://{results}.{app}.matura.invalid:6379/0" if results else None),
            broker_connection_retry_on_startup=True,
            task_serializer="json", result_serializer="json", event_serializer="json", accept_content=["json"],
            result_accept_content=["json"],
        )

        def for_each_tenant(name: str, args: list[Any] | None = None, kwargs: dict[str, Any] | None = None) -> int:
            if name not in self.tasks or self.tasks[name].tenantless:
                raise ValueError(f"{name!r} is no task of this app that runs for a tenant")
            return self.for_each_tenant(self.tasks[name], args, kwargs)

        # not shared: Celery would otherwise give another app of the process this one's closure
        self.task(for_each_tenant, name="matura.for_each_tenant", tenantless=True, shared=False)

    # --- registration: every task is a MaturaTask ---

    def _task_from_fun(self, fun: Any, name: str | None = None, base: type | None = None, bind: bool = False,
                       **options: Any) -> Any:
        base = base or self.Task
        if not issubclass(base, MaturaTask):  # a base class of the app's own keeps what it does, behind the check
            base = type(base.__name__, (MaturaTask, base), {"__module__": base.__module__})
        if (name or self.gen_task_name(fun.__name__, fun.__module__)) in _TENANTLESS_BUILTINS:
            options["tenantless"] = True
        return super()._task_from_fun(fun, name=name, base=base, bind=bind, **options)

    def register_task(self, task: Any, **options: Any) -> Any:
        cls = task if isinstance(task, type) else type(task)
        if not issubclass(cls, MaturaTask):
            raise TypeError(f"matura: {cls.__name__} must subclass MaturaTask, or its tenant would not be checked")
        return super().register_task(task, **options)

    # --- context ---

    @staticmethod
    def current() -> JobContext | None:
        """Whom the code running now acts for: in a task its tenant, elsewhere what :meth:`acting_for` set."""
        return _current.get()

    @contextmanager
    def acting_for(self, principal: Any) -> Iterator[JobContext]:
        """Publish tasks for this principal's tenant (or a tenant id) inside the block."""
        context = JobContext.of(principal)
        token = _current.set(context)
        try:
            yield context
        finally:
            _current.reset(token)

    @contextmanager
    def session(self) -> Iterator[Any]:
        """A database session routed and scoped to the current tenant: ``database.tenant_session``."""
        context = _current.get()
        if context is None:
            raise NoTenant("no organisation: a tenantless task has no tenant's data")
        if self.database is None:
            raise ImproperlyConfigured("matura: MaturaCelery was made without database=")
        with self.database.tenant_session(context) as db:
            yield db

    def handle_event(self, event: dict[str, Any]) -> None:
        """Give Matura events received in a worker's process to this: they take effect at once there."""
        from .placements import event_tenant

        data = event.get("data") or {}
        tid = event_tenant(event)
        if tid is None and data.get("object") == "binding" and isinstance(data.get("binding"), dict):
            tid = str(data["binding"].get("tenant_id") or "") or None
        if tid:
            self._admission.forget(tid)
            self._dedicated_seen.pop(tid, None)
            if self.database is not None:
                self.database.invalidate(tid)

    # --- publishing ---

    def _stamp(self, task: Any, headers: dict[str, Any] | None, tenantless: bool = False) -> dict[str, Any]:
        """The headers a message is published with: the current tenant's, never what the caller put there."""
        out = dict(headers or {})
        given = out.get(TENANT_HEADER)
        for name in _HEADERS:
            out.pop(name, None)
        if tenantless or getattr(task, "tenantless", False):
            return out
        context = _current.get()
        name = getattr(task, "name", task)
        if context is None:
            raise NoTenant(f"the task {name} was published without an organisation: publish it inside "
                           "acting_for(principal), or declare it tenantless=True")
        if given is not None and given != context.tenant_id:
            raise CrossTenant(context.tenant_id, f"the task {name} carries the headers of organisation {given}")
        out.update(context.headers())
        return out

    def send_task(self, name: str, args: Any = None, kwargs: Any = None, *rest: Any, **options: Any) -> Any:
        if rest:
            raise TypeError("give send_task's further options by name")
        tenantless = bool(options.pop("tenantless", False))
        task = options.get("task_type") or self._tasks.get(name)
        if task is None and name in _TENANTLESS_BUILTINS:
            tenantless = True
        headers = self._stamp(task if task is not None else name, options.get("headers"), tenantless)
        options["headers"] = headers
        if self._testing:
            for unused in ("task_type", "connection", "producer", "publisher", "router", "queue"):
                options.pop(unused, None)
            return self.tasks[name].apply(args, kwargs, **options)
        tid = headers.get(TENANT_HEADER)
        if tid and self._dedicated and self._is_dedicated(tid):
            for replaced in ("exchange", "routing_key", "exchange_type"):
                options.pop(replaced, None)
            options["queue"] = f"t.{tid}"
        return super().send_task(name, args, kwargs, **options)

    def _is_dedicated(self, tid: str) -> bool:
        if callable(self._dedicated):
            return bool(self._dedicated(tid))
        now = time.monotonic()
        held = self._dedicated_seen.get(tid)
        if held and now < held[0]:
            return held[1]
        try:
            answer = any(b.get("dedicated") for b in self.matura_api.bindings(tid))
        except Exception as exc:  # noqa: BLE001
            _, passing = classify(tid, exc)
            if passing and held:
                return held[1]
            raise  # a dedicated tenant's task must not go to the shared workers because nobody could say
        self._dedicated_seen[tid] = (now + self._max_age, answer)
        return answer

    def for_each_tenant(self, task: Any, args: Any = None, kwargs: Any = None, **options: Any) -> int:
        """Publish ``task`` once for every organisation that uses the app; returns how many. It asks maturad for the
        list only: whether an organisation may run it now (it may be suspended) the worker decides when the task comes.
        One tenant's failure is logged and does not stop the others. For a periodic task, let beat publish the built-in
        ``matura.for_each_tenant`` with the task's name::

            jobs.conf.beat_schedule = {"digest": {"task": "matura.for_each_tenant", "schedule": 3600.0,
                                                  "args": ["app.tasks.digest"]}}
        """
        tenants = [t for page in self.matura_api.snapshot_pages() for t in page.get("tenants") or []]
        return sum(self._publish(task, tenants[at:at + _PUBLISHED_TOGETHER], args, kwargs, options)
                   for at in range(0, len(tenants), _PUBLISHED_TOGETHER))

    def _publish(self, task: Any, tenants: list[str], args: Any, kwargs: Any, options: dict[str, Any]) -> int:
        """Publish ``task`` for each of these tenants, over one connection; returns for how many."""
        published = 0
        own = self._testing or self.conf.task_always_eager or options.get("producer") or options.get("connection")
        with nullcontext() if own else self.producer_or_acquire() as producer:
            together = {"producer": producer} if producer is not None else {}
            for tid in tenants:
                try:
                    with self.acting_for(tid):
                        task.apply_async(args, kwargs, **options, **together)
                    published += 1
                except Exception:  # noqa: BLE001
                    log.exception("matura: %s could not be published for organisation %s", task.name, tid)
        return published

    # --- running ---

    def _admit(self, task: MaturaTask, request: Any) -> JobContext | None:
        """Whom the message ``request`` runs ``task`` for, or an exception that keeps it from running."""
        if task.tenantless:
            return None
        try:
            context = _context_of(request)
        except TenantError as exc:
            log.error("matura: task %s[%s] refused: %s", task.name, request.id, exc.detail)
            raise Reject(exc.detail, requeue=False) from exc
        if self._testing:
            return context
        try:
            self._admission.check(context)
        except _Dropped as exc:
            log.warning("matura: task %s[%s] of organisation %s dropped: %s", task.name, request.id,
                        context.tenant_id, exc)
            raise Ignore from exc
        except _Later as exc:
            tried = request.retries or 0
            if tried >= self.admission_retries or request.is_eager:
                if request.is_eager:
                    raise TenantNotReady(context.tenant_id, str(exc)) from exc
                log.error("matura: task %s[%s] of organisation %s dropped after %d attempts: %s", task.name,
                          request.id, context.tenant_id, tried, exc)
                raise Ignore from exc
            delay = min(5 * 2 ** min(tried, 10), 300)
            log.warning("matura: task %s[%s] of organisation %s waits %ds: %s", task.name, request.id,
                        context.tenant_id, delay, exc)
            token = _current.set(context)
            try:
                raise task.retry(countdown=delay, max_retries=self.admission_retries) from exc
            finally:
                _current.reset(token)
        log.info("matura: task %s[%s] runs for organisation %s", task.name, request.id, context.tenant_id)
        return context

    # --- tests ---

    @contextmanager
    def eager(self, principal: Any = None) -> Iterator[None]:
        """Test mode: inside the block tasks run at once, in this process, without a broker and without asking maturad
        about their tenant. Give a fake principal to act for. Publishing rules are as outside it."""
        before = (self.conf.task_always_eager, self.conf.task_eager_propagates, self._testing)
        self.conf.task_always_eager = self.conf.task_eager_propagates = True
        self._testing = True
        try:
            if principal is None:
                yield
            else:
                with self.acting_for(principal):
                    yield
        finally:
            self.conf.task_always_eager, self.conf.task_eager_propagates, self._testing = before
