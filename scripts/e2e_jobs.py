# SPDX-License-Identifier: Apache-2.0
"""End-to-end check of the sample FastAPI and Celery app (e2e/fixtures/jobs_app.py) for two organisations, on the
Compose stack with its Valkey profile: Keycloak's tokens, a maturad in development authentication, the Postgres and
Valkey drivers, and the app's web, worker and beat processes (technical specification §7.9.8).

    MATURA_E2E_KEYCLOAK=… MATURA_E2E_MATURAD=… MATURA_E2E_JOBS=http://localhost:27010 \
    MATURA_E2E_COMPOSE="docker compose -p matura-e2e -f deploy/compose/compose.yaml -f e2e/compose.yaml
        --profile valkey --profile jobs" uv run --no-project --with requests python scripts/e2e_jobs.py

scripts/e2e.sh jobs does all of this.
"""

import os
import shlex
import subprocess
import sys
import time
import uuid

import requests

KC = os.environ["MATURA_E2E_KEYCLOAK"]
MD = os.environ["MATURA_E2E_MATURAD"]
JOBS = os.environ["MATURA_E2E_JOBS"]
COMPOSE = shlex.split(os.environ["MATURA_E2E_COMPOSE"])
RUN = uuid.uuid4().hex[:6]
APP = f"jobs-{RUN}"
PASSWORD = "correct-horse-battery"
KCA = f"{KC}/admin/realms/matura"


def check(ok, what):
    if not ok:
        raise SystemExit("FAIL " + what)
    print("PASS " + what, flush=True)


def wait_for(what, ready, seconds=90):
    until, last = time.monotonic() + seconds, None
    while time.monotonic() < until:
        try:
            got = ready()
            if got:
                return got
        except (requests.RequestException, AssertionError, KeyError) as exc:
            last = exc
        time.sleep(0.5)
    raise SystemExit(f"FAIL timed out waiting for {what} ({last})")


def compose(*arguments, env=None):
    done = subprocess.run([*COMPOSE, *arguments], env={**os.environ, **(env or {})}, capture_output=True, text=True,
                          timeout=900)
    if done.returncode:
        raise SystemExit(f"FAIL compose {' '.join(arguments)}:\n{done.stdout[-4000:]}\n{done.stderr[-4000:]}")
    return done.stdout


def must(r, *statuses):
    assert r.status_code in (statuses or (200, 201, 204)), \
        f"{r.request.method} {r.url}: {r.status_code} {r.text}"
    return r.json() if r.content else None


# --- Keycloak: the app's client and one person per organisation -------------------------------------------------------
def keycloak_admin():
    s = requests.Session()
    t = must(requests.post(f"{KC}/realms/master/protocol/openid-connect/token", data={
        "client_id": "admin-cli", "username": "admin", "password": "admin", "grant_type": "password"}))
    s.headers["Authorization"] = "Bearer " + t["access_token"]
    return s


def app_client():
    """The app's public client as an app's is set up: Matura's token mapper and the app as the audience; for this script
    only, the password grant. maturad may have created it already."""
    kc = keycloak_admin()
    mappers = [
        {"name": "matura", "protocol": "openid-connect", "protocolMapper": "matura-token-mapper", "config": {}},
        {"name": "audience", "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper",
         "config": {"included.client.audience": APP, "access.token.claim": "true"}}]
    client = {"clientId": APP, "enabled": True, "publicClient": True, "directAccessGrantsEnabled": True,
              "standardFlowEnabled": True, "redirectUris": ["http://localhost:9999/callback"]}
    found = must(kc.get(f"{KCA}/clients", params={"clientId": APP}))
    if not found:
        must(kc.post(f"{KCA}/clients", json={**client, "protocolMappers": mappers}))
        return
    at = f"{KCA}/clients/{found[0]['id']}"
    must(kc.put(at, json={**found[0], **client}))
    there = {m["protocolMapper"] for m in must(kc.get(at + "/protocol-mappers/models"))}
    for mapper in mappers:
        if mapper["protocolMapper"] not in there:
            must(kc.post(at + "/protocol-mappers/models", json=mapper))


