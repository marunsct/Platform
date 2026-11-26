# SPDX-License-Identifier: Apache-2.0
"""The cross-tenant suite of the SDKs' cache helpers against the real control plane, the Valkey driver and real
servers (technical specification §7.9.7). scripts/e2e_sdk_routing.py runs it with the maturad it started.

For each SDK, on one server and on a cluster (of one node): an app with a ``valkey`` service, two tenants in the shared
mode and two with a user of their own. The same names give each tenant its own keys and channels; in the tenant mode
the server refuses a tenant everything of another's; published messages reach their own tenant only; a suspended tenant
is refused and, resumed, served again; and passwords replaced in place fail no request.
"""

from __future__ import annotations

import asyncio
import contextlib
import json
import os
import secrets
import subprocess
import time
from pathlib import Path

import redis
from e2e_sdk_routing import ROOT, check, wait_for
from redis.exceptions import NoPermissionError

from matura import MaturaAPI, SyncMaturaAPI, TenantNotReady, TenantSuspended
from matura.cache import SyncTenantCaches, TenantCaches

SERVICE = "cache"


def instance(control, name: str, url: str) -> str:
    at = redis.connection.parse_url(url)
    made = control.call("POST", "/admin/v1/service-instances", {
        "kind": "valkey", "name": name, "host": at["host"], "port": at["port"], "admin_user": at["username"],
        "admin_password": at["password"], "sslmode": "disable"}, 201)
    test = control.call("POST", f"/admin/v1/service-instances/{made['id']}/test")
    check(test["ok"], f"the instance {name} passes its connection test: {test}")
    return made["id"]


def cache_world(control, language: str, admin: str) -> dict:
    slug = f"rc{language}{secrets.token_hex(4)}"
    control.call("PUT", f"/admin/v1/apps/{slug}", {
        "slug": slug, "name": "Cache " + language,
        "auth": {"redirect_uris": ["http://localhost/cb"], "public_client": True},
        "roles": [{"name": "admin", "permissions": ["note.read"]}], "default_role": "admin", "owner_role": "admin",
        "services": [{"name": SERVICE, "kind": "valkey", "modes": ["shared", "tenant"], "manager": "platform"}]})
    made = control.call("POST", f"/admin/v1/apps/{slug}/secrets", {"label": "cache"}, 201)
    world = {"url": control.base, "app": slug, "client_id": made["client_id"], "secret": made["secret"],
             "operator": control.headers, "valkey": admin, "shared": [], "tenant": []}
    api = SyncMaturaAPI(world["url"], slug, world["client_id"], world["secret"])
    for mode in ("shared", "tenant"):
        for n in (1, 2):
            body = {"slug": f"{slug}-{mode}-{n}", "name": f"{mode} {n}"}
            if mode == "tenant":
                body["plan"] = "rt-cache-tenant"
            tid = control.call("POST", "/v1/tenants", body, 201)["id"]
            control.call("PUT", f"/v1/tenants/{tid}/apps/{slug}")
            wait_for(f"{tid}'s binding", lambda t=tid: api.binding(t, SERVICE)["state"] == "provisioned")
            check(api.binding(tid, SERVICE)["mode"] == mode, f"a {mode}-mode binding is provisioned")
            api.binding_ready(tid, SERVICE)
            world[mode].append(tid)
    return world


def everyone(w: dict) -> list[str]:
    return [*w["shared"], *w["tenant"]]


async def refused(what: str, call) -> None:
    try:
        await call
    except NoPermissionError:
        return
    raise AssertionError(f"CROSSED: {what} was allowed")


async def received(pubsub, seconds: float = 1.0) -> list[str]:
    got, until = [], time.monotonic() + seconds
    while time.monotonic() < until:
        m = await pubsub.get_message(ignore_subscribe_messages=True, timeout=0.1)
        if m and m["type"] in ("message", "pmessage"):
            got.append(m["data"])
    return got


async def reconnect(client) -> None:
    """Close the client's idle connections, so that the next command logs in again."""
    if hasattr(client, "connection_pool"):
        await client.connection_pool.disconnect(inuse_connections=False)
    else:
        for node in client.get_nodes():
            await node.disconnect()


def rotate(control_url: str, app: str) -> None:
    import psycopg

    mine = "app_id = (SELECT id FROM app WHERE slug = %s) AND state <> 'deleted'"
    with psycopg.connect(control_url, autocommit=True) as c:
        c.execute(f"UPDATE binding SET password_changed_at = now() - interval '1000 days' WHERE {mine}", (app,))
        wait_for("the passwords to be replaced", lambda: c.execute(
            f"SELECT count(*) FROM binding WHERE {mine} AND (pending_role_secret IS NOT NULL "
            "OR password_changed_at < now() - interval '1 day')", (app,)).fetchone()[0] == 0)


