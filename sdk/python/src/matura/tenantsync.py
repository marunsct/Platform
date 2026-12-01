# SPDX-License-Identifier: Apache-2.0
"""Keeping the contract tables current in every tenant's storage (technical specification §7.8, contract §7).

In ``schema`` and ``database`` mode the ``matura_*`` tables live in each tenant's storage, so one feed has many
destinations. :class:`TenantSync` takes every change, from the feed or a webhook, to the storage of the tenant it is
about, as the role that owns the tables. Needs the ``sqlalchemy`` extra and ``asyncpg``.

- Each storage keeps its own place in the feed (``matura_sync_cursor``, stream ``changes``). It moves only when every
  change up to it is in that storage, so a storage that cannot be written (unreachable, suspended, not migrated, a
  hook that fails) gets the same changes again later, and holds nobody else back.
- A storage without that place, and a tenant a storage has no full copy of (stream ``copy:<tenant>``, which names
  where the copy was made, so storage that moved is copied again), gets the tenant's snapshot.
- A change is written only to the storage of the tenant it names, and a tenant's own storage that holds another
  tenant's rows is refused.
- Webhooks are acknowledged even when a storage cannot be written: :meth:`TenantSync.catch_up` brings it up to date.
  Run it at start-up and at least hourly.
"""

from __future__ import annotations

import asyncio
import contextlib
import hashlib
import logging
import time
import uuid
from collections.abc import AsyncIterator, Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import Any

import httpx
from sqlalchemy import make_url, text
from sqlalchemy.exc import DBAPIError
from sqlalchemy.ext.asyncio import AsyncConnection, create_async_engine
from sqlalchemy.pool import NullPool

from .contract import PRUNE_BATCH, Contract, listed_in
from .db import engine_arguments
from .feed import PRUNE_BATCHES, PRUNE_EVERY, CursorExpired, MaturaAPI, snapshot_events
from .logins import log_in_again
from .placements import Credentials, RoutingError, TenantError, classify

__all__ = ["TenantSync", "SyncReport"]

log = logging.getLogger("matura.sync")

SERVING = ("provisioned", "migrating", "ready")
#: Objects whose rows belong to one tenant: an event or snapshot row of these without a tenant is refused.
TENANT_ROWS = ("tenant", "workspace", "membership", "grant", "placement")
#: Changes every storage of the app gets.
APP_WIDE = ("app_role", "app_manifest")


@dataclass
class SyncReport:
    """What :meth:`TenantSync.catch_up` or :meth:`TenantSync.apply` did.

    ``applied`` counts writes of new events (one event written to three storages counts three times). ``copied`` lists
    tenants whose storage got a full copy. ``waiting`` and ``failed`` map a tenant to why its storage is behind: it
    cannot be written now (not ready, suspended), or writing it failed. Both are tried again by the next catch-up.
    ``retiring`` lists the tenants being deleted: delete their data and confirm with ``placement_deleted``.
    """

    applied: int = 0
    copied: list[str] = field(default_factory=list)
    waiting: dict[str, str] = field(default_factory=dict)
    failed: dict[str, str] = field(default_factory=dict)
    retiring: list[str] = field(default_factory=list)
    # some tenant's storage could not be looked up: it may be any shared one, so none of those moves its place
    _unlocated: bool = field(default=False, repr=False)

    @property
    def ok(self) -> bool:
        """Nothing failed (some storages may be waiting)."""
        return not self.failed


@dataclass(eq=False)
class _Storage:
    key: str  # where it is; never holds a secret
    shared: bool
    schema: str | None = None
    url: Any = None  # app-managed storage
    members: dict[str, str] = field(default_factory=dict)  # tenant -> placement state
    credentials: Credentials | None = None
    # the state of one run
    floor: int = 0  # changes at or before this are already here
    safe: int = 0  # every change at or before this is here
    saved: int = 0
    stopped: bool = False  # nothing more is written in this run
    dirty: bool = False  # a tenant failed: the place in the feed no longer moves
    blocked: set[str] = field(default_factory=set)
    lazy: bool = False  # found during the run: its place in the feed is left alone