def person(name):
    kc = keycloak_admin()
    email = f"{name}-{RUN}@jobs.e2e.test"
    must(kc.post(f"{KCA}/users", json={
        "username": email, "email": email, "emailVerified": True, "enabled": True, "firstName": name,
        "lastName": "Jobs", "credentials": [{"type": "password", "value": PASSWORD, "temporary": False}]}))
    uid = must(kc.get(f"{KCA}/users", params={"email": email, "exact": "true"}))[0]["id"]
    return email, uid


def token(email):
    t = must(requests.post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "client_id": APP, "grant_type": "password", "username": email, "password": PASSWORD, "scope": "openid"}))
    return {"Authorization": "Bearer " + t["access_token"]}


# --- maturad (development authentication) -----------------------------------------------------------------------------
def as_user(uid, email="operator@jobs.e2e.test", operator=False):
    headers = {"X-Matura-Dev-User": str(uid), "X-Matura-Dev-Email": email}
    if operator:
        headers["X-Matura-Dev-Operator"] = "true"
    return headers


OPERATOR = as_user(uuid.uuid4(), operator=True)


def matura(method, path, headers=None, body=None, want=()):
    return must(requests.request(method, MD + path, headers=headers or OPERATOR, json=body, timeout=15), *want)


def instance(path, body):
    made = matura("POST", path, body=body, want=(201,))
    got = matura("POST", f"{path}/{made['id']}/test")
    check(got["ok"], f"the {body['name']} instance passes its connection test: {got}")