async def python_checks(control, w: dict, where: str) -> None:
    api = MaturaAPI(w["url"], w["app"], w["client_id"], w["secret"])
    sync_api = SyncMaturaAPI(w["url"], w["app"], w["client_id"], w["secret"])
    # credentials trusted for an hour: only a refused login or an event makes the helpers ask again
    options = {"max_age": 3600.0, "client_options": {"decode_responses": True}}
    caches, blocking = TenantCaches(api, **options), SyncTenantCaches(sync_api, **options)
    tenants = everyone(w)
    try:
        # reads
        for tid in tenants:
            async with caches.for_tenant(tid) as c:
                await c.client.set(c.key("greeting"), "of " + tid)
                await c.client.hset(c.key("{braces}"), "f", tid)
        for tid in tenants:
            async with caches.for_tenant(tid) as c:
                check(await c.client.get(c.key("greeting")) == "of " + tid
                      and await c.client.hget(c.key("{braces}"), "f") == tid,
                      f"{where} {c.mode}: the same names give each tenant its own keys (async)")
            with blocking.for_tenant(tid) as s:
                check(s.client.get(s.key("greeting")) == "of " + tid, f"{where} {s.mode}: and the sync helper")
        creds = {tid: await caches.credentials(tid) for tid in tenants}
        for attacker in w["tenant"]:
            async with caches.for_tenant(attacker) as c:
                for victim in tenants:
                    if victim == attacker:
                        continue
                    key, channel = creds[victim].key_prefix + "greeting", creds[victim].key_prefix + "events"
                    await refused("a read", c.client.get(key))
                    await refused("a write", c.client.set(key, "forged"))
                    await refused("a delete", c.client.delete(key))
                    await refused("a publication", c.client.publish(channel, "forged"))
                    for method, name in (("subscribe", channel), ("psubscribe", creds[victim].key_prefix + "*")):
                        p = c.client.pubsub()
                        try:
                            async def listen(p=p, method=method, name=name):
                                await getattr(p, method)(name)
                                await p.get_message(timeout=2)

                            await refused("a subscription", listen())
                        finally:
                            await p.aclose()
                await refused("a flush", c.client.execute_command("FLUSHDB"))
                await refused("a scan", c.client.execute_command("SCAN", "0"))
        check(True, f"{where} tenant mode: the server refuses another tenant's keys and channels, SCAN and FLUSHDB")
        one, two = w["shared"]
        async with caches.for_tenant(one) as c:
            for victim in w["tenant"]:
                await refused("the shared user", c.client.get(creds[victim].key_prefix + "greeting"))
            check(await c.client.get(creds[two].key_prefix + "greeting") == "of " + two,
                  f"{where} shared mode: reaches no tenant with a user of its own; between shared tenants only the "
                  "helper's prefix separates (a hand-built key reads the other)")

        # publish and subscribe: everybody listens and speaks on the channel of the same name
        held = {tid: caches.for_tenant(tid) for tid in tenants}
        open_ = {tid: await held[tid].__aenter__() for tid in tenants}
        listeners = {}
        for tid, c in open_.items():
            p = listeners[(tid, "channel")] = c.client.pubsub()
            await p.subscribe(c.channel("events"))
            if c.mode == "tenant":
                p = listeners[(tid, "pattern")] = c.client.pubsub()
                await p.psubscribe(c.pattern())
        for p in listeners.values():
            await received(p, 0.3)
        for tid, c in open_.items():
            await c.client.publish(c.channel("events"), "from " + tid)
        for (tid, how), p in listeners.items():
            got = await received(p)
            check(got == ["from " + tid], f"{where} {open_[tid].mode}: its {how} subscriber hears its own only: {got}")
            await p.aclose()
        for tid in tenants:
            await held[tid].__aexit__(None, None, None)

        # suspension
        cursor = str((await api.snapshot())["cursor"])

        async def events():
            nonlocal cursor
            page = await api.changes(cursor)
            cursor = str(page["next_cursor"])
            for e in page["items"]:
                caches.handle_event(e)
                blocking.handle_event(e)

        for mode in ("shared", "tenant"):
            tid, neighbour = w[mode]
            async with caches.for_tenant(tid) as before:
                await before.client.ping()
                control.suspend(tid)
                if mode == "tenant":
                    # no event reaches the helper: the server alone ends the tenant's session
                    until = time.monotonic() + 60
                    while True:
                        try:
                            await before.client.get(before.key("greeting"))
                        except TenantSuspended:
                            why = "and the helper says why"
                            break
                        # redis-py's cluster client reports its own error: the next for_tenant says why
                        except Exception as exc:  # noqa: BLE001
                            if before.prefix.startswith("{"):
                                why = f"and the cluster client fails with {type(exc).__name__}"
                                break
                            assert isinstance(exc, redis.exceptions.RedisError), exc
                        assert time.monotonic() < until, "a suspended tenant's client still works"
                        await asyncio.sleep(0.1)
                    for _ in range(3):
                        works = False
                        with contextlib.suppress(Exception):
                            await before.client.get(before.key("greeting"))
                            works = True
                        assert not works, "a suspended tenant's client works again"
                    check(True, f"{where} tenant mode: the server closes a suspended tenant's connections, {why}")
            # the feed shows an event a moment after the change: read until it is there
            until = time.monotonic() + 60
            while True:
                await events()
                try:
                    async with caches.for_tenant(tid):
                        pass
                except TenantSuspended:
                    check(True, f"{where} {mode}: a suspended tenant is refused (async)")
                    break
                assert time.monotonic() < until, f"{mode}: a suspended tenant is still served"
                await asyncio.sleep(0.1)
            try:
                with blocking.for_tenant(tid):
                    raise AssertionError(f"{mode}: a suspended tenant was served")
            except TenantSuspended:
                check(True, f"{where} {mode}: a suspended tenant is refused (sync)")
            async with caches.for_tenant(neighbour) as c:
                check(await c.client.get(c.key("greeting")) == "of " + neighbour,
                      f"{where} {mode}: its neighbour is served")
            control.resume(tid)
            await events()
            until = time.monotonic() + 60
            while True:
                try:
                    async with caches.for_tenant(tid) as c:
                        back = await c.client.get(c.key("greeting"))
                    break
                except (TenantNotReady, TenantSuspended):
                    assert time.monotonic() < until, "the tenant did not come back"
                    await asyncio.sleep(0.05)
            check(back == "of " + tid, f"{where} {mode}: the resumed tenant is served again, its data intact")

        # passwords replaced in place, while the helpers hold the old ones
        for tid in tenants:
            with blocking.for_tenant(tid) as s:
                s.client.ping()
        for round_ in range(2):
            old = {tid: (await caches.credentials(tid)).password for tid in tenants}
            held = {tid: caches.for_tenant(tid) for tid in tenants}
            open_ = {tid: await held[tid].__aenter__() for tid in tenants}
            await asyncio.to_thread(rotate, w["control"], w["app"])
            for tid, c in open_.items():
                await reconnect(c.client)
                assert await c.client.get(c.key("greeting")) == "of " + tid
                assert (await caches.credentials(tid)).password != old[tid], "the helper kept the old password"
            for tid in tenants:
                await held[tid].__aexit__(None, None, None)
            for tid in tenants:
                with blocking.for_tenant(tid) as s:
                    if round_ == 0:
                        if hasattr(s.client, "connection_pool"):
                            s.client.connection_pool.disconnect(inuse_connections=False)
                        else:
                            for node in s.client.get_nodes():
                                node.redis_connection.connection_pool.disconnect(inuse_connections=False)
                    assert s.client.get(s.key("greeting")) == "of " + tid
        check(True, f"{where}: after passwords are replaced, new connections log in with no failed request")
    finally:
        await caches.aclose()
        blocking.close()
        await api.aclose()


