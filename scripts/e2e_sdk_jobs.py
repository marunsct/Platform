# SPDX-License-Identifier: Apache-2.0
"""``matura.celery`` against the real control plane, the Valkey driver, a real server and real Celery workers
(technical specification §7.9.8). scripts/e2e_sdk_routing.py runs it with the maturad it started.

An app with a Postgres service, a ``valkey`` broker and a ``celery`` service: two tenants in the shared mode of the
broker and one with a Valkey user of its own. The worker, beat and publisher run as Celery's own processes, logged in
as the user the driver made, which must be refused nothing Celery does; every task runs in its own tenant's storage;
what has no tenant, an unknown one or a suspended one is not run; and nothing outside the app's key space is touched.
"""

from __future__ import annotations

import asyncio
import contextlib
import json
import os
import secrets
import signal
import subprocess
import sys
import tempfile
import time
import uuid
from pathlib import Path

import redis
from e2e_sdk_cache import instance, rotate
from e2e_sdk_routing import ROOT, api_of, check, owner_engine, wait_for
from redis.exceptions import NoPermissionError
from sqlalchemy import text

from matura import Contract, MaturaAPI, NoTenant, ddl
from matura.migrate import Migrator, alembic_upgrade
from matura.tenantsync import TenantSync

SERVICE = "queue"


def make_world(control, admin_url: str, control_url: str) -> dict:
    slug = f"rj{secrets.token_hex(4)}"
    control.call("PUT", f"/admin/v1/apps/{slug}", {
        "slug": slug, "name": "Jobs",
        "auth": {"redirect_uris": ["http://localhost/cb"], "public_client": True},
        "roles": [{"name": "admin", "permissions": ["note.read"]}], "default_role": "admin", "owner_role": "admin",
        "tenancy": {"modes": ["shared"], "managers": ["platform"], "extensions": ["pg_trgm"]},
        "services": [
            {"name": SERVICE, "kind": "valkey", "modes": ["shared", "tenant"], "manager": "platform"},
            {"name": "jobs", "kind": "celery", "broker": SERVICE, "results": SERVICE, "database": "main"}]})
    made = control.call("POST", f"/admin/v1/apps/{slug}/secrets", {"label": "jobs"}, 201)
    return {"url": control.base, "app": slug, "client_id": made["client_id"], "secret": made["secret"],
            "operator": control.headers, "control": control_url, "valkey": admin_url,
            "tenants": {"shared": [], "schema": [], "database": []}}


def enable(control, w: dict, name: str, plan: str | None = None) -> str:
    body = {"slug": f"{w['app']}-{name}", "name": name, **({"plan": plan} if plan else {})}
    tid = control.call("POST", "/v1/tenants", body, 201)["id"]
    control.call("PUT", f"/v1/tenants/{tid}/apps/{w['app']}")
    w["tenants"]["shared"].append(tid)  # of the database; the broker's mode follows the plan
    return tid


class Processes:
    def __init__(self, w: dict, folder: Path):
        self.folder = folder
        self.env = {**os.environ, "MATURA_JOBS_E2E": json.dumps(w),
                    "PYTHONPATH": str(ROOT / "scripts") + os.pathsep + os.environ.get("PYTHONPATH", "")}
        self.running: list[subprocess.Popen] = []

    def start(self, name: str, *arguments: str) -> subprocess.Popen:
        with (self.folder / f"{name}.log").open("w") as out:
            process = subprocess.Popen([sys.executable, "-m", "celery", "-A", "e2e_jobs_app", *arguments], env=self.env,
                                       stdout=out, stderr=subprocess.STDOUT, start_new_session=True, cwd=self.folder)
        self.running.append(process)
        return process

    def worker(self, name: str, *arguments: str) -> subprocess.Popen:
        return self.start(name, "worker", "-n", f"{name}@e2e", "-l", "info", "-E", *arguments)

    def log(self, name: str) -> str:
        return (self.folder / f"{name}.log").read_text(errors="replace")

    def command(self, *arguments: str) -> None:
        done = subprocess.run([sys.executable, "-m", "celery", "-A", "e2e_jobs_app", *arguments], env=self.env,
                              capture_output=True, text=True, timeout=60, cwd=self.folder)
        check(done.returncode == 0, f"celery {' '.join(arguments)} under the app's user {done.stderr[-2000:]}")

    def kill(self, process: subprocess.Popen, how: int = signal.SIGKILL) -> None:
        with contextlib.suppress(ProcessLookupError):
            os.killpg(process.pid, how)
        process.wait(timeout=30)

    def stop(self) -> None:
        for process in self.running:
            if process.poll() is None:
                self.kill(process)


def get(result, seconds: float = 30.0):
    return result.get(timeout=seconds, interval=0.1)


