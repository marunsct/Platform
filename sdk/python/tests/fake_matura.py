# SPDX-License-Identifier: Apache-2.0
"""maturad's placement API over a real PostgreSQL, for the routing tests: storage and roles are created the way the
provisioner creates them (internal/placement/provisioner.go), with password authentication, in a database set of its
own that :meth:`FakeMatura.drop` removes."""

from __future__ import annotations

import asyncio
import json
import os
import threading
import uuid
from datetime import UTC, datetime, timedelta
from typing import Any

import httpx
from sqlalchemy import create_engine, make_url, text
from sqlalchemy.pool import NullPool

PROBLEMS = "urn:matura:problem:"


def admin_url() -> str | None:
    return os.environ.get("MATURA_TEST_DATABASE_URL")


class FakeMatura:
    def __init__(self, app: str | None = None):
        self.app = app or "rt" + uuid.uuid4().hex[:10]
        self.admin = make_url(admin_url().replace("postgres://", "postgresql://", 1)).set(
            drivername="postgresql+psycopg")
        self.tenants: dict[str, dict[str, Any]] = {}
        self.calls: list[tuple[str, str]] = []  # (what, tenant)
        self.down = False
        self.before_credentials: Any = None  # called with the tenant before answering
        self.hang: threading.Event | None = None  # credentials are not answered until it is set
        self.arrived = 0  # credentials calls that came, answered or not
        self._databases: list[str] = []
        self._roles: list[str] = []
        self._passwords: dict[str, str] = {}

    # --- storage -----------------------------------------------------------------------------------------------------

    def _run(self, database: str | None, *statements: str) -> None:
        url = self.admin.set(database=database) if database else self.admin
        engine = create_engine(url, isolation_level="AUTOCOMMIT", poolclass=NullPool)
        with engine.connect() as c:
            for s in statements:
                c.exec_driver_sql(s)
        engine.dispose()

    def _role(self, name: str) -> str:
        if name not in self._passwords:
            self._passwords[name] = uuid.uuid4().hex + "@:/?#"  # characters a URL would need escaped
            self._run(None, f"CREATE ROLE {name} LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT "
                            f"PASSWORD '{self._passwords[name]}'".replace("%", "%%"))
            self._roles.append(name)
        return self._passwords[name]

    def _database(self, name: str, owner: str | None = None) -> bool:
        if name in self._databases:
            return False
        if owner:
            self._run(None, f"GRANT {owner} TO CURRENT_USER", f"CREATE DATABASE {name} OWNER {owner}")
        else:
            self._run(None, f"CREATE DATABASE {name}")
        self._databases.append(name)
        self._run(None, f"REVOKE ALL ON DATABASE {name} FROM PUBLIC")
        return True

    def tenant(self, mode: str, *, state: str = "provisioned", tenant: str | None = None) -> str:
        tid = tenant or str(uuid.uuid4())
        short = uuid.UUID(tid).hex[-12:]
        t: dict[str, Any] = {"id": tid, "mode": mode, "state": state, "manager": "platform", "suspended": False}
        if mode == "shared":
            db, owner, role = f"{self.app}_shared", f"{self.app}_owner", f"{self.app}_app"
            self._role(owner)
            self._role(role)
            if self._database(db, owner):
                self._run(None, f"GRANT CONNECT ON DATABASE {db} TO {role}")
                self._run(db, f"GRANT USAGE ON SCHEMA public TO {role}",
                          f"ALTER DEFAULT PRIVILEGES FOR ROLE {owner} IN SCHEMA public "
                          f"GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO {role}",
                          f"ALTER DEFAULT PRIVILEGES FOR ROLE {owner} IN SCHEMA public "
                          f"GRANT USAGE, SELECT ON SEQUENCES TO {role}",
                          f"ALTER SCHEMA public OWNER TO {owner}")
            t.update(database=db, user=role, owner=owner)
        elif mode == "schema":
            db, role, schema = f"{self.app}_bridge", f"{self.app}_t_{short}", f"t_{short}"
            self._role(role)
            self._database(db)
            self._run(None, f"GRANT CONNECT ON DATABASE {db} TO {role}", f"GRANT {role} TO CURRENT_USER")
            self._run(db, "REVOKE ALL ON SCHEMA public FROM PUBLIC",
                      f"CREATE SCHEMA IF NOT EXISTS {schema} AUTHORIZATION {role}",
                      f"ALTER ROLE {role} IN DATABASE {db} SET search_path = {schema}")
            t.update(database=db, user=role, owner=role, schema=schema)
        else:
            db, role = f"{self.app}_t_{short}", f"{self.app}_t_{short}"
            self._role(role)
            self._database(db, role)
            t.update(database=db, user=role, owner=role)
        self.tenants[tid] = t
        return tid

    def extension(self, tid: str, name: str = "pg_trgm") -> None:
        """What the provisioner does for an app that lists an extension: it lives in ``public``, which a schema
        tenant's role may use and find, not create in."""
        t = self.tenants[tid]
        self._run(t["database"], "SET search_path = public", f"CREATE EXTENSION IF NOT EXISTS {name}")
        if t["mode"] == "schema":
            self._run(t["database"], f"GRANT USAGE ON SCHEMA public TO {t['user']}",
                      f"ALTER ROLE {t['user']} IN DATABASE {t['database']} SET search_path = {t['schema']}, public")

    def rotate(self, tid: str) -> None:
        user = self.tenants[tid]["user"]
        self._passwords[user] = uuid.uuid4().hex
        self._run(None, f"ALTER ROLE {user} PASSWORD '{self._passwords[user]}'")

    def drop(self) -> None:
        for db in self._databases:
            self._run(None, f"DROP DATABASE IF EXISTS {db} WITH (FORCE)")
        for role in self._roles:
            self._run(None, f"DROP ROLE IF EXISTS {role}")

    # --- the API -----------------------------------------------------------------------------------------------------

    def credentials(self, tid: str, migrate: bool = False) -> dict[str, Any]:
        t = self.tenants[tid]
        user = t["owner"] if migrate else t["user"]
        out = {"host": self.admin.host, "port": self.admin.port or 5432, "sslmode": "disable",
               "database": t["database"], "user": user, "password": self._passwords[user], "mode": t["mode"],
               "expires_at": (datetime.now(UTC) + timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")}
        if t.get("schema"):
            out["search_path"] = t["schema"]
        if t.get("limit"):
            out["connection_limit"] = t["limit"]
        return out

    def placement(self, tid: str) -> dict[str, Any]:
        t = self.tenants[tid]
        return {"id": str(uuid.uuid5(uuid.NAMESPACE_URL, tid)), "tenant_id": tid, "mode": t["mode"],
                "manager": t["manager"], "state": t["state"], "version": 1, "db_server_id": "server-1",
                "database_name": t["database"], "schema_name": t.get("schema")}

    def answer(self, request: httpx.Request) -> httpx.Response:
        """:meth:`handle` for a synchronous client; credentials wait while ``hang`` says so."""
        if request.url.path.endswith("/credentials"):
            self.arrived += 1
            if self.hang is not None:
                self.hang.wait(30)
        return self.handle(request)

    async def answer_async(self, request: httpx.Request) -> httpx.Response:
        """:meth:`answer` for an asynchronous client."""
        if request.url.path.endswith("/credentials"):
            self.arrived += 1
            while self.hang is not None and not self.hang.is_set():
                await asyncio.sleep(0.005)
        return self.handle(request)

    def handle(self, request: httpx.Request) -> httpx.Response:
        if self.down:
            raise httpx.ConnectError("maturad is unreachable", request=request)

        def problem(status: int, typ: str) -> httpx.Response:
            return httpx.Response(status, json={"type": PROBLEMS + typ, "status": status, "detail": typ},
                                  headers={"content-type": "application/problem+json"})

        parts = request.url.path.split("/")  # "", v1, apps, <app>, snapshot | placements, <tid>[:action], …
        assert parts[3] == self.app
        if parts[4] == "snapshot":
            tid = request.url.params.get("tenant")
            if tid:
                return httpx.Response(200, json={"cursor": 1, "placement": self.placement(tid)})
            return httpx.Response(200, json={"cursor": 1, "tenants": sorted(self.tenants)})
        tid, _, action = parts[5].partition(":")
        if tid not in self.tenants:
            return problem(404, "not-found")
        t = self.tenants[tid]
        if len(parts) > 6:  # credentials
            self.calls.append(("credentials", tid))
            if self.before_credentials is not None:
                self.before_credentials(tid)
            if t["suspended"]:
                return problem(409, "tenant-suspended")
            if t["state"] not in ("provisioned", "migrating", "ready"):
                return problem(409, "conflict")
            migrate = json.loads(request.content or b"{}").get("purpose") == "migrate"
            return httpx.Response(200, json=self.credentials(tid, migrate))
        if action == "ready":
            self.calls.append(("ready", tid))
            if t["state"] not in ("provisioned", "migrating", "ready"):
                return problem(409, "conflict")
            t["state"] = "ready"
            return httpx.Response(200, json=self.placement(tid))
        self.calls.append(("placement", tid))
        return httpx.Response(200, json=self.placement(tid))

    def asked(self, what: str, tid: str) -> int:
        return self.calls.count((what, tid))


NOTES = ("CREATE TABLE note (id serial PRIMARY KEY, tenant_id uuid NOT NULL, body text NOT NULL)",
         "ALTER TABLE note ENABLE ROW LEVEL SECURITY", "ALTER TABLE note FORCE ROW LEVEL SECURITY",
         ("CREATE POLICY tenant_isolation ON note "
          "USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid)"))


def seed(fake: FakeMatura) -> None:
    """The same table in every tenant's storage, with one row "of <tenant>" each, written as the owning role."""
    done: set[tuple[str, str | None]] = set()
    for tid, t in fake.tenants.items():
        c = fake.credentials(tid, migrate=True)
        url = fake.admin.set(database=c["database"], username=c["user"], password=c["password"])
        engine = create_engine(url, poolclass=NullPool)
        with engine.begin() as conn:
            if (c["database"], t.get("schema")) not in done:
                done.add((c["database"], t.get("schema")))
                for s in NOTES:
                    conn.exec_driver_sql(s)
            conn.execute(text("SELECT set_config('matura.tenant_id', :t, true)"), {"t": tid})
            conn.execute(text("INSERT INTO note (tenant_id, body) VALUES (:t, :b)"), {"t": tid, "b": "of " + tid})
        engine.dispose()
        t["state"] = "ready"
