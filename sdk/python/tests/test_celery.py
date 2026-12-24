# SPDX-License-Identifier: Apache-2.0
"""``matura.celery`` without a server (technical specification §7.9.8). Against real workers, a real maturad and real
Valkey: scripts/e2e-routing.sh."""

import os
import uuid
from contextlib import contextmanager
from datetime import UTC, datetime, timedelta

import httpx
import pytest
import redis
from celery import Celery, _state, chain, chord, group
from celery.app.task import Context
from celery.app.task import Task as CeleryTask
from celery.exceptions import Ignore, ImproperlyConfigured, Reject, Retry

from matura import NoTenant, Principal, SyncMaturaAPI, TenantNotReady
from matura.celery import CrossTenant, JobContext, MaturaCelery, MaturaTask

A, B, C = (str(uuid.uuid4()) for _ in range(3))
ANNA = Principal.from_claims({"sub": str(uuid.uuid4()), "tid": A, "wid": str(uuid.uuid4())})


@pytest.fixture(autouse=True)
def own_tasks():
    """Celery gives a task to every app of the process: each test's tasks stay its own."""
    before = set(_state._on_app_finalizers)
    yield
    _state._on_app_finalizers.clear()
    _state._on_app_finalizers.update(before)


def failure(status: int, problem: str = "") -> httpx.HTTPStatusError:
    request = httpx.Request("POST", "http://matura")
    response = httpx.Response(status, json={"type": "urn:matura:problem:" + problem}, request=request)
    return httpx.HTTPStatusError(problem or str(status), request=request, response=response)


class API:
    app = "notes"

    def __init__(self):
        self.asked: list[str] = []
        self.failing: dict[str, Exception] = {}  # tenant -> what its credentials call raises
        self.states: dict[str, str] = {}  # tenant -> binding state; absent: the tenant does not use the app
        self.dedicated: set[str] = set()
        self.tenants = [A, B]
        self.password, self.prefix, self.down = "one", "notes:queue:", None

    def binding_credentials(self, tenant, service):
        self.asked.append(tenant)
        if tenant in self.failing:
            raise self.failing[tenant]
        return {}

    def binding(self, tenant, service):
        if tenant not in self.states:
            raise failure(404, "not-found")
        return {"state": self.states[tenant]}

    def bindings(self, tenant):
        return [{"dedicated": tenant in self.dedicated}]

    def snapshot(self, tenant=None):
        return {"tenants": self.tenants}

    def snapshot_pages(self, tenant=None, *, limit=1000):
        yield {"tenants": self.tenants[:1], "next_page": "2"}
        yield {"tenants": self.tenants[1:]}

    def app_binding_credentials(self, service):
        if self.down:
            raise self.down
        return {"type": "redis", "host": "valkey.invalid", "port": 6379, "username": "notes.queue.app",
                "password": self.password, "sslmode": "disable", "key_prefix": self.prefix,
                "expires_at": (datetime.now(UTC) + timedelta(hours=1)).isoformat()}


class Database:
    """A tenant router that knows each tenant's row of matura_tenant."""

    def __init__(self):
        self.status: dict[str, str | None] = {A: "active", B: "active"}
        self.sessions: list[JobContext] = []

    @contextmanager
    def tenant_session(self, principal):
        self.sessions.append(principal)
        status = self.status.get(principal.tenant_id)

        class Session:
            def execute(self, *_):
                return type("Result", (), {"scalar": staticmethod(lambda: status)})

        yield Session()

    def invalidate(self, tenant):
        pass


def made(api=None, **options):
    options.setdefault("broker", "queue")
    options.setdefault("results", "queue")
    return MaturaCelery("tests", api=api or API(), set_as_current=False, **options)


def message(task, **headers):
    """The request of a message as a worker makes it: custom headers are attributes of it."""
    return Context({"id": "t1", "retries": 0, **headers}, called_directly=False)