def until_answered(what: str, call, seconds: float = 30.0):
    """A call retried while this process's own connections come back."""
    def attempt():
        with contextlib.suppress(redis.exceptions.RedisError, OSError):
            return call()
        return None

    return wait_for(what, attempt, seconds)


def canvas(module, one: str) -> None:
    from celery import chain, chord, group

    jobs = module.jobs
    with jobs.acting_for(one):
        check(get(chain(module.who.s(), module.who_after.s())()) == [one, one], "a chain stays with its tenant")
        check(get(chord([module.who.s(), module.who.s()], module.gather.s())()) == [one, one, one],
              "a chord and its body run for the tenant")
        check(get(group(module.who.s(), module.who.s())()) == [one, one], "a group")
        check(get(module.who.s().apply_async(link=module.who_after.s())) == one, "a task with a callback")
        check(get(module.flaky.delay()) == [one, 1], "a retry keeps its tenant")
        check(get(jobs.AsyncResult(get(module.spawn.delay()))) == one, "a task's own task inherits its tenant")
        check(get(module.who.apply_async(countdown=2)) == one, "a task with a countdown")
        check(get(module.who.starmap([()]).apply_async()) == [one], "starmap")
        check(get(module.write_note.apply_async(("priority",), priority=9)) == one, "a priority")
        late = module.who.apply_async(expires=0)
        wait_for("the expired task", lambda: late.state == "REVOKED")
        again = module.who.delay()
        get(again)
        again.forget()
        check(True, "expiry and forgetting a result")
    check(get(module.nobody.delay()) == "None", "a tenantless task runs without a tenant")


def control_commands(module, one: str) -> None:
    jobs = module.jobs
    inspect = jobs.control.inspect(timeout=3)
    check(len(jobs.control.ping(timeout=3)) == 1, "remote control: ping")
    with jobs.acting_for(one):
        running = module.sleep.delay(60)
        wait_for("the task to run", lambda: any((inspect.active() or {}).values()))
        check(bool(inspect.stats()) and bool(inspect.registered()) and bool(inspect.active_queues())
              and inspect.reserved() is not None and inspect.scheduled() is not None,
              "inspect: active, stats, registered, queues, reserved, scheduled")
        running.revoke(terminate=True)
        wait_for("the revocation", lambda: running.state == "REVOKED")
        waiting = module.write_note.apply_async(("revoked",), countdown=3)
        waiting.revoke()
        wait_for("the revocation of a waiting task", lambda: waiting.state == "REVOKED")
        check("revoked" not in get(module.read_notes.delay()), "revoke stops a running and a waiting task")
    for reply in (jobs.control.rate_limit("e2e_jobs_app.who", "1000/s", reply=True),
                  jobs.control.pool_grow(1, reply=True), jobs.control.pool_shrink(1, reply=True),
                  jobs.control.add_consumer("extra", reply=True), jobs.control.cancel_consumer("extra", reply=True),
                  jobs.control.disable_events(reply=True), jobs.control.enable_events(reply=True)):
        assert reply and "error" not in json.dumps(reply), reply
    check(True, "rate limits, pool size, queues and events are changed by remote control")
    seen: set[str] = set()
    with jobs.connection_for_read() as connection:
        deadline = time.monotonic() + 30

        published = []

        def on(event):
            seen.add(event["type"])
            if not published:  # the monitor listens now
                with jobs.acting_for(one):
                    published.append(module.who.delay())
            done = {"task-succeeded", "worker-heartbeat"} <= seen
            receiver.should_stop = done or time.monotonic() > deadline

        receiver = jobs.events.Receiver(connection, handlers={"*": on})
        with contextlib.suppress(TimeoutError):
            receiver.capture(limit=None, timeout=10)
    check({"task-received", "task-started", "task-succeeded", "worker-heartbeat"} <= seen,
          f"events reach a monitor: {sorted(seen)}")


def refusals(module, w: dict, one: str, outsider: str, processes: Processes) -> None:
    try:
        module.write_note.delay("no tenant")
        raise AssertionError("a task without a tenant was published")
    except NoTenant:
        check(True, "publishing without a tenant is refused")
    # whoever holds the broker's login can write any headers: this is what the worker still checks
    from celery import Celery

    login = module.api.app_binding_credentials(SERVICE)
    url = login["uri"]
    plain = Celery(broker=url, backend=url)
    keyspace = f"{w['app']}:{SERVICE}:celery:"
    plain.conf.update(broker_transport_options={"global_keyprefix": keyspace, "fanout_patterns": False},
                      result_backend_transport_options={"global_keyprefix": keyspace})
    bare = plain.send_task("e2e_jobs_app.write_note", ("forged bare",))
    wait_for("the task without a header to be refused", lambda: bare.state == "FAILURE")
    check("names no organisation" in str(bare.result), "a message without a tenant header is refused")
    for who, what in ((str(uuid.uuid4()), "an organisation that does not exist"),
                      (outsider, "an organisation that does not use the app")):
        sent = plain.send_task("e2e_jobs_app.write_note", ("forged",), headers={"matura_tenant": who})
        wait_for(f"{what} to be dropped", lambda i=sent.id, t=who: f"[{i}] of organisation {t} dropped"
                 in processes.log("main"))
        check(sent.state != "SUCCESS", f"a task for {what} is dropped")
    forged = plain.send_task("e2e_jobs_app.who", headers={"matura_tenant": one})
    check(get(forged) == one, "NOT prevented: a holder of the broker's login publishes for any tenant that may run")