def main():
    instance("/admin/v1/service-instances", {
        "kind": "postgres", "name": f"jobs-pg-{RUN}", "host": "postgres", "port": 5432, "admin_user": "postgres",
        "admin_password": "postgres-dev", "sslmode": "disable"})
    instance("/admin/v1/service-instances", {
        "kind": "valkey", "name": f"jobs-valkey-{RUN}", "host": "valkey", "port": 6379, "admin_user": "default",
        "admin_password": "matura-valkey-development-0001", "sslmode": "disable"})
    matura("PUT", f"/admin/v1/apps/{APP}", body={
        "slug": APP, "name": "Jobs sample",
        "auth": {"redirect_uris": ["http://localhost:9999/callback"], "public_client": True},
        "permissions": [{"name": "report.read"}, {"name": "report.write"}],
        "roles": [{"name": "editor", "permissions": ["report.read", "report.write"]}],
        "default_role": "editor", "owner_role": "editor",
        "tenancy": {"modes": ["shared"], "managers": ["platform"]},
        "services": [
            {"name": "queue", "kind": "valkey", "modes": ["shared"], "manager": "platform"},
            {"name": "jobs", "kind": "celery", "broker": "queue", "results": "queue", "database": "main"}]})
    secret = matura("POST", f"/admin/v1/apps/{APP}/secrets", body={"label": "e2e"}, want=(201,))
    app_client()
    env = {"MATURA_E2E_JOBS_APP": APP, "MATURA_E2E_JOBS_CLIENT_ID": secret["client_id"],
           "MATURA_E2E_JOBS_SECRET": secret["secret"]}

    tenants = {}
    for name in ("acme", "globex"):
        email, uid = person(name)
        owner = as_user(uid, email)
        matura("GET", "/v1/me", owner)
        t = matura("POST", "/v1/tenants", owner, {"slug": f"{name}-{RUN}", "name": name.title()}, want=(201,))
        matura("PUT", f"/v1/tenants/{t['id']}/apps/{APP}", owner)
        tenants[name] = {"id": t["id"], "email": email, "user": uid}

    def provisioned():
        for t in tenants.values():
            got = matura("GET", f"/v1/tenants/{t['id']}/placements")["items"]
            if not any(p["state"] in ("provisioned", "ready") for p in got):
                return False
        return True

    wait_for("the tenants' storage", provisioned)
    compose("build", "--quiet", "jobs-web", env=env)
    compose("run", "--rm", "--no-deps", "jobs-web", "python", "jobs_app.py", env=env)
    check(True, "every organisation's storage is migrated and ready")
    compose("up", "-d", "--no-deps", "jobs-web", "jobs-worker", "jobs-beat", env=env)

    def call(name, method, path, body=None):
        return requests.request(method, JOBS + path, headers=token(tenants[name]["email"]), json=body, timeout=30)

    wait_for("the sample app", lambda: call("acme", "GET", "/api/reports").status_code == 200)
    sent = {}
    for name in tenants:
        for n in (1, 2):
            got = must(call(name, "POST", "/api/reports", {"title": f"{name} {n}"}), 202)
            sent.setdefault(name, []).append(got["task"])
    for name in tenants:
        for task in sent[name]:
            wait_for(f"{name}'s task", lambda n=name, i=task: must(call(n, "GET", f"/api/reports/tasks/{i}"))
                     ["state"] == "SUCCESS")
    for name in tenants:
        got = must(call(name, "GET", "/api/reports"))["reports"]
        check(sorted(got) == [f"{name} 1", f"{name} 2"],
              f"{name}'s reports were built by the worker in its own data, and it sees only those: {got}")
    r = call("globex", "GET", f"/api/reports/tasks/{sent['acme'][0]}")
    check(r.status_code == 404, f"one organisation cannot ask after another's task: {r.status_code}")
    for name in tenants:
        wait_for(f"beat's count for {name}", lambda n=name: must(call(n, "GET", "/api/reports"))["counted"] == 2)
    check(True, "beat's one entry ran for each organisation")

    # suspension: a report that is waiting in the queue is not built
    acme = tenants["acme"]
    must(call("acme", "POST", "/api/reports", {"title": "acme while suspended", "delay": 12}), 202)
    held = token(acme["email"])  # issued before the suspension, still valid after it
    matura("POST", f"/admin/v1/tenants/{acme['id']}:suspend", body={"reason": "e2e"})
    wait_for("the suspended tenant to be refused", lambda: requests.post(
        f"{JOBS}/api/reports", headers=held, json={"title": "just after"}, timeout=30).status_code == 403)
    check(True, "a suspended organisation's request is refused")
    wait_for("the worker to drop the waiting task",
             lambda: f"of organisation {acme['id']} dropped" in compose("logs", "jobs-worker", env=env))
    got = must(call("globex", "POST", "/api/reports", {"title": "globex 3"}), 202)
    wait_for("the other organisation's task", lambda: must(call(
        "globex", "GET", f"/api/reports/tasks/{got['task']}"))["state"] == "SUCCESS")
    check(True, "the other organisation is served meanwhile")
    matura("POST", f"/admin/v1/tenants/{acme['id']}:resume")
    wait_for("the resumed tenant", lambda: call("acme", "GET", "/api/reports").status_code == 200)
    reports = must(call("acme", "GET", "/api/reports"))["reports"]
    # requests of the first seconds after the suspension may still be served: the SDK trusts what it holds for max_age
    check("acme while suspended" not in reports,
          f"resumed, the report that was waiting while it was suspended was never built: {reports}")

    denied = compose("exec", "-T", "valkey", "valkey-cli", "--no-auth-warning", "-a",
                     "matura-valkey-development-0001", "ACL", "LOG", env=env)
    check(f"{APP}.queue.app" not in denied, f"Valkey refused the app's user nothing: {denied[:2000]}")
    keys = compose("exec", "-T", "valkey", "valkey-cli", "--no-auth-warning", "-a",
                   "matura-valkey-development-0001", "--scan", env=env).split()
    mine = [k for k in keys if k.startswith(APP)]
    check(mine and all(k.startswith(f"{APP}:queue:celery:") for k in mine),
          f"the app's keys are Celery's, under its own prefix: {mine[:10]}")
    compose("stop", "jobs-web", "jobs-worker", "jobs-beat", env=env)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except BaseException:
        done = subprocess.run([*COMPOSE, "logs", "--no-color", "--tail", "60", "jobs-web", "jobs-worker", "jobs-beat"],
                              capture_output=True, text=True)
        print(done.stdout[-12000:], file=sys.stderr)
        raise
