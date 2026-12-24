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
from collections.abc import AsyncIterator, Awaitable, Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import Any

import httpx
from sqlalchemy import URL, make_url, text
from sqlalchemy.ext.asyncio import AsyncConnection, AsyncEngine, create_async_engine
from sqlalchemy.pool import NullPool

from .contract import PRUNE_BATCH, Contract, listed_in
from .db import engine_arguments
from .feed import PRUNE_BATCHES, PRUNE_EVERY, SNAPSHOT_PAGE, CursorExpired, MaturaAPI, snapshot_events
from .logins import log_in_again
from .placements import Credentials, RoutingError, TenantError, classify, passes

__all__ = ["TenantSync", "SyncReport"]

log = logging.getLogger("matura.sync")

SERVING = ("provisioned", "migrating", "ready")
#: Objects whose rows belong to one tenant: an event or snapshot row of these without a tenant is refused.
TENANT_ROWS = ("tenant", "workspace", "membership", "grant", "placement")
#: Changes every storage of the app gets.
APP_WIDE = ("app_role", "app_manifest")

#: How long webhooks go by a placement, and by the list of tenants, that maturad answered, in seconds. An event of the
#: tenant's ends it at once.
PLACEMENT_AGE = 60.0
#: How many copies in a row fail for want of maturad before a run leaves the others to the next one.
AWAY_AFTER = 3

# streams of matura_sync_cursor beside "changes", a storage's place in the feed
#: And the tenant: where its full copy was made.
COPY = "copy:"
#: There while a storage without a place in the feed gets its first copies: the lowest place in the feed of those made
#: so far. The next run goes on from it rather than copying them again.
COPY_FLOOR = "copy-floor"
_MINE = f"stream IN ('changes', '{COPY_FLOOR}') OR stream LIKE '{COPY}%'"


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
    connection: AsyncConnection | None = None  # open while it is worked on, and afterwards when kept
    engine: AsyncEngine | None = None
    kept: bool = False

    @property
    def gone(self) -> bool:
        """Its connection is closed or broken."""
        return self.connection is None or self.connection.closed or self.connection.invalidated


@dataclass(eq=False)
class _Run:
    """The state of one catch-up, webhook or refresh."""

    slots: asyncio.Semaphore
    fresh: bool = False  # placements are asked for, not taken from those held
    step: float | None = None  # bounds each step (TenantSync.timeout)
    deadline: float | None = None  # when the whole run ends (loop time)
    connections: int = 0  # most storages kept connected
    kept: int = 0
    storages: dict[str, _Storage] = field(default_factory=dict)
    home: dict[str, _Storage | None] = field(default_factory=dict)  # tenant -> storage; None: none to be written
    report: SyncReport = field(default_factory=SyncReport)
    # some tenant's storage could not be looked up: it may be any shared one, so none of those moves its place
    unlocated: bool = False

    def running(self) -> list[_Storage]:
        return [s for s in self.storages.values() if not s.stopped]

    def held(self, storage: _Storage) -> bool:
        """The storage's place in the feed does not move in this run."""
        return storage.dirty or (storage.shared and self.unlocated)

    async def within(self, step: Awaitable[Any]) -> Any:
        """One step of the run, at most as long as a step may take."""
        async with asyncio.timeout(self.step):
            return await step

    async def rest(self, storage: _Storage) -> None:
        """Close the storage's connection, or keep it for the next page of the feed."""
        if storage.connection is None:
            return
        # the app needs the few connections of a role that its plan limits
        limited = storage.credentials is not None and storage.credentials.connection_limit > 0
        if not storage.kept and not limited and self.kept < self.connections:
            storage.kept = True
            self.kept += 1
        if not storage.kept or storage.stopped or storage.gone:
            await self.close(storage)

    async def close(self, storage: _Storage) -> None:
        if storage.kept:
            storage.kept = False
            self.kept -= 1
        await _disconnect(storage)

    async def end(self) -> None:
        """Close the connections kept."""
        await asyncio.gather(*(self.close(s) for s in self.storages.values() if s.connection is not None))