def test_publishing_takes_the_tenant_from_the_context_only():
    jobs = made()

    @jobs.task
    def work():
        return jobs.current()

    @jobs.task(tenantless=True)
    def sweep():
        return jobs.current()

    with pytest.raises(NoTenant):
        work.delay()
    with pytest.raises(NoTenant):
        jobs.send_task("elsewhere.work")
    # headers a caller writes are not a tenant
    with pytest.raises(NoTenant):
        work.apply_async(headers={"matura_tenant": B})
    with jobs.acting_for(ANNA):
        assert jobs._stamp(work, {"x": 1}) == {"x": 1, "matura_tenant": A, "matura_workspace": ANNA.workspace_id,
                                                "matura_user": ANNA.user_id}
        with pytest.raises(CrossTenant):
            work.apply_async(headers={"matura_tenant": B})
        assert jobs._stamp(sweep, {"matura_tenant": A}) == {}
    assert jobs.current() is None
    for bad in (None, "acme", Principal.from_claims({"sub": "u"})):
        with pytest.raises(NoTenant), jobs.acting_for(bad):
            pass


def test_eager_mode_runs_as_a_worker_would():
    jobs = made(database=Database())

    @jobs.task
    def who(*previous):
        return [*previous, jobs.current().tenant_id]

    @jobs.task
    def total(parts):
        return [jobs.current().tenant_id, len(parts)]

    @jobs.task
    def outer():
        return who.delay().get()

    @jobs.task(bind=True)
    def bound(self):
        with jobs.session():
            return [self.request.id is not None, jobs.current().tenant_id]

    @jobs.task(tenantless=True)
    def sweep():
        with pytest.raises(NoTenant), jobs.session():
            pass
        with pytest.raises(NoTenant):
            who.delay()
        return jobs.for_each_tenant(who)

    with jobs.eager(ANNA):
        assert who.delay().get() == [A]
        assert outer.delay().get() == [A]
        assert chain(who.s(), who.s())().get() == [[A], A]
        assert group(who.s(), who.s())().get() == [[A], [A]]
        assert chord([who.s(), who.s()], total.s())().get() == [A, 2]
        assert who.s().apply_async(link=who.s()).get() == [A]
        assert bound.delay().get() == [True, A]
        assert jobs.send_task(who.name).get() == [A]
        assert jobs.database.sessions[-1].tenant_id == A
        assert jobs.database.sessions[-1].user_id == ANNA.user_id
        assert sweep.delay().get() == 2
    with jobs.eager():
        with pytest.raises(NoTenant):
            who.delay()
    assert not jobs.conf.task_always_eager and jobs.current() is None
    assert jobs.matura_api.asked == [], "test mode asks maturad nothing"
    # a direct call is a function call in the caller's context
    with jobs.acting_for(B):
        assert who() == [B]
    with pytest.raises(AttributeError):
        who()


def test_the_worker_runs_a_task_only_for_a_tenant_that_may():
    api = API()
    database = Database()
    jobs = made(api, database=database, max_age=60.0)

    @jobs.task
    def work():
        pass

    @jobs.task(tenantless=True)
    def sweep():
        pass

    def admit(task=work, **headers):
        return jobs._admit(task, message(task, **headers))

    assert admit(matura_tenant=A.upper(), matura_user="u1") == JobContext(A, None, "u1")
    assert admit(matura_tenant=A) == JobContext(A) and api.asked == [A], "a yes is remembered"
    assert admit(sweep, matura_tenant=C) is None, "a tenantless task takes no tenant from its message"
    for headers in ({}, {"matura_tenant": ""}, {"matura_tenant": "acme"}, {"matura_tenant": [A]},
                    {"matura_tenant": A, "headers": {"matura_tenant": B}},
                    {"matura_tenant": A, "matura_user": "x" * 201}):
        with pytest.raises(Reject):
            admit(**headers)
    # dropped: suspended, unknown, not using the app, being deleted
    jobs._admission.forget(A)
    api.failing[A] = failure(409, "tenant-suspended")
    with pytest.raises(Ignore):
        admit(matura_tenant=A)
    api.failing[C] = failure(404, "not-found")
    with pytest.raises(Ignore):
        admit(matura_tenant=C)
    api.failing[C] = failure(409, "conflict")
    api.states[C] = "retiring"
    with pytest.raises(Ignore):
        admit(matura_tenant=C)
    for status in ("suspended", "deleting", "deleted"):
        database.status[B] = status
        with pytest.raises(Ignore):
            admit(matura_tenant=B)