def _canonical(value: Any) -> str | None:
    try:
        return str(uuid.UUID(str(value)))
    except ValueError:
        return None


def _scope(event: dict[str, Any]) -> tuple[str, str | None]:
    """Where an event belongs: ``("tenant", id)``, ``("user", id)``, ``("app", None)`` or ``("none", None)``. Raises
    :class:`RoutingError` for an event whose tenant is missing or contradicts itself: it is written nowhere."""
    data = event.get("data") or {}
    obj = data.get("object") or ""
    payload = data.get(obj) if obj else None
    payload = payload if isinstance(payload, dict) else {}
    envelope = event.get("tenantid")
    if obj in APP_WIDE:
        return "app", None
    if obj == "user":
        user = _canonical(payload.get("id"))
        return ("user", user) if user else ("none", None)
    named = payload.get("id" if obj == "tenant" else "tenant_id")
    tenant = _canonical(named) if named else None
    outer = _canonical(envelope) if envelope else None
    if (named and tenant is None) or (tenant and outer and tenant != outer):
        raise RoutingError(f"event {event.get('id')}: its tenant is unreadable or contradicts the envelope's")
    if obj in TENANT_ROWS and tenant is None:
        raise RoutingError(f"event {event.get('id')}: the {obj} names no tenant")
    tenant = tenant or outer
    return ("tenant", tenant) if tenant else ("none", None)


def _check_page(tenant: str, snap: dict[str, Any], members: set[str | None]) -> dict[str, Any]:
    """A page of a tenant's snapshot holds that tenant's rows and nothing else. ``members`` collects the users whose
    memberships the pages so far held; a user who is not among them is left out (memberships come before users, so this
    is someone who joined while the pages were read, whom the feed brings)."""
    rows = [(snap.get("tenant"), "id"), (snap.get("placement"), "tenant_id")]
    rows += [(r, "tenant_id") for k in ("workspaces", "memberships", "grants") for r in snap.get(k) or []]
    for row, key in rows:
        if row and _canonical(row.get(key)) != tenant:
            raise RoutingError(f"the snapshot of tenant {tenant} holds another tenant's rows")
    members.update(_canonical(m.get("user_id")) for m in snap.get("memberships") or [])
    return {**snap, "users": [u for u in snap.get("users") or [] if _canonical(u.get("id")) in members]}


def _why(exc: BaseException) -> str:
    lines = str(exc).strip().splitlines()
    return f"{type(exc).__name__}: {lines[0][:300]}" if lines else type(exc).__name__


def _broken(exc: BaseException) -> bool:
    """Whether the storage itself failed, rather than one change."""
    if isinstance(exc, DBAPIError):
        return exc.connection_invalidated
    return isinstance(exc, (OSError, TimeoutError, asyncio.TimeoutError))


class _Unavailable(Exception):
    pass