def suspension(control, module, one: str, two: str, processes: Processes) -> None:
    jobs = module.jobs
    with jobs.acting_for(one):
        waiting = module.write_note.apply_async(("while suspended",), countdown=5)
    control.suspend(one)
    wait_for("the suspended tenant's task to be dropped",
             lambda: f"[{waiting.id}] of organisation {one} dropped" in processes.log("main"))
    with jobs.acting_for(two):
        check(get(module.who.delay()) == two, "its neighbour's tasks run")
    check(jobs.for_each_tenant(module.report) >= 1, "a task for each tenant is published")
    control.resume(one)

    def back():
        with jobs.acting_for(one):
            sent = module.read_notes.delay()
        with contextlib.suppress(Exception):
            return get(sent, 3)
        return None

    notes = wait_for("the resumed tenant's tasks", back)
    check("while suspended" not in notes, "a suspended tenant's task is not run, and resumed it is served again")


def migrate(w: dict, project: str) -> None:
    """The app's tables and the contract tables in the shared database, kept by TenantSync from the real feed."""
    api = api_of(w)
    for tid in w["tenants"]["shared"]:
        wait_for(f"{tid}'s database", lambda t=tid: api.placement(t)["state"] == "provisioned")
    report = Migrator(api, alembic_upgrade(project)).migrate_all()
    check(report.ok and not report.with_status("skipped"), f"the app's tenants are migrated: {report.results}")

    async def contract() -> None:
        engine, _ = owner_engine(api, w["tenants"]["shared"][0])
        try:
            async with engine.begin() as connection:
                for statement in ddl("postgresql", rls=True):
                    await connection.execute(text(statement))
        finally:
            await engine.dispose()
        sync = TenantSync(MaturaAPI(w["url"], w["app"], w["client_id"], w["secret"]), Contract("postgresql"))
        try:
            synced = await sync.catch_up()
            check(synced.ok and not synced.waiting, f"the contract tables are kept: {synced}")
        finally:
            await sync.api.aclose()

    asyncio.run(contract())