@dataclass
class _FollowUp:
    """What a batch of events leaves to do in a storage after it."""

    copies: list[str] = field(default_factory=list)  # tenants that enabled the app: they need a full copy
    # tenant -> users its memberships name, whose profiles the storage may not have
    joined: dict[str, list[str]] = field(default_factory=dict)

    def add(self, event: dict[str, Any], who: str | None, storage: _Storage) -> None:
        data = event.get("data") or {}
        if event.get("type") == "matura.tenant_app.enabled" and storage.members.get(who or "") in SERVING:
            # it may have been disabled for a while, and its changes were not sent meanwhile
            if who not in self.copies:
                self.copies.append(str(who))
        elif data.get("object") == "membership":
            user = _canonical((data.get("membership") or {}).get("user_id"))
            if user:
                self.joined.setdefault(str(who), []).append(user)


#: An event with where it belongs (:func:`_scope`).
_Routed = tuple[dict[str, Any], str, "str | None"]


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


class _Unavailable(Exception):
    """The storage cannot be written yet (no credentials to ask for, no contract tables)."""


class _NoCopy(Exception):
    """The tenant has turned the app off, or never had it: there is nothing to copy."""


async def _disconnect(storage: _Storage) -> None:
    connection, engine = storage.connection, storage.engine
    storage.connection = storage.engine = None
    with contextlib.suppress(Exception):  # the server may be gone
        if connection is not None:
            try:
                async with asyncio.timeout(1):
                    await connection.close()
            except TimeoutError:
                await connection.invalidate()
    with contextlib.suppress(Exception):
        if engine is not None:
            await engine.dispose()