@pytest.mark.parametrize("why", ["provisioning", "no row", "maturad down", "bad secret"])
def test_a_tenant_that_cannot_be_checked_waits_and_is_dropped_in_the_end(why, monkeypatch):
    api, database = API(), Database()
    jobs = made(api, database=database, admission_retries=2)

    @jobs.task
    def work():
        pass

    if why == "provisioning":
        api.failing[A], api.states[A] = failure(409, "conflict"), "requested"
    elif why == "no row":
        database.status[A] = None
    elif why == "maturad down":
        api.failing[A] = httpx.ConnectError("down")
    else:
        api.failing[A] = failure(401, "unauthorized")
    seen = []

    def retry(**options):
        seen.append((options["countdown"], jobs.current().tenant_id))
        return Retry()

    monkeypatch.setattr(work, "retry", retry)
    with pytest.raises(Retry):
        jobs._admit(work, message(work, matura_tenant=A))
    assert seen == [(5, A)] and jobs.current() is None
    with pytest.raises(Ignore):
        jobs._admit(work, Context(id="t", retries=2, matura_tenant=A, called_directly=False))
    with pytest.raises(TenantNotReady):
        jobs._admit(work, Context(id="t", retries=0, matura_tenant=A, called_directly=False, is_eager=True))


def test_a_yes_is_used_while_maturad_is_away_and_events_end_it():
    api = API()
    jobs = made(api, max_age=0.0)

    @jobs.task
    def work():
        pass

    jobs._admit(work, message(work, matura_tenant=A))
    api.failing[A] = httpx.ConnectError("down")
    assert jobs._admit(work, message(work, matura_tenant=A))
    jobs.handle_event({"data": {"object": "tenant", "tenant": {"id": A}}})
    work.retry = lambda **_: Retry()
    with pytest.raises(Retry):
        jobs._admit(work, message(work, matura_tenant=A))


def test_every_task_is_checked():
    jobs = made()

    class Own(CeleryTask):
        def __call__(self, *args, **kwargs):
            return ["own", super().__call__(*args, **kwargs)]

    @jobs.task(base=Own)
    def based():
        return jobs.current().tenant_id

    assert isinstance(based, MaturaTask) and isinstance(based, Own)
    with jobs.eager(A):
        assert based.delay().get() == ["own", A]

    class Plain(CeleryTask):
        name = "plain"

    with pytest.raises(TypeError):
        jobs.register_task(Plain())
    with pytest.raises(ImproperlyConfigured):
        made(task_cls=CeleryTask)
    jobs.finalize()
    assert all(isinstance(t, MaturaTask) for t in jobs.tasks.values())
    assert jobs.tasks["celery.backend_cleanup"].tenantless and not jobs.tasks["celery.starmap"].tenantless
    assert jobs.tasks["matura.for_each_tenant"].tenantless
    with jobs.eager(), pytest.raises(ValueError):
        jobs.tasks["matura.for_each_tenant"].delay("celery.backend_cleanup").get()


def test_two_apps_in_a_process_each_walk_their_own_tenants():
    one, other = API(), API()
    other.tenants = [C]
    first, second = made(one), made(other)
    first.finalize()
    seen = []

    @second.task(name="two.work")
    def work():
        seen.append(second.current().tenant_id)

    with second.eager():
        assert second.tasks["matura.for_each_tenant"].delay("two.work").get() == 1
    assert seen == [C]


def test_another_celery_apps_tasks_are_left_alone():
    plain = Celery("plain", set_as_current=False)

    @plain.task
    def work():
        return 1

    assert work.apply().get() == 1


def test_for_each_tenant_goes_on_past_a_tenant_that_cannot():
    api = API()
    api.tenants = [A, B, C]
    api.failing[B] = failure(409, "tenant-suspended")
    jobs = made(api)
    sent = []

    @jobs.task
    def work():
        pass

    def apply_async(*_, **__):
        if jobs.current().tenant_id == C:
            raise OSError("broker gone")
        sent.append(jobs.current().tenant_id)

    work.apply_async = apply_async
    assert jobs.for_each_tenant(work) == 1 and sent == [A]