class TenantSync:
    """Keeps the contract tables of every tenant's storage current. Make one per process.

    ``contract`` carries the app's hooks: they run in the transaction of the storage being written, once for each
    storage that gets the event (a change of the app's roles reaches every storage). ``app_managed`` maps the placement
    of storage the app created itself to its database URL, as for :class:`matura.migrate.Migrator`. ``on_event`` gets
    every event read, written or not (for ``TenantRouter.handle_event``); an event may be seen again.

    ``timeout`` bounds each storage's work in a catch-up, ``webhook_timeout`` the whole of one webhook (Matura waits
    10 seconds), and a storage that failed is left to the catch-up for ``retry_after`` seconds. ``concurrency`` is how
    many storages are worked on at once.
    """

    def __init__(self, api: MaturaAPI, contract: Contract, *, revocations: Any = None,
                 app_managed: Callable[[dict[str, Any]], Any] | None = None, driver: str = "postgresql+asyncpg",
                 engine_options: dict[str, Any] | None = None,
                 on_event: Callable[[dict[str, Any]], Any] | None = None, concurrency: int = 8,
                 timeout: float = 30.0, webhook_timeout: float = 5.0, retry_after: float = 30.0):
        self.api = api
        self.contract = contract
        self.revocations = revocations
        self.app_managed = app_managed
        self.driver = driver
        self.engine_options = dict(engine_options or {})
        self.on_event = on_event
        self.timeout = timeout
        self.webhook_timeout = webhook_timeout
        self.retry_after = retry_after
        self._slots = asyncio.Semaphore(max(1, concurrency))
        self._credentials: dict[str, Credentials] = {}  # by storage key
        self._shared: dict[str, set[str]] = {}  # shared storage key -> tenants seen in it
        self._down: dict[str, float] = {}  # storage key -> leave it alone until then (webhooks only)
        self._pruned: float | None = None  # when the storages' matura_inbox was last pruned (monotonic)

    # --- finding the storages ----------------------------------------------------------------------------------------

    async def _place(self, tenant: str, storages: dict[str, _Storage], report: SyncReport) -> _Storage | None:
        """The storage of a tenant, added to ``storages``; None when it has none that may be written."""
        try:
            placement = await self.api.placement(tenant)
            if _canonical(placement.get("tenant_id")) != tenant:
                raise RoutingError(f"maturad answered with another tenant's placement when asked for {tenant}")
            state, mode = str(placement.get("state") or ""), str(placement.get("mode") or "")
            managed = placement.get("manager") == "platform"
            if state == "deleted":
                return None
            if state == "retiring":
                report.retiring.append(tenant)
                if managed and mode != "shared":  # Matura drops this storage; there is nothing to keep current
                    return None
            elif state not in SERVING:
                report.waiting[tenant] = f"placement {state or 'unknown'}"
                return None
            shared = mode == "shared"
            if managed:
                database, schema = placement.get("database_name"), placement.get("schema_name") or None
                if state == "retiring" and not database:  # deleted before it had storage: nothing is anywhere
                    return None
                if mode not in ("shared", "schema", "database") or not database or (mode == "schema" and not schema):
                    raise RoutingError(f"tenant {tenant}'s placement does not say where its storage is")
                key = f"platform/{placement.get('db_server_id')}/{database}/{schema or ''}"
                url = None
            else:
                url = self.app_managed(placement) if self.app_managed else None
                if url is None:
                    report.waiting[tenant] = "app-managed storage: no app_managed URL for it"
                    return None
                url = make_url(url)
                schema = placement.get("schema_name") or None if mode == "schema" else None
                where = url.render_as_string(hide_password=True) + "/" + (schema or "")
                key = "app/" + hashlib.sha256(where.encode()).hexdigest()
        except Exception as exc:  # noqa: BLE001 - one tenant's failure must not stop the others
            self._refused(tenant, exc, report)
            report._unlocated = True
            return None
        storage = storages.get(key)
        if storage is None:
            storage = storages[key] = _Storage(key, shared, schema, url)
        elif not (shared and storage.shared) and tenant not in storage.members:
            # two tenants whose storage should be their own resolve to one: neither is written
            for other in [*storage.members, tenant]:
                report.failed[other] = "two tenants that need storage of their own resolve to the same one"
            storage.stopped = True
        storage.members[tenant] = state
        if shared:
            self._shared.setdefault(key, set()).add(tenant)
        return storage

    def _refused(self, tenant: str, exc: Exception, report: SyncReport) -> None:
        verdict = classify(tenant, exc)[0] if isinstance(exc, httpx.HTTPError) else None
        if isinstance(verdict, TenantError):
            report.waiting[tenant] = f"{verdict.problem}: {verdict.detail}"
        else:
            report.failed[tenant] = _why(exc)

    async def _authorise(self, storage: _Storage, *, held: bool = False) -> None:
        """The owner credentials of platform-managed storage. ``held`` uses those already held while they are valid."""
        if storage.url is not None:
            return
        kept = self._credentials.get(storage.key)
        if kept is not None and (kept.expires_at is None or kept.expires_at <= datetime.now(UTC)):
            kept = None
        if held and kept is not None:
            storage.credentials = kept
            return
        # any tenant of shared storage will do: its roles are common to them. A suspended one gets none.
        tenants = [t for t, state in storage.members.items() if state in SERVING]
        tenants += sorted(self._shared.get(storage.key, set()) - set(storage.members)) if storage.shared else []
        failure: Exception | None = None
        for tenant in tenants:
            try:
                answer = Credentials.from_response(tenant, await self.api.credentials(tenant, migrate=True))
                _check_credentials(storage, tenant, answer)
            except Exception as exc:  # noqa: BLE001
                failure = exc
                continue
            storage.credentials = self._credentials[storage.key] = answer
            return
        if kept is not None and (storage.shared or (failure is not None and classify(tenants[0], failure)[1])):
            storage.credentials = kept  # shared: the roles stay usable while one tenant is suspended
            return
        if failure is None:
            raise _Unavailable("no tenant of this storage can be asked for its credentials")
        raise failure

    # --- one storage -------------------------------------------------------------------------------------------------

    @contextlib.asynccontextmanager
    async def _connect(self, storage: _Storage) -> AsyncIterator[AsyncConnection]:
        if storage.url is not None:
            url, kwargs = storage.url, dict(self.engine_options)
        else:
            assert storage.credentials is not None
            url, kwargs = engine_arguments(storage.credentials, self.driver, "matura-sync", self.engine_options)
        engine = create_async_engine(url, poolclass=NullPool, **kwargs)
        if storage.url is None:
            async def renew(_refused: str) -> str:
                self._credentials.pop(storage.key, None)
                await self._authorise(storage)
                assert storage.credentials is not None
                return storage.credentials.password

            log_in_again(engine, renew)
        try:
            async with engine.connect() as connection:
                yield connection
        finally:
            await engine.dispose()

    @contextlib.asynccontextmanager
    async def _transaction(self, connection: AsyncConnection, storage: _Storage) -> AsyncIterator[None]:
        """A transaction that is sure to be in the storage meant: the tenant's schema, and for storage that is one
        tenant's own, no other tenant's rows."""
        async with connection.begin():
            if connection.dialect.name == "postgresql":
                # the tenant's role, and so its plan's limits, may be the one writing
                await connection.execute(text("SELECT set_config('idle_in_transaction_session_timeout', '0', true)"))
                table = "matura_sync_cursor"
                if storage.schema:
                    quoted = '"' + storage.schema.replace('"', '""') + '"'
                    await connection.execute(text("SELECT set_config('search_path', :p, true)"),
                                             {"p": quoted + ", public"})
                    table = quoted + "." + table
                found = await connection.execute(text("SELECT to_regclass(:t) IS NOT NULL"), {"t": table})
                if not found.scalar_one():
                    raise _Unavailable("the contract tables are not there yet: migrate the storage")
            if not storage.shared:
                only = next(iter(storage.members))
                other = await connection.execute(text("SELECT id FROM matura_tenant WHERE id <> :id LIMIT 1"),
                                                 {"id": self.contract._d.id(only)})
                if other.first() is not None:
                    raise RoutingError(f"the storage of tenant {only} holds another tenant's rows: nothing is written")
            yield

    async def _snapshot_pages(self, tenant: str) -> AsyncIterator[dict[str, Any]]:
        """The pages of the tenant's state, each checked to be its own; none when it has turned the app off."""
        members: set[str | None] = set()
        try:
            async for page in self.api.snapshot_pages(tenant):
                if page.get("app_status") == "disabled":
                    return
                yield _check_page(tenant, page, members)
        except httpx.HTTPStatusError as exc:
            if exc.response.status_code == 404:
                return
            raise

    async def _copy(self, connection: AsyncConnection, storage: _Storage, tenant: str,
                    report: SyncReport) -> int | None:
        """Write the tenant's full state into the storage, a page per transaction, and note where with the last page;
        returns the snapshot's place in the feed (its first page's)."""
        at: int | None = None
        async for page in self._snapshot_pages(tenant):
            if at is None:
                at = int(page["cursor"])
            async with self._transaction(connection, storage):
                for e in snapshot_events(page):
                    await self.contract.apply(connection, e, dedupe=False)
                if not page.get("next_page"):
                    await self.contract.save_cursor(connection, storage.key, "copy:" + tenant)
        if at is not None:
            report.copied.append(tenant)
        return at

    async def _prepare(self, storage: _Storage, report: SyncReport, *, expired: bool = False,
                       index: dict[str, Any] | None = None) -> None:
        """Read the storage's place in the feed and give it the full copies it lacks. A storage that starts afresh (no
        place, or one that expired) is then repaired with the index (:meth:`Contract.apply_left`,
        :meth:`Contract.reconcile`): roles deleted and tenants that left or were purged while it was not kept
        current."""
        await self._authorise(storage)
        async with self._connect(storage) as connection:
            async with self._transaction(connection, storage):
                cursor = None if expired else await self.contract.cursor(connection)
                copies = {t: await self.contract.cursor(connection, "copy:" + t) for t in storage.members}
            first: int | None = None
            for tenant, state in storage.members.items():
                if state not in SERVING or (cursor is not None and copies[tenant] == storage.key):
                    continue
                try:
                    at = await self._copy(connection, storage, tenant, report)
                except Exception as exc:  # noqa: BLE001
                    if _broken(exc) or not storage.shared:
                        raise
                    self._refused(tenant, exc, report)
                    continue
                if at is not None:
                    first = at if first is None else min(first, at)
            if cursor is None:
                if first is None:  # nothing to start from
                    storage.stopped = True
                    return
                async with self._transaction(connection, storage):
                    if index is not None:
                        await self.contract.apply_left(connection, self.api.app, index.get("tenants_left") or [])
                        await self.contract.reconcile(connection, index, listed_in(index))
                    await self.contract.save_cursor(connection, str(first))
                storage.floor = storage.safe = storage.saved = first
            else:
                storage.floor = storage.safe = storage.saved = int(cursor)

    def _give_up(self, storage: _Storage, exc: Exception, report: SyncReport) -> None:
        storage.stopped = True
        self._down[storage.key] = time.monotonic() + self.retry_after
        log.warning("matura: cannot write the storage of %s: %s", ", ".join(sorted(storage.members)), _why(exc))
        for tenant in storage.members:
            if isinstance(exc, _Unavailable):
                report.waiting[tenant] = str(exc)
            else:
                self._refused(tenant, exc, report)

    async def _bounded(self, storage: _Storage, report: SyncReport, work: Any, timeout: float) -> None:
        async with self._slots:
            try:
                await asyncio.wait_for(work(), timeout)
            except Exception as exc:  # noqa: BLE001 - one storage's failure must not stop the others
                self._give_up(storage, exc, report)

    # --- writing events ----------------------------------------------------------------------------------------------

    async def _write(self, connection: AsyncConnection, storage: _Storage, event: dict[str, Any], kind: str,
                     who: str | None, report: SyncReport) -> None:
        """One event into one storage, in a transaction of its own, with the app's hooks."""
        data = event.get("data") or {}
        async with self._transaction(connection, storage):
            if kind == "user":
                # a user's profile goes only where the user already is: never into another tenant's storage
                here = await connection.execute(text("SELECT 1 FROM matura_user WHERE id = :id"),
                                                {"id": self.contract._d.id(who)})
                if here.first() is None:
                    return
            new = await self.contract.apply(connection, event)
            if new and data.get("object") == "membership":
                await self._fill_user(connection, who, data["membership"].get("user_id"))
        report.applied += bool(new)
        if event.get("type") == "matura.tenant_app.enabled" and storage.members.get(who or "") in SERVING:
            # it may have been disabled for a while, and its changes were not sent meanwhile
            await self._copy(connection, storage, str(who), report)

    async def _fill_user(self, connection: AsyncConnection, tenant: str | None, user: Any) -> None:
        """A member new to this storage: their profile changed before it had them, so it is read now."""
        r = await connection.execute(text("SELECT version FROM matura_user WHERE id = :id"),
                                     {"id": self.contract._d.id(user)})
        row = r.first()
        if row is None or row[0] != 0 or tenant is None:
            return
        async for page in self._snapshot_pages(tenant):
            found = [u for u in page.get("users") or [] if u.get("id") == str(user)]
            for e in snapshot_events({"users": found}):
                await self.contract.apply(connection, e, dedupe=False)
            if found:
                return  # the rest of the snapshot is not needed

    async def _deliver(self, storage: _Storage, events: list[tuple[dict[str, Any], str, str | None]],
                       report: SyncReport) -> None:
        """Events into one storage, in order. A tenant whose event fails is left out of the rest of the run."""
        async with self._connect(storage) as connection:
            for event, kind, who in events:
                group = f"{kind}:{who}"
                if group in storage.blocked:
                    continue
                try:
                    await self._write(connection, storage, event, kind, who, report)
                except Exception as exc:  # noqa: BLE001
                    if _broken(exc) or isinstance(exc, _Unavailable) or not storage.shared or kind == "app":
                        raise
                    storage.dirty = True
                    storage.blocked.add(group)
                    report.failed[who if kind == "tenant" and who else group] = _why(exc)
                    log.warning("matura: applying event %s failed: %s", event.get("id"), _why(exc))

    def _seen(self, event: dict[str, Any]) -> None:
        if self.revocations is not None:
            self.revocations.apply(event)
        if self.on_event is not None:
            try:
                self.on_event(event)
            except Exception:  # noqa: BLE001 - it has no say in what is stored
                log.exception("matura: on_event failed for event %s", event.get("id"))

    def _where(self, event: dict[str, Any]) -> tuple[str, str | None]:
        """:func:`_scope` of an event the contract can apply; a malformed one is written nowhere."""
        try:
            self.contract.statements(event)
        except (KeyError, TypeError, ValueError, AttributeError) as exc:
            raise RoutingError(f"event {event.get('id')} lacks what the contract needs: {_why(exc)}") from None
        return _scope(event)

    # --- the change feed ---------------------------------------------------------------------------------------------

    async def catch_up(self, max_pages: int = 1000) -> SyncReport:
        """Bring every tenant's storage up to date: full copies where one is lacking, then every change since each
        storage's place in the feed. Raises only when maturad cannot be asked for the tenants or the feed; what went
        wrong with one tenant is in the report."""
        report = SyncReport()
        index = await self.api.index()
        tenants = [t for t in (_canonical(x) for x in index.get("tenants") or []) if t]
        storages: dict[str, _Storage] = {}
        home: dict[str, _Storage | None] = {}

        async def place(tenant: str) -> None:
            async with self._slots:
                home[tenant] = await self._place(tenant, storages, report)

        await asyncio.gather(*(place(t) for t in tenants))
        await asyncio.gather(*(self._bounded(s, report, lambda s=s: self._prepare(s, report, index=index), self.timeout)
                               for s in list(storages.values()) if not s.stopped))
        reading = [s for s in storages.values() if not s.stopped]
        if not reading:
            return _tidy(report)
        position = min(s.floor for s in reading)
        for _ in range(max_pages):
            try:
                page = await self.api.changes(str(position))
            except CursorExpired:
                behind = [s for s in storages.values() if not s.stopped and not s.lazy and s.floor <= position]
                await asyncio.gather(*(self._bounded(
                    s, report, lambda s=s: self._prepare(s, report, expired=True, index=index), self.timeout)
                    for s in behind))
                reading = [s for s in storages.values() if not s.stopped and not s.lazy]
                if not reading or min(s.floor for s in reading) <= position:
                    break
                position = min(s.floor for s in reading)
                continue
            following = int(page["next_cursor"])
            await self._page(page["items"], position, following, storages, home, report)
            position = following
            if not page.get("has_more"):
                break
        await asyncio.gather(*(self._bounded(s, report, lambda s=s: self._save(s), self.timeout)
                               for s in storages.values() if not (s.stopped or s.lazy) and s.safe > s.saved))
        await self._prune([s for s in storages.values() if not s.stopped])
        return _tidy(report)

    async def _prune(self, storages: list[_Storage]) -> None:
        """Forget old event ids in each storage, at most once an hour. A storage where that fails is not reported and
        not left alone: it is tried again next time."""
        now = time.monotonic()
        if self._pruned is not None and now - self._pruned < PRUNE_EVERY:
            return
        self._pruned = now

        async def batches(s: _Storage) -> None:
            async with self._connect(s) as connection:
                for _ in range(PRUNE_BATCHES):
                    async with self._transaction(connection, s):
                        deleted = await self.contract.prune_inbox(connection)
                    if deleted < PRUNE_BATCH:
                        break

        async def prune(s: _Storage) -> None:
            async with self._slots:
                try:
                    await asyncio.wait_for(batches(s), self.timeout)
                except Exception as exc:  # noqa: BLE001 - housekeeping must not fail a catch-up
                    log.warning("matura: pruning matura_inbox of %s failed: %s", ", ".join(sorted(s.members)), _why(exc))

        await asyncio.gather(*(prune(s) for s in storages))

    async def _page(self, items: list[dict[str, Any]], position: int, following: int,
                    storages: dict[str, _Storage], home: dict[str, _Storage | None], report: SyncReport) -> None:
        batches: dict[str, list[tuple[dict[str, Any], str, str | None]]] = {}
        for event in items:
            self._seen(event)
            try:
                kind, who = self._where(event)
            except RoutingError as exc:
                report.failed[f"event:{event.get('id')}"] = str(exc)
                log.error("matura: %s", exc)
                continue
            if kind == "none":
                continue
            if kind == "tenant":
                assert who is not None
                if who not in home:  # enabled during this run, or disabled and so not listed
                    await self._found(who, storages, home, report)
                targets = [s for s in [home.get(who)] if s is not None]
            else:
                targets = list(storages.values())
            sequence = int(event.get("sequence") or following)
            for s in targets:
                if not s.stopped and sequence > s.floor:
                    batches.setdefault(s.key, []).append((event, kind, who))

        def held(s: _Storage) -> bool:
            return s.dirty or (s.shared and report._unlocated)

        async def deliver(s: _Storage) -> None:
            if s.key in batches:
                await self._deliver(s, batches[s.key], report)
            if not held(s):
                s.safe = max(s.safe, following)
                if s.key in batches and not s.lazy:
                    await self._save(s)

        async def run(s: _Storage) -> None:
            if s.key not in batches:
                if not held(s):
                    s.safe = max(s.safe, following)
                return
            await self._bounded(s, report, lambda: deliver(s), self.timeout)

        await asyncio.gather(*(run(s) for s in storages.values() if not s.stopped))

    async def _found(self, tenant: str, storages: dict[str, _Storage], home: dict[str, _Storage | None],
                     report: SyncReport) -> None:
        known = set(storages)
        storage = home[tenant] = await self._place(tenant, storages, report)
        if storage is None or storage.stopped:
            return
        new = storage.key not in known
        storage.lazy = storage.lazy or new

        async def prepare() -> None:
            if new:
                await self._authorise(storage)
                return
            if storage.members[tenant] in SERVING:
                async with self._connect(storage) as connection:
                    async with self._transaction(connection, storage):
                        done = await self.contract.cursor(connection, "copy:" + tenant)
                    if done != storage.key:
                        await self._copy(connection, storage, tenant, report)

        await self._bounded(storage, report, prepare, self.timeout)

    async def _save(self, storage: _Storage) -> None:
        async with self._connect(storage) as connection:
            async with self._transaction(connection, storage):
                await self.contract.save_cursor(connection, str(storage.safe))
        storage.saved = storage.safe

    # --- one event, from a webhook -----------------------------------------------------------------------------------

    async def apply(self, event: dict[str, Any]) -> SyncReport:
        """Write one event, as a webhook brings it, where it belongs now. A storage that cannot be written within
        ``webhook_timeout`` is reported, not raised: acknowledge the webhook, and the next :meth:`catch_up` delivers
        the change, since no storage's place in the feed moves here. Raises :class:`matura.RoutingError` for an event
        whose tenant is missing or contradictory."""
        report = SyncReport()
        kind, who = self._where(event)
        self._seen(event)
        if kind == "none":
            return report
        storages: dict[str, _Storage] = {}
        deadline = time.monotonic() + self.webhook_timeout
        try:
            if kind == "tenant":
                assert who is not None
                await asyncio.wait_for(self._place(who, storages, report), self.webhook_timeout)
            else:
                async def everyone() -> None:
                    index = await self.api.index()

                    async def place(tenant: str) -> None:
                        async with self._slots:
                            await self._place(tenant, storages, report)

                    await asyncio.gather(*(place(t) for t in (_canonical(x) for x in index.get("tenants") or []) if t))

                await asyncio.wait_for(everyone(), self.webhook_timeout)
        except Exception as exc:  # noqa: BLE001
            report.failed[who or "app"] = _why(exc)

        async def deliver(s: _Storage) -> None:
            await self._authorise(s, held=True)
            await self._deliver(s, [(event, kind, who)], report)
            if event.get("type") in ("matura.placement.provisioned", "matura.placement.ready"):
                async with self._connect(s) as connection:
                    async with self._transaction(connection, s):
                        done = await self.contract.cursor(connection, "copy:" + str(who))
                    if done != s.key and s.members.get(str(who)) in SERVING:
                        await self._copy(connection, s, str(who), report)

        async def within(s: _Storage) -> None:
            # the wait for a free slot counts too: the whole webhook has one deadline
            try:
                await asyncio.wait_for(self._slots.acquire(), max(deadline - time.monotonic(), 0.001))
            except TimeoutError:
                report.waiting.update({t: "not reached within the webhook's time" for t in s.members})
                return
            try:
                await asyncio.wait_for(deliver(s), max(deadline - time.monotonic(), 0.05))
            except Exception as exc:  # noqa: BLE001 - one storage's failure must not stop the others
                self._give_up(s, exc, report)
            finally:
                self._slots.release()

        now = time.monotonic()
        due = []
        for s in storages.values():
            if s.stopped:
                continue
            if self._down.get(s.key, 0) > now:
                report.waiting.update({t: "its storage failed a moment ago" for t in s.members})
                continue
            due.append(s)
        await asyncio.gather(*(within(s) for s in due))
        return _tidy(report)

    async def refresh(self, tenant: str) -> SyncReport:
        """Give one tenant's storage a full copy now, for example right after migrating storage the app moved."""
        report = SyncReport()
        tid = _canonical(tenant)
        if tid is None:
            raise RoutingError(f"{tenant!r} is not a tenant id")
        storages: dict[str, _Storage] = {}
        storage = await self._place(tid, storages, report)
        if storage is not None and storage.members[tid] in SERVING:
            async def copy() -> None:
                await self._authorise(storage)
                async with self._connect(storage) as connection:
                    await self._copy(connection, storage, tid, report)

            await self._bounded(storage, report, copy, self.timeout)
        return _tidy(report)


def _check_credentials(storage: _Storage, tenant: str, c: Credentials) -> None:
    """The credentials lead to the storage the placement named: they may have been issued after it moved."""
    _, _, database, schema = storage.key.split("/", 3)
    if c.database != database or (c.mode == "shared") != storage.shared or (c.search_path or "") != schema:
        raise RoutingError(f"the credentials of tenant {tenant} are not for the storage its placement names")


def _tidy(report: SyncReport) -> SyncReport:
    report.copied = sorted(set(report.copied))
    report.retiring = sorted(set(report.retiring))
    return report
