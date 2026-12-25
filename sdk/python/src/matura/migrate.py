# SPDX-License-Identifier: Apache-2.0
"""Run the app's migrations in every tenant's storage and report each placement ready (technical specification §7.6).

One command for all tenants, run at every release::

    MATURA_API=… MATURA_APP=notes MATURA_APP_SECRET=… python -m matura.migrate --all-tenants --alembic alembic.ini

and one call for each new tenant, from the ``placement.provisioned`` event (:meth:`Migrator.handle_event`). Your
Alembic ``env.py`` must use the connection it is given::

    connection = config.attributes.get("connection")
    if connection is None:
        ...  # your usual engine, for development
    else:
        context.configure(connection=connection, target_metadata=target_metadata)
        with context.begin_transaction():
            context.run_migrations()

Needs the ``migrate`` extra (SQLAlchemy, Alembic and psycopg).
"""

from __future__ import annotations

import argparse
import logging
import os
import sys
import threading
from collections.abc import Callable, Iterable
from dataclasses import dataclass, field
from typing import Any

import httpx
from sqlalchemy import URL, Connection, create_engine, event, make_url, text
from sqlalchemy.pool import NullPool

from .contract import Contract
from .db import engine_arguments
from .feed import SyncMaturaAPI
from .logins import log_in_again
from .placements import Credentials, TenantNotReady, TenantSuspended, classify, tenant_id_of

__all__ = ["MigrationError", "MigrationReport", "MigrationTarget", "Migrator", "TenantResult", "alembic_upgrade",
           "main"]

log = logging.getLogger("matura.migrate")

# alembic's ``context`` and ``op`` are module globals: one migration at a time in a process
_ALEMBIC = threading.Lock()


class MigrationError(Exception):
    pass


@dataclass(frozen=True)
class MigrationTarget:
    """The storage a migration runs in. In shared mode one run serves every shared tenant of that database."""

    tenant: str
    mode: str
    database: str
    schema: str | None = None
    search_path: str | None = field(default=None, repr=False)  # what the session's search_path is set to


Upgrade = Callable[[Connection, MigrationTarget], None]


@dataclass(frozen=True)
class TenantResult:
    tenant: str
    status: str  # "migrated", "skipped" or "failed"
    detail: str = ""
    mode: str | None = None
    reported_ready: bool = False


@dataclass
class MigrationReport:
    results: list[TenantResult] = field(default_factory=list)

    def with_status(self, status: str) -> list[TenantResult]:
        return [r for r in self.results if r.status == status]

    @property
    def ok(self) -> bool:
        """No tenant failed (some may have been skipped)."""
        return not self.with_status("failed")


def alembic_upgrade(config: Any = "alembic.ini", revision: str = "head") -> Upgrade:
    """Upgrade with Alembic. ``config`` is the path of ``alembic.ini`` or an :class:`alembic.config.Config`; ``env.py``
    gets the tenant's connection as ``config.attributes["connection"]`` (see the module's documentation) and the
    :class:`MigrationTarget` as ``config.attributes["matura_tenant"]``."""

    def upgrade(connection: Connection, target: MigrationTarget) -> None:
        from alembic import command
        from alembic.config import Config

        with _ALEMBIC:
            cfg = config if isinstance(config, Config) else Config(str(config))
            cfg.attributes["connection"] = connection
            cfg.attributes["matura_tenant"] = target
            used: list[bool] = []

            def seen(*_: Any) -> None:
                used.append(True)

            event.listen(connection, "before_cursor_execute", seen)
            try:
                command.upgrade(cfg, revision)
            finally:
                event.remove(connection, "before_cursor_execute", seen)
                cfg.attributes.pop("connection", None)
            if not used:  # Alembic always reads its version table, so env.py connected somewhere else
                raise MigrationError("env.py did not use config.attributes['connection']: the tenant's storage was "
                                     "not migrated (see the documentation of matura.migrate)")

    return upgrade