def checks(control, control_url: str, valkey: str, cluster: str | None, go: str | None, typescript: bool) -> None:
    control.call("PUT", "/admin/v1/plans/rt-cache-tenant", {
        "name": "Cache of its own", "limits": {"services": {"valkey": {"mode": "tenant"}}}})
    suffix = secrets.token_hex(4)
    servers = [("one server", valkey, instance(control, "cache-" + suffix, valkey))]
    if cluster:
        servers.append(("cluster", cluster, None))
    for where, url, made in servers:
        if made is None:
            # new bindings go to the instances that are active
            control.call("PATCH", f"/admin/v1/service-instances/{servers[0][2]}", {"status": "draining"})
            instance(control, "cluster-" + suffix, url)

        def world(language: str, url: str = url, where: str = where) -> dict:
            w = cache_world(control, language, url)
            w["control"] = control_url
            print(f"\n== {language} on {where}: app {w['app']}", flush=True)
            return w

        asyncio.run(python_checks(control, world("py"), where))
        if go:
            subprocess.run([str(Path(go).resolve()), "-test.run", "^TestRealCache$", "-test.v", "-test.timeout", "5m"],
                           check=True, cwd=ROOT / "sdk" / "go",
                           env={**os.environ, "MATURA_CACHE_E2E": json.dumps(world("go"))})
        if typescript:
            ts = ROOT / "sdk" / "typescript"
            w = world("ts")
            subprocess.run(["npx", "--no-install", "tsc", "-p", "tsconfig.test.json"], check=True, cwd=ts)
            subprocess.run(["node", "--test", "--test-reporter=spec", "build-test/test/cache-e2e.test.js"], check=True,
                           cwd=ts, env={**os.environ, "MATURA_CACHE_E2E": json.dumps(w)})