class TenantSync:
    """Keeps the contract tables of every tenant's storage current. Make one per process.

    ``contract`` carries the app's hooks: they run in the transaction of the storage being written, once for each
    storage that gets the event (a change of the app's roles reaches every storage). ``app_managed`` maps the placement
    of storage the app created itself to its database URL, as for :class:`matura.migrate.Migrator`. ``on_event`` gets
    every event read, written or not (for ``TenantRouter.handle_event``); an event may be seen again.

    ``timeout`` bounds each step of a catch-up: a page of one tenant's copy, or a storage's part of a page of the feed.
    ``webhook_timeout`` bounds the whole of one webhook (Matura waits 10 seconds), and webhooks leave a storage that
    failed to the catch-up for ``retry_after`` seconds. ``concurrency`` is how many storages catch-ups work on at once,
    and as many again webhooks. ``connections`` is how many storages a catch-up stays connected to between the pages of
    the feed (0: none); it does not stay connected as a role whose connections the tenant's plan limits.

    It may be used on one event loop after another (``asyncio.run`` for each catch-up), but an ``httpx`` client may not:
    give it a new ``api`` for each.
    """

    def __init__(self, api: MaturaAPI, contract: Contract, *, revocations: Any = None,
                 app_managed: Callable[[dict[str, Any]], Any] | None = None, driver: str = "postgresql+asyncpg",
                 engine_options: dict[str, Any] | None = None,
                 on_event: Callable[[dict[str, Any]], Any] | None = None, concurrency: int = 8,
                 connections: int = 32, timeout: float = 30.0, webhook_timeout: float = 5.0,
                 retry_after: float = 30.0):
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
        self.concurrency = max(1, concurrency)
        self.connections = connections
        self._loop: asyncio.AbstractEventLoop | None = None  # the one the semaphores are of
        self._slots = self._webhook_slots = asyncio.Semaphore(self.concurrency)
        self._placements: dict[str, tuple[dict[str, Any], float]] = {}  # tenant -> its placement, held until
        self._changes: dict[str, int] = {}  # tenant -> how often its placement was forgotten
        self._tenants: tuple[list[str], float] = ([], float("-inf"))  # those that have the app, held until
        self._relisted = 0  # how often the list was forgotten
        self._credentials: dict[str, Credentials] = {}  # by storage key
        self._shared: dict[str, set[str]] = {}  # shared storage key -> tenants seen in it
        self._down: dict[str, float] = {}  # storage key -> leave it alone until then (webhooks only)
        self._pruned: float | None = None  # when the storages' matura_inbox was last pruned (monotonic)

    def _run(self, *, webhook: bool = False) -> _Run:
        loop = asyncio.get_running_loop()
        if self._loop is not loop:  # a semaphore belongs to one loop
            self._loop = loop
            self._slots, self._webhook_slots = (asyncio.Semaphore(self.concurrency) for _ in range(2))
        if webhook:  # slots of their own: a long catch-up does not hold them up
            return _Run(self._webhook_slots, deadline=loop.time() + self.webhook_timeout)
        return _Run(self._slots, fresh=True, step=self.timeout)

    # --- finding the storages ----------------------------------------------------------------------------------------

    async def _placement(self, tenant: str, run: _Run) -> dict[str, Any]:
        """The tenant's placement; one held serves a webhook."""
        held = self._placements.get(tenant)
        if not run.fresh and held is not None and time.monotonic() < held[1]:
            return held[0]
        changes = self._changes.get(tenant, 0)
        placement = await self.api.placement(tenant)
        if self._changes.get(tenant, 0) == changes and _canonical(placement.get("tenant_id")) == tenant:
            self._placements[tenant] = (placement, time.monotonic() + PLACEMENT_AGE)
        return placement

    def _forget(self, tenant: str) -> None:
        self._placements.pop(tenant, None)
        self._changes[tenant] = self._changes.get(tenant, 0) + 1

    def _changed(self, event: dict[str, Any], kind: str, who: str | None) -> None:
        """Drop what an event makes out of date: the tenant's placement, and the list of tenants."""
        obj = (event.get("data") or {}).get("object")
        if kind != "tenant" or who is None or obj not in ("tenant", "placement", "tenant_app"):
            return
        self._forget(who)
        if obj != "placement":
            self._tenants = ([], float("-inf"))
            self._relisted += 1

    async def _index(self) -> dict[str, Any]:
        """Read the index, and hold its tenants for webhooks."""
        relisted = self._relisted
        index = await self.api.index()
        if self._relisted == relisted:
            self._tenants = (_tenants_of(index), time.monotonic() + PLACEMENT_AGE)
        return index

    async def _everyone(self) -> list[str]:
        """The tenants that have the app, for a webhook."""
        tenants, until = self._tenants
        return tenants if time.monotonic() < until else _tenants_of(await self._index())

    async def _place(self, tenant: str, run: _Run) -> _Storage | None:
        """The storage of a tenant, added to the run; None when it has none that may be written."""
        report = run.report
        try:
            placement = await self._placement(tenant, run)
            if _canonical(placement.get("tenant_id")) != tenant:
                raise RoutingError(f"maturad answered with another tenant's placement when asked for {tenant}")
            state, mode = str(placement.get("state") or ""), str(placement.get("mode") or "")
            managed, shared = placement.get("manager") == "platform", mode == "shared"
            database, schema = placement.get("database_name"), placement.get("schema_name") or None
            if state == "deleted":
                # shared storage is still there for the others, and gets the tenant's last events (tenant.deleted)
                if not shared or (managed and not database):
                    return None
            elif state == "retiring":
                report.retiring.append(tenant)
                if managed and not shared:  # Matura drops this storage; there is nothing to keep current
                    return None
            elif state not in SERVING:
                report.waiting[tenant] = f"placement {state or 'unknown'}"
                return None
            if managed:
                if state == "retiring" and not database:  # deleted before it had storage: nothing is anywhere
                    return None
                if mode not in ("shared", "schema", "database") or not database or (mode == "schema" and not schema):
                    raise RoutingError(f"tenant {tenant}'s placement does not say where its storage is")
                schema = schema if mode == "schema" else None
                key = f"platform/{placement.get('db_server_id') or ''}/{database}/{schema or ''}"
                url = None
            else:
                try:
                    url = self.app_managed(placement) if self.app_managed else None
                except Exception:
                    if state == "deleted":
                        return None
                    raise
                if url is None:
                    if state != "deleted":
                        report.waiting[tenant] = "app-managed storage: no app_managed URL for it"
                    return None
                url = make_url(url)
                schema = schema if mode == "schema" else None
                key = _app_key(url, schema)
        except Exception as exc:  # noqa: BLE001 - one tenant's failure must not stop the others
            self._refused(tenant, exc, report)
            run.unlocated = True
            return None
        storage = run.storages.get(key)
        if storage is None:
            storage = run.storages[key] = _Storage(key, shared, schema, url)
        elif not (shared and storage.shared) and tenant not in storage.members:
            # two tenants whose storage should be their own resolve to one: neither is written
            for other in [*storage.members, tenant]:
                report.failed[other] = "two tenants that need storage of their own resolve to the same one"
            storage.stopped = True
        storage.members[tenant] = state
        if shared:
            seen = self._shared.setdefault(key, set())
            if state == "deleted":  # it gives no credentials any more
                seen.discard(tenant)
            else:
                seen.add(tenant)
        return storage

    async def _place_all(self, tenants: list[str], run: _Run) -> None:
        async def one(tenant: str) -> None:
            asked = False
            try:
                async with asyncio.timeout_at(run.deadline), run.slots:
                    asked = True
                    run.home[tenant] = await self._place(tenant, run)
            except TimeoutError as exc:
                if asked:
                    run.report.failed[tenant] = _why(exc)
                    run.unlocated = True
                else:
                    run.report.waiting[tenant] = "not reached in time"

        await asyncio.gather(*(one(t) for t in tenants))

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
        tenants = sorted(t for t, state in storage.members.items() if state in SERVING)
        tenants += sorted(self._shared.get(storage.key, set()) - set(storage.members)) if storage.shared else []
        failure: Exception | None = None
        passing = False
        for tenant in tenants:
            try:
                answer = Credentials.from_response(tenant, await self.api.credentials(tenant, migrate=True))
                _check_credentials(storage, tenant, answer)
            except Exception as exc:  # noqa: BLE001
                failure, passing = exc, passes(tenant, exc)
                continue
            storage.credentials = self._credentials[storage.key] = answer
            return
        if kept is not None and (storage.shared or passing):
            storage.credentials = kept  # shared: the roles stay usable while one tenant is suspended
            return
        if failure is None:
            raise _Unavailable("no tenant of this storage can be asked for its credentials")
        raise failure

    # --- one storage -------------------------------------------------------------------------------------------------

    async def _open(self, storage: _Storage) -> AsyncConnection:
        """The storage's connection: the one kept, or a new one, which the run closes or keeps (:meth:`_Run.rest`)."""
        if storage.connection is not None:
            if not storage.gone:
                with contextlib.suppress(Exception):
                    async with storage.connection.begin():
                        await storage.connection.execute(text("SELECT 1"))
                    return storage.connection
            await _disconnect(storage)
        if storage.url is not None:
            url, kwargs = storage.url, dict(self.engine_options)
        else:
            assert storage.credentials is not None
            url, kwargs = engine_arguments(storage.credentials, self.driver, "matura-sync", self.engine_options)
        storage.engine = create_async_engine(url, poolclass=NullPool, **kwargs)
        if storage.url is None:
            async def renew(_refused: str) -> str:
                self._credentials.pop(storage.key, None)
                await self._authorise(storage)
                assert storage.credentials is not None
                return storage.credentials.password

            log_in_again(storage.engine, renew)
        try:
            storage.connection = await storage.engine.connect()
        except BaseException:
            storage.engine = None  # it holds nothing
            raise
        return storage.connection

    async def _open_as_owner(self, storage: _Storage) -> None:
        await self._authorise(storage)
        await self._open(storage)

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

    async def _copy(self, storage: _Storage, tenant: str, run: _Run, *, first: list[int] | None = None) -> None:
        """Write the tenant's full state into the storage, each page read and written as a step of its own, and note
        where with the last page. ``first``, when the storage starts afresh, holds the lowest place in the feed of the
        copies it has (empty: none), which that page stores too. A tenant that does not have the app gives nothing."""
        members: set[str | None] = set()
        at: int | None = None
        page: str | None = None

        def lower() -> bool:
            return first is not None and at is not None and (not first or at < first[0])

        async def step() -> str | None:
            nonlocal at
            try:
                snap = await self.api.snapshot(tenant, limit=SNAPSHOT_PAGE, page=page)
            except httpx.HTTPStatusError as exc:
                if exc.response.status_code == 404:
                    raise _NoCopy from None
                raise
            if snap.get("app_status") == "disabled":
                raise _NoCopy
            snap = _check_page(tenant, snap, members)
            if at is None:
                at = int(snap["cursor"])
            following = snap.get("next_page") or None
            if following is not None and following == page:
                raise RuntimeError(f"matura: the snapshot of {tenant} does not move on from {page}")
            connection = _connection(storage)
            async with self._transaction(connection, storage):
                for e in snapshot_events(snap):
                    await self.contract.apply(connection, e, dedupe=False)
                if following is None:
                    if lower():
                        await self.contract.save_cursor(connection, str(at), COPY_FLOOR)
                    await self.contract.save_cursor(connection, storage.key, COPY + tenant)
            return following

        while True:
            try:
                page = await run.within(step())
            except _NoCopy:
                return
            if page is None:
                break
        if lower():
            assert first is not None and at is not None
            first[:] = [at]
        run.report.copied.append(tenant)

    async def _copy_if_missing(self, storage: _Storage, tenant: str, run: _Run) -> None:
        async def made() -> str | None:
            connection = _connection(storage)
            async with self._transaction(connection, storage):
                return await self.contract.cursor(connection, COPY + tenant)

        if await run.within(made()) != storage.key:
            await self._copy(storage, tenant, run)

    async def _places(self, storage: _Storage, expired: bool) -> tuple[str | None, str | None, dict[str, str]]:
        """The storage's place in the feed, the lowest place of its first copies while it has none, and where each
        tenant's copy was made. A storage that starts afresh, for want of both or because its place expired, forgets
        all of them."""
        connection = _connection(storage)
        async with self._transaction(connection, storage):
            rows = await connection.execute(text(f"SELECT stream, cursor FROM matura_sync_cursor WHERE {_MINE}"))
            there = {stream: cursor for stream, cursor in rows}
            cursor, floor = there.pop("changes", None), there.pop(COPY_FLOOR, None)
            if not expired and (cursor or floor):
                return cursor or None, floor or None, {k.removeprefix(COPY): at for k, at in there.items()}
            await connection.execute(text(f"DELETE FROM matura_sync_cursor WHERE {_MINE}"))
        return None, None, {}

    async def _prepare(self, storage: _Storage, run: _Run, index: dict[str, Any], *, expired: bool = False) -> None:
        """Read the storage's place in the feed and give it the full copies it lacks. A storage that starts afresh (no
        place, or one that expired) is then repaired with the index (:meth:`Contract.apply_left`,
        :meth:`Contract.reconcile`): roles deleted and tenants that left or were purged while it was not kept current.
        Copies made by a run that did not come to the end of that are not made again."""
        async def begin() -> tuple[str | None, str | None, dict[str, str]]:
            await self._open_as_owner(storage)
            return await self._places(storage, expired)

        cursor, floor, copies = await run.within(begin())
        known = cursor or floor
        first = [] if known is None else [int(known)]
        away = 0
        for tenant in sorted(storage.members):
            if storage.members[tenant] not in SERVING or copies.get(tenant) == storage.key:
                continue
            if away >= AWAY_AFTER:
                run.report.failed[tenant] = "not copied: maturad does not answer"
                continue
            try:
                await self._copy(storage, tenant, run, first=first if cursor is None else None)
            except Exception as exc:  # noqa: BLE001
                if storage.gone or not storage.shared:
                    raise
                away = away + 1 if passes(tenant, exc) else 0
                self._refused(tenant, exc, run.report)
            else:
                away = 0
        if cursor is None:
            if not first:  # nothing to start from
                storage.stopped = True
                return

            async def finish() -> None:
                connection = _connection(storage)
                async with self._transaction(connection, storage):
                    await self.contract.apply_left(connection, self.api.app, index.get("tenants_left") or [])
                    await self.contract.reconcile(connection, index, listed_in(index))
                    await connection.execute(text("DELETE FROM matura_sync_cursor WHERE stream = :s"),
                                             {"s": COPY_FLOOR})
                    await self.contract.save_cursor(connection, str(first[0]))

            await run.within(finish())
        storage.floor = storage.safe = storage.saved = first[0]

    def _give_up(self, storage: _Storage, exc: Exception, report: SyncReport) -> None:
        storage.stopped = True
        self._down[storage.key] = time.monotonic() + self.retry_after
        log.warning("matura: cannot write the storage of %s: %s", ", ".join(sorted(storage.members)), _why(exc))
        for tenant, state in storage.members.items():
            self._forget(tenant)  # its storage may have moved
            if isinstance(exc, _Unavailable):
                if state == "deleted":  # the last tenant of its storage: nobody can be asked for its credentials
                    continue
                report.waiting[tenant] = str(exc)
            else:
                self._refused(tenant, exc, report)

    async def _each(self, storages: list[_Storage], run: _Run, work: Callable[[_Storage], Awaitable[None]]) -> None:
        """Run ``work`` for every storage, as many at once as the run has slots. What work takes is bounded by its steps
        (:meth:`_Run.within`) and the run's deadline. A connection it opened is then closed or kept."""
        async def one(storage: _Storage) -> None:
            try:
                async with asyncio.timeout_at(run.deadline):
                    await run.slots.acquire()
            except TimeoutError:  # a webhook's deadline: the storage is not at fault
                run.report.waiting.update({t: "not reached in time" for t in storage.members})
                storage.stopped = True
                return
            try:
                try:
                    async with asyncio.timeout_at(run.deadline):
                        await work(storage)
                except Exception as exc:  # noqa: BLE001 - one storage's failure must not stop the others
                    self._give_up(storage, exc, run.report)
                await run.rest(storage)
            finally:
                run.slots.release()

        await asyncio.gather(*(one(s) for s in storages))

    # --- writing events ----------------------------------------------------------------------------------------------

    async def _write(self, storage: _Storage, event: dict[str, Any], kind: str, who: str | None,
                     report: SyncReport) -> None:
        """One event into one storage, in a transaction of its own, with the app's hooks."""
        connection = _connection(storage)
        async with self._transaction(connection, storage):
            if kind == "user":
                # a user's profile goes only where the user already is: never into another tenant's storage
                here = await connection.execute(text("SELECT 1 FROM matura_user WHERE id = :id"),
                                                {"id": self.contract._d.id(who)})
                if here.first() is None:
                    return
            new = await self.contract.apply(connection, event)
        report.applied += bool(new)

    async def _write_all(self, storage: _Storage, events: list[_Routed], left: _FollowUp, report: SyncReport) -> None:
        for event, kind, who in events:
            group = f"{kind}:{who}"
            if group in storage.blocked:
                continue
            try:
                await self._write(storage, event, kind, who, report)
            except Exception as exc:  # noqa: BLE001
                if storage.gone or isinstance(exc, _Unavailable) or not storage.shared or kind == "app":
                    raise
                storage.dirty = True
                storage.blocked.add(group)
                report.failed[who if kind == "tenant" and who else group] = _why(exc)
                log.warning("matura: applying event %s failed: %s", event.get("id"), _why(exc))
            else:
                left.add(event, who, storage)

    async def _deliver(self, storage: _Storage, events: list[_Routed], run: _Run) -> None:
        """Events into one storage, in order, and then what they leave to do (:meth:`_finish`). A tenant whose event
        fails is left out of the rest of the run."""
        left = _FollowUp()

        async def write() -> None:
            await self._open(storage)
            await self._write_all(storage, events, left, run.report)

        await run.within(write())
        await self._finish(storage, left, run)

    async def _finish(self, storage: _Storage, left: _FollowUp, run: _Run) -> None:
        """Do what a batch left to do. What fails for one tenant of shared storage leaves the others alone, and the
        storage's place in the feed where it is, so the events that led to it come again."""
        async def attempt(tenant: str, work: Awaitable[None]) -> None:
            try:
                await work
            except Exception as exc:  # noqa: BLE001
                if storage.gone or not storage.shared:
                    raise
                storage.dirty = True
                storage.blocked.add("tenant:" + tenant)
                self._refused(tenant, exc, run.report)
                log.warning("matura: completing the data of tenant %s failed: %s", tenant, _why(exc))

        for tenant in left.copies:
            left.joined.pop(tenant, None)
            await attempt(tenant, self._copy(storage, tenant, run))
        if not left.joined:
            return

        # a member new to this storage had their profile changed before it had them, so it is read now
        async def without_profile() -> set[str | None]:
            connection = _connection(storage)
            async with self._transaction(connection, storage):
                rows = await connection.execute(
                    text(f"SELECT id FROM matura_user WHERE {self.contract._in('id', 'ids')} AND version = 0"),
                    {"ids": self.contract._list(sorted({u for users in left.joined.values() for u in users}))})
                return {_canonical(row[0]) for row in rows}

        unknown = await run.within(without_profile())

        async def fill(tenant: str, users: list[str]) -> None:
            try:
                rows = await self.api.snapshot_users(tenant, users)
            except httpx.HTTPStatusError as exc:
                if exc.response.status_code == 404:
                    return
                raise
            if not rows:
                return
            connection = _connection(storage)
            async with self._transaction(connection, storage):
                for e in snapshot_events({"users": rows}):
                    await self.contract.apply(connection, e, dedupe=False)

        for tenant in sorted(left.joined):
            users = [u for u in dict.fromkeys(left.joined[tenant]) if u in unknown]
            if users:
                await attempt(tenant, run.within(fill(tenant, users)))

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
        storage's place in the feed; at most once an hour it then prunes each storage's ``matura_inbox``. Raises only
        when maturad cannot be asked for the tenants or the feed; what went wrong with one tenant is in the report. A run
        that ends early, in a first copy too, is continued by the next."""
        run = self._run()
        run.connections = self.connections
        try:
            await self._catch_up(run, max_pages)
        finally:
            await run.end()
        return _tidy(run.report)

    async def _catch_up(self, run: _Run, max_pages: int) -> None:
        index = await self._index()
        await self._place_all(_tenants_of(index), run)
        await self._each(run.running(), run, lambda s: self._prepare(s, run, index))
        reading = run.running()
        if not reading:
            return
        position = min(s.floor for s in reading)
        for _ in range(max_pages):
            try:
                page = await self.api.changes(str(position))
            except CursorExpired:
                behind = [s for s in run.running() if not s.lazy and s.floor <= position]
                await self._each(behind, run, lambda s: self._prepare(s, run, index, expired=True))
                reading = [s for s in run.running() if not s.lazy]
                if not reading or min(s.floor for s in reading) <= position:
                    break
                position = min(s.floor for s in reading)
                continue
            following = int(page["next_cursor"])
            await self._page(page["items"], following, run)
            position = following
            if not page.get("has_more"):
                break
        await self._each([s for s in run.running() if not s.lazy and s.safe > s.saved], run,
                         lambda s: run.within(self._save(s)))
        await self._prune(run)

    async def _prune(self, run: _Run) -> None:
        """Forget old event ids in each storage, at most once an hour. A storage where that fails is not reported and
        not left alone: it is tried again next time."""
        now = time.monotonic()
        if self._pruned is not None and now - self._pruned < PRUNE_EVERY:
            return
        self._pruned = now

        async def batches(s: _Storage) -> None:
            connection = await self._open(s)
            for _ in range(PRUNE_BATCHES):
                async with self._transaction(connection, s):
                    deleted = await self.contract.prune_inbox(connection)
                if deleted < PRUNE_BATCH:
                    break

        async def prune(s: _Storage) -> None:
            try:
                await run.within(batches(s))
            except Exception as exc:  # noqa: BLE001 - housekeeping must not fail a catch-up
                log.warning("matura: pruning matura_inbox of %s failed: %s", ", ".join(sorted(s.members)), _why(exc))

        await self._each(run.running(), run, prune)

    async def _page(self, items: list[dict[str, Any]], following: int, run: _Run) -> None:
        """Route one page of the feed and write it."""
        batches: dict[str, list[_Routed]] = {}
        for event in items:
            self._seen(event)
            try:
                kind, who = self._where(event)
            except RoutingError as exc:
                run.report.failed[f"event:{event.get('id')}"] = str(exc)
                log.error("matura: %s", exc)
                continue
            self._changed(event, kind, who)
            if kind == "none":
                continue
            if kind == "tenant":
                assert who is not None
                if who not in run.home:  # enabled during this run, or disabled and so not listed
                    await self._found(who, run)
                targets = [s for s in [run.home.get(who)] if s is not None]
            else:
                targets = run.running()
            sequence = int(event.get("sequence") or following)
            for s in targets:
                if not s.stopped and sequence > s.floor:
                    batches.setdefault(s.key, []).append((event, kind, who))

        busy = []
        for s in run.running():
            if s.key in batches:
                busy.append(s)
            elif not run.held(s):
                s.safe = max(s.safe, following)

        async def deliver(s: _Storage) -> None:
            await self._deliver(s, batches[s.key], run)
            if run.held(s):
                return
            s.safe = max(s.safe, following)
            if not s.lazy:
                await run.within(self._save(s))

        await self._each(busy, run, deliver)

    async def _found(self, tenant: str, run: _Run) -> None:
        """Place a tenant the run did not list."""
        known = set(run.storages)
        storage = run.home[tenant] = await self._place(tenant, run)
        if storage is None or storage.stopped:
            return
        new = storage.key not in known
        storage.lazy = storage.lazy or new

        async def prepare(s: _Storage) -> None:
            if new:
                await run.within(self._authorise(s))
            elif s.members[tenant] in SERVING:
                await run.within(self._open(s))
                await self._copy_if_missing(s, tenant, run)

        await self._each([storage], run, prepare)

    async def _save(self, storage: _Storage) -> None:
        connection = await self._open(storage)
        async with self._transaction(connection, storage):
            await self.contract.save_cursor(connection, str(storage.safe))
        storage.saved = storage.safe

    # --- one event, from a webhook -----------------------------------------------------------------------------------

    async def apply(self, event: dict[str, Any]) -> SyncReport:
        """Write one event, as a webhook brings it, where it belongs now. A storage that cannot be written within
        ``webhook_timeout`` is reported, not raised: acknowledge the webhook, and the next :meth:`catch_up` delivers
        the change, since no storage's place in the feed moves here. Placements, and the list of tenants, are asked for
        at most once a minute, and again after an event that may change them. Raises :class:`matura.RoutingError` for an
        event whose tenant is missing or contradictory."""
        kind, who = self._where(event)
        self._changed(event, kind, who)
        self._seen(event)
        run = self._run(webhook=True)
        report = run.report
        if kind == "none":
            return report
        if kind == "tenant":
            assert who is not None
            await self._place_all([who], run)
        else:
            try:
                async with asyncio.timeout_at(run.deadline):
                    tenants = await self._everyone()
            except Exception as exc:  # noqa: BLE001
                report.failed["app"] = _why(exc)
            else:
                await self._place_all(tenants, run)

        async def deliver(s: _Storage) -> None:
            await self._authorise(s, held=True)
            await self._deliver(s, [(event, kind, who)], run)
            if (event.get("type") in ("matura.placement.provisioned", "matura.placement.ready")
                    and s.members.get(str(who)) in SERVING):
                await self._copy_if_missing(s, str(who), run)

        now = time.monotonic()
        due = []
        for s in run.running():
            if self._down.get(s.key, 0) > now:
                report.waiting.update({t: "its storage failed a moment ago" for t in s.members})
            else:
                due.append(s)
        try:
            await self._each(due, run, deliver)
        finally:
            await run.end()
        return _tidy(report)

    async def refresh(self, tenant: str) -> SyncReport:
        """Give one tenant's storage a full copy now, for example right after migrating storage the app moved."""
        tid = _canonical(tenant)
        if tid is None:
            raise RoutingError(f"{tenant!r} is not a tenant id")
        run = self._run()

        async def copy(s: _Storage) -> None:
            await run.within(self._open_as_owner(s))
            await self._copy(s, tid, run)

        storage = await self._place(tid, run)
        if storage is not None and storage.members[tid] in SERVING:
            try:
                await self._each([storage], run, copy)
            finally:
                await run.end()
        return _tidy(run.report)


def _app_key(url: URL, schema: str | None) -> str:
    """Where app-managed storage is, without a secret: the same in every SDK, since ``matura_sync_cursor`` keeps it."""
    host, port = url.query.get("host") or url.host or "", url.query.get("port") or url.port or 5432
    where = f"{host}:{port}/{url.database or url.username or ''}/{url.username or ''}/{schema or ''}"
    return "app/" + hashlib.sha256(where.encode()).hexdigest()


def _tenants_of(index: dict[str, Any]) -> list[str]:
    return [t for t in (_canonical(x) for x in index.get("tenants") or []) if t]


def _connection(storage: _Storage) -> AsyncConnection:
    assert storage.connection is not None
    return storage.connection


def _check_credentials(storage: _Storage, tenant: str, c: Credentials) -> None:
    """The credentials lead to the storage the placement named: they may have been issued after it moved."""
    _, _, database, schema = storage.key.split("/", 3)
    if c.database != database or (c.mode == "shared") != storage.shared or (c.search_path or "") != schema:
        raise RoutingError(f"the credentials of tenant {tenant} are not for the storage its placement names")


def _tidy(report: SyncReport) -> SyncReport:
    report.copied = sorted(set(report.copied))
    report.retiring = sorted(set(report.retiring))
    return report