class Migrator:
    """Migrates tenants' storage with ``upgrade`` (:func:`alembic_upgrade`, or your own ``(connection, target)``
    function), as the role that owns the tables.

    That role may carry the timeouts of the tenant's plan, so the session sets its own: ``statement_timeout_ms``
    (default 0, none), and no idle-in-transaction timeout.

    The contract tables are created or updated first (``contract_tables``), with row-level security in shared mode.
    There the owner is subject to your forced policies too: a migration that changes rows must set
    ``matura.tenant_id`` tenant by tenant, or it changes nothing.

    ``app_managed`` (optional) maps the placement of storage your app created itself to its database URL.
    """

    def __init__(self, api: SyncMaturaAPI, upgrade: Upgrade, *, contract_tables: bool = True,
                 app_managed: Callable[[dict[str, Any]], URL | str | None] | None = None,
                 driver: str = "postgresql+psycopg", engine_options: dict[str, Any] | None = None,
                 statement_timeout_ms: int = 0):
        self.api = api
        self.upgrade = upgrade
        self.contract_tables = contract_tables
        self.app_managed = app_managed
        self.driver = driver
        self.engine_options = dict(engine_options or {})
        self.statement_timeout_ms = statement_timeout_ms

    def migrate_all(self, tenants: Iterable[str] | None = None,
                    progress: Callable[[TenantResult], None] | None = None) -> MigrationReport:
        """Migrate every tenant that enabled the app (or ``tenants``), one after another. A tenant that fails is
        reported and the others go on. Tenants not provisioned yet, suspended or being deleted are skipped."""
        if tenants is None:
            tenants = self.api.tenants()  # every page of the index
        report = MigrationReport()
        done: dict[Any, str | None] = {}  # storage already migrated in this run -> the error, if it failed
        for tenant in tenants:
            result = self.migrate_tenant(tenant, done)
            report.results.append(result)
            if progress:
                progress(result)
        return report

    def migrate_tenant(self, tenant: str, done: dict[Any, str | None] | None = None) -> TenantResult:
        """Migrate one tenant's storage and, when its placement waits for that, report it ready. Never raises for
        what went wrong with the tenant: see the result."""
        mode = None
        try:
            tid = tenant_id_of(tenant)
            placement = self.api.placement(tid)
            mode, state = placement.get("mode"), placement.get("state")
            if str(placement.get("tenant_id", "")).lower() != tid:
                raise MigrationError("maturad answered with another tenant's placement")
            if state not in ("provisioned", "migrating", "ready"):
                return TenantResult(tid, "skipped", f"placement {state}", mode)
            url, kwargs, target = self._connection(tid, placement)
            if url is None:
                return TenantResult(tid, "skipped", "app-managed storage: no app_managed URL for it", mode)
            self._run(url, kwargs, target, done, self._renewal(tid) if placement.get("manager") == "platform" else None)
        except Exception as exc:  # noqa: BLE001 - one tenant's failure must not stop the others
            return self._outcome(str(tenant), exc, mode)
        if state == "ready":
            return TenantResult(tid, "migrated", mode=mode)
        try:
            self.api.placement_ready(tid)
        except Exception as exc:  # noqa: BLE001
            return TenantResult(tid, "failed", f"migrated, but reporting it ready failed: {_first_line(exc)}", mode)
        return TenantResult(tid, "migrated", mode=mode, reported_ready=True)

    def handle_event(self, event: dict[str, Any]) -> TenantResult | None:
        """The hook for ``placement.provisioned``: migrate the new tenant and report it ready; other events are
        ignored. Call it after the event has been applied and committed, outside that transaction (for example
        ``webhook_router(..., after_commit=migrator.handle_event)``), never from a ``Contract.on`` hook: the
        migration would wait for locks the event's transaction holds. If it fails, the event does not come again; the
        next run of the command picks the tenant up."""
        if event.get("type") != "matura.placement.provisioned":
            return None
        placement = (event.get("data") or {}).get("placement") or {}
        result = self.migrate_tenant(placement.get("tenant_id", ""))
        if result.status == "failed":
            log.error("matura: migrating tenant %s failed: %s", result.tenant, result.detail)
        return result

    def _connection(self, tenant: str, placement: dict[str, Any]) -> tuple[Any, dict[str, Any], MigrationTarget]:
        mode = str(placement.get("mode"))
        schema = placement.get("schema_name")
        if placement.get("manager") != "platform":
            url = self.app_managed(placement) if self.app_managed else None
            if url is None:
                return None, {}, MigrationTarget(tenant, mode, "")
            url = make_url(url)
            return url, dict(self.engine_options), MigrationTarget(tenant, mode, url.database or "", schema)
        credentials = Credentials.from_response(tenant, self.api.credentials(tenant, migrate=True))
        url, kwargs = engine_arguments(credentials, self.driver, "matura-migrate", self.engine_options)
        path = credentials.search_path_setting if credentials.search_path else None
        return url, kwargs, MigrationTarget(tenant, credentials.mode, credentials.database,
                                            credentials.search_path, path)

    def _renewal(self, tenant: str) -> Callable[[str], str]:
        return lambda _refused: str(self.api.credentials(tenant, migrate=True)["password"])

    def _run(self, url: URL, kwargs: dict[str, Any], target: MigrationTarget,
             done: dict[Any, str | None] | None, renew: Callable[[str], str] | None = None) -> None:
        key = (url.host, url.port, url.database, url.username, target.schema)
        if done is not None and key in done:
            if done[key] is not None:
                raise MigrationError(done[key])
            return
        engine = create_engine(url, poolclass=NullPool, **kwargs)
        if renew is not None:
            log_in_again(engine, renew)
        try:
            with engine.connect() as connection:
                # first, so that neither the wait for the lock nor the migration runs under the plan's limits
                connection.execute(text("SELECT set_config('statement_timeout', :t, false), "
                                        "set_config('idle_in_transaction_session_timeout', '0', false)"),
                                   {"t": str(self.statement_timeout_ms)})
                # one migrator at a time in this database or schema; the lock goes with the connection
                connection.execute(text("SELECT pg_advisory_lock(hashtextextended(:k, 0))"),
                                   {"k": "matura.migrate:" + (target.schema or "")})
                if target.schema:
                    # the app's own storage: its schema alone, since its public may hold what every tenant shares
                    path = target.search_path or '"' + target.schema.replace('"', '""') + '"'
                    connection.execute(text("SELECT set_config('search_path', :p, false)"), {"p": path})
                connection.commit()
                if self.contract_tables:
                    with connection.begin():
                        Contract("postgresql").create_sync(connection, rls=target.mode == "shared")
                self.upgrade(connection, target)
                if connection.in_transaction():
                    connection.commit()
        except Exception as exc:
            if done is not None:
                done[key] = _first_line(exc)
            raise
        else:
            if done is not None:
                done[key] = None
        finally:
            engine.dispose()

    def _outcome(self, tenant: str, exc: Exception, mode: str | None) -> TenantResult:
        verdict = classify(tenant, exc)[0] if isinstance(exc, httpx.HTTPError) else None
        if isinstance(verdict, TenantSuspended):
            return TenantResult(tenant, "skipped", "the organisation is suspended", mode)
        if isinstance(verdict, TenantNotReady):
            return TenantResult(tenant, "skipped", verdict.detail, mode)
        return TenantResult(tenant, "failed", _first_line(exc), mode)