def test_for_each_tenant_asks_maturad_for_the_tenants_only():
    api = API()
    api.tenants = [str(uuid.uuid4()) for _ in range(1000)]
    database = Database()
    jobs = made(api, database=database)
    sent = []

    @jobs.task
    def work():
        pass

    work.apply_async = lambda *_, **__: sent.append(jobs.current().tenant_id)
    assert jobs.for_each_tenant(work) == 1000 and sent == api.tenants
    assert api.asked == [] and database.sessions == [], "the worker checks each tenant when its task comes"


def test_dedicated_tenants_have_their_own_queue(monkeypatch):
    api = API()
    api.dedicated = {B}
    published = []
    monkeypatch.setattr(Celery, "send_task", lambda self, name, args=None, kwargs=None, **o: published.append(o))
    jobs = made(api, dedicated_queues=True)

    @jobs.task
    def work():
        pass

    for tenant in (A, B):
        with jobs.acting_for(tenant):
            jobs.send_task(work.name, exchange="celery", routing_key="celery")
    assert "queue" not in published[0] and published[0]["routing_key"] == "celery"
    assert published[1]["queue"] == f"t.{B}" and "routing_key" not in published[1] and "exchange" not in published[1]
    jobs = made(api, dedicated_queues=lambda tenant: tenant == A)
    with jobs.acting_for(A):
        jobs.send_task("elsewhere")
    assert published[2]["queue"] == f"t.{A}"


def test_the_configuration_comes_from_the_binding(monkeypatch):
    api = API()
    jobs = made(api)
    jobs.conf.broker_transport_options = {"visibility_timeout": 30, "global_keyprefix": "other:",
                                          "fanout_patterns": True}
    assert jobs.conf.accept_content == ["json"]
    with jobs.connection_for_write() as connection:
        transport = connection.transport
        channel = transport.Channel.__new__(transport.Channel)
        assert channel.global_keyprefix == "notes:queue:celery:" and channel.fanout_patterns is False
        assert transport.driver_type == "redis"
    backend = jobs.backend
    assert backend.get_key_for_task("x") == b"notes:queue:celery:celery-task-meta-x"
    client = backend.client
    arguments = client.connection_pool.connection_kwargs
    assert arguments["host"] == "valkey.invalid" and "password" not in arguments
    assert arguments["credential_provider"].get_credentials() == ("notes.queue.app", "one")
    assert made(results=None).conf.result_backend is None
    for name in ("CELERY_BROKER_URL", "CELERY_RESULT_BACKEND"):
        monkeypatch.setenv(name, "redis://elsewhere")
        with pytest.raises(ImproperlyConfigured):
            made()
        monkeypatch.delenv(name)
    with pytest.raises(ImproperlyConfigured):
        made(keyspace="a:b")


def test_the_app_login_is_asked_again_when_needed():
    api = API()
    login = made(api, max_age=60.0).matura_broker
    api.down = failure(409, "conflict")  # nobody shares the broker yet: Celery retries a connection error
    with pytest.raises(redis.exceptions.ConnectionError, match="no app binding"):
        login.current()
    api.down = None
    assert login.get_credentials() == ("notes.queue.app", "one")
    api.password = "two"
    assert login.get_credentials()[1] == "one"
    login.refused()
    assert login.get_credentials()[1] == "two"
    api.down = httpx.ConnectError("down")
    login.refused()
    assert login.get_credentials()[1] == "two", "kept while maturad is away"
    assert "two" not in repr(login)
    for prefix, why in (("{notes:queue:", "cluster"), ("other:queue:", "key prefix")):
        api = API()
        api.prefix = prefix
        with pytest.raises(ImproperlyConfigured, match=why):
            made(api).matura_broker.current()


def test_a_forked_process_does_not_share_the_parents_connections(monkeypatch):
    api = SyncMaturaAPI("http://matura.invalid", "notes", "id", "secret")
    parent = api._client
    assert api._client is parent
    monkeypatch.setattr(os, "getpid", lambda: 1)
    child = api._client
    assert child is not parent and api._client is child and not parent.is_closed
    with httpx.Client() as own:
        assert SyncMaturaAPI("http://matura.invalid", "notes", "id", "secret", client=own)._client is own