def checks(control, control_url: str, valkey: str, project: str, apps: list[str]) -> None:
    """``apps`` gets the app made here, for the caller to remove with its roles and database."""
    suffix = secrets.token_hex(4)
    made = instance(control, "jobs-" + suffix, valkey)
    control.call("PUT", "/admin/v1/plans/rt-jobs-tenant", {
        "name": "Queue of its own", "limits": {"services": {"valkey": {"mode": "tenant"}}}})
    admin = redis.Redis.from_url(valkey, decode_responses=True)
    admin.execute_command("ACL", "LOG", "RESET")
    before = set(admin.scan_iter(count=1000))
    w = make_world(control, valkey, control_url)
    apps.append(w["app"])
    print(f"\n== Celery: app {w['app']}", flush=True)
    with tempfile.TemporaryDirectory(prefix="matura-jobs-") as folder:
        processes = Processes(w, Path(folder))
        try:
            main = processes.worker("main", "-c", "2")
            wait_for("the worker to wait for the app binding", lambda: "no app binding" in processes.log("main"))
            check(main.poll() is None, "before any tenant shares the broker, the worker waits")
            one, two = enable(control, w, "one"), enable(control, w, "two")
            own = enable(control, w, "own", "rt-jobs-tenant")
            outsider = control.call("POST", "/v1/tenants", {"slug": f"{w['app']}-out", "name": "out"}, 201)["id"]
            migrate(w, project)
            for tid in (one, two, own):
                wait_for(f"{tid}'s queue", lambda t=tid: api_of(w).binding(t, SERVICE)["state"]
                         in ("provisioned", "ready"))
            check(api_of(w).binding(own, SERVICE)["mode"] == "tenant", "one tenant has a Valkey user of its own")
            wait_for("the worker to be ready", lambda: "main@e2e ready." in processes.log("main"), 120)

            os.environ["MATURA_JOBS_E2E"] = json.dumps(w)
            import e2e_jobs_app as module

            jobs = module.jobs
            for tid in (one, two, own):
                with jobs.acting_for(tid):
                    check(get(module.write_note.delay("of " + tid)) == tid, "a task runs for the tenant that sent it")
            for tid in (one, two, own):
                with jobs.acting_for(tid):
                    got = get(module.read_notes.delay())
                check(got == ["of " + tid], f"and in that tenant's data only: {got}")
            canvas(module, one)
            control_commands(module, one)
            processes.command("status")
            processes.command("inspect", "ping")
            refusals(module, w, one, outsider, processes)
            suspension(control, module, one, two, processes)

            with jobs.acting_for(two):
                marker = str(Path(folder) / "die")
                check(get(module.die_once.delay(marker), 60) == two,
                      "a task whose worker process died is delivered again")
                marker = str(Path(folder) / "held")
                held = module.held.apply_async((marker,), queue="held")
            first = processes.worker("held1", "-Q", "held", "-c", "1")
            wait_for("the held task to start", lambda: Path(marker).exists())
            processes.kill(first)
            second = processes.worker("held2", "-Q", "held", "-c", "1")
            check(get(held, 90) == two, "after the visibility timeout another worker runs a killed worker's task")
            processes.kill(second, signal.SIGTERM)

            beat = processes.start("beat", "beat", "-l", "info", "-s", str(Path(folder) / "beat.db"))

            def reports(tid: str) -> int:
                with jobs.acting_for(tid):
                    return get(module.read_notes.delay()).count("report")

            had = {tid: reports(tid) for tid in (one, two, own)}
            wait_for("beat's tasks in every tenant", lambda: all(reports(t) > had[t] for t in had))
            check(True, "beat publishes one entry, and each tenant's task runs in its own data")
            processes.kill(beat, signal.SIGTERM)

            # passwords replaced and every connection closed under the running worker
            old = module.api.app_binding_credentials(SERVICE)
            rotate(control_url, w["app"])
            new = module.api.app_binding_credentials(SERVICE)
            check(old["password"] != new["password"], "the broker's password is replaced")
            admin.execute_command("CLIENT", "KILL", "USER", new["username"])

            def after():
                with jobs.acting_for(one):
                    return get(module.who.delay(), 10)

            check(until_answered("a task after the rotation", after, 90) == one,
                  "the worker and the publisher log in again with the new password")
            until_answered("remote control after the rotation", lambda: jobs.control.ping(timeout=3))
            processes.command("purge", "-f")
            check(bool(jobs.control.purge() is not None), "the queues are purged")

            denied = [e for e in admin.execute_command("ACL", "LOG") if _entry(e)["username"] == new["username"]]
            check(not denied, f"the app's user was refused nothing Celery did: {[_entry(e) for e in denied][:5]}")
            added = set(admin.scan_iter(count=1000)) - before
            outside = sorted(k for k in added if not k.startswith(keyspace_of(w)))
            check(bool(added) and not outside, f"every key Celery made is in the app's key space: {outside[:5]}")

            # a tenant with a user of its own reaches nothing of the broker
            c = api_of(w).binding_credentials(own, SERVICE)
            theirs = redis.Redis.from_url(c["uri"], decode_responses=True)
            for what, call in (
                    ("publish a task", lambda: theirs.lpush(keyspace_of(w) + "celery", "{}")),
                    ("read the queue", lambda: theirs.lrange(keyspace_of(w) + "celery", 0, -1)),
                    ("give a remote command", lambda: theirs.publish(keyspace_of(w) + "/0.celery.pidbox", "{}")),
                    ("listen to events", lambda: theirs.pubsub().execute_command(
                        "SUBSCRIBE", keyspace_of(w) + "/0.celeryev") or theirs.execute_command(
                        "PUBLISH", keyspace_of(w) + "/0.celeryev", "{}"))):
                try:
                    call()
                except NoPermissionError:
                    continue
                raise AssertionError(f"CROSSED: a tenant's own user could {what}")
            check(True, "a tenant with a user of its own cannot publish, read, command or listen on the broker")
            jobs.control.shutdown()
            wait_for("the worker to stop", lambda: main.poll() is not None)
            check(True, "remote control: shutdown")
        except BaseException:
            for name in ("main", "held1", "held2", "beat"):
                with contextlib.suppress(OSError):
                    print(f"--- the end of {name}.log ---\n{processes.log(name)[-6000:]}", file=sys.stderr)
            raise
        finally:
            processes.stop()
            # the checks that follow place their bindings elsewhere
            control.call("PATCH", f"/admin/v1/service-instances/{made}", {"status": "draining"})


def keyspace_of(w: dict) -> str:
    return f"{w['app']}:{SERVICE}:celery:"


def _entry(raw) -> dict:
    return raw if isinstance(raw, dict) else dict(zip(raw[::2], raw[1::2], strict=True))