def _first_line(exc: BaseException) -> str:
    lines = str(exc).strip().splitlines()
    return f"{type(exc).__name__}: {lines[0][:500]}" if lines else type(exc).__name__


def main(argv: list[str] | None = None, *, api: SyncMaturaAPI | None = None) -> int:
    """The command. Exit status 0 when no tenant failed, 1 when one did, 2 when it could not start."""
    parser = argparse.ArgumentParser(prog="matura-migrate", description="Migrate the app's tenants and report them "
                                     "ready. The app's own secret is read from MATURA_APP_SECRET, else MATURA_CLIENT_SECRET.")
    which = parser.add_mutually_exclusive_group(required=True)
    which.add_argument("--all-tenants", action="store_true", help="every tenant that enabled the app")
    which.add_argument("--tenant", action="append", help="a tenant id (may be repeated)")
    parser.add_argument("--alembic", default="alembic.ini", help="Alembic configuration (default alembic.ini)")
    parser.add_argument("--revision", default="head")
    parser.add_argument("--statement-timeout-ms", type=int, default=0,
                        help="statement_timeout of the migrating session (default 0, none)")
    parser.add_argument("--no-contract-tables", action="store_true",
                        help="your migrations create the matura_* tables themselves")
    parser.add_argument("--api", default=os.environ.get("MATURA_API"), help="maturad's URL (MATURA_API)")
    parser.add_argument("--app", default=os.environ.get("MATURA_APP"), help="the app's slug (MATURA_APP)")
    parser.add_argument("--client-id", default=os.environ.get("MATURA_CLIENT_ID"),
                        help="MATURA_CLIENT_ID (default: the app's slug)")
    args = parser.parse_args(argv)
    if api is None:
        secret = os.environ.get("MATURA_APP_SECRET") or os.environ.get("MATURA_CLIENT_SECRET")
        if not (args.api and args.app and secret):
            parser.error("set MATURA_API, MATURA_APP and MATURA_APP_SECRET")
        api = SyncMaturaAPI(args.api, args.app, args.client_id or args.app, secret, timeout=30.0)
    if not os.path.isfile(args.alembic):
        parser.error(f"no Alembic configuration at {args.alembic}")
    migrator = Migrator(api, alembic_upgrade(args.alembic, args.revision),
                        contract_tables=not args.no_contract_tables,
                        statement_timeout_ms=args.statement_timeout_ms)

    def show(r: TenantResult) -> None:
        note = r.detail or ("reported ready" if r.reported_ready else "")
        print(f"{r.tenant}  {r.mode or '-':8}  {r.status:8}  {note}".rstrip(), flush=True)

    try:
        report = migrator.migrate_all(None if args.all_tenants else args.tenant, progress=show)
    except httpx.HTTPError as exc:
        print(f"matura-migrate: cannot list the tenants: {exc}", file=sys.stderr)
        return 2
    print(f"{len(report.with_status('migrated'))} migrated, {len(report.with_status('skipped'))} skipped, "
          f"{len(report.with_status('failed'))} failed")
    return 0 if report.ok else 1


if __name__ == "__main__":
    sys.exit(main())
