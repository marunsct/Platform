# SPDX-License-Identifier: Apache-2.0
"""deploy/test.sh: keycloak/adopt_realm.py against a stand-in for Keycloak (scripts/ci/adopt.sh has the real one).

    python3 -I deploy/test_adopt_realm.py <keycloak/adopt_realm.py>
"""
import copy
import http.server
import json
import os
import re
import subprocess
import sys
import threading
import urllib.parse

script = sys.argv[1]
OLD, NEW, OLD_SECRET, NEW_SECRET = "admin", "n" * 64, "matura-admin-development-secret-0001", "s" * 64
failed = []


def check(what, ok, said=""):
    print(("ok    " if ok else "FAIL  ") + what)
    if not ok:
        failed.append(what)
        print("        " + "\n        ".join(str(said).splitlines()[-15:]))


def user(i, name, *kinds, **more):
    return {"id": i, "username": name, "email": name, "credentials": [{"id": f"{i}-{n}", "type": k} for n, k in enumerate(kinds)], **more}


def development():
    local = "http://localhost:6001"
    return {
        "passwords": {"admin": OLD}, "stubborn": set(), "calls": [],
        "realms": {"master": {"realm": "master", "sslRequired": "external"}, "matura": {
            "realm": "matura", "sslRequired": "none", "smtpServer": {"host": "mailpit", "port": "1025", "from": "a@b.test"},
            "attributes": {"frontendUrl": "http://localhost:6002", "adminEventsExpiration": "7776000",
                           "client-policies.profiles": '["localhost"]'},
            "webAuthnPolicyRpEntityName": "Matura", "webAuthnPolicyRpId": "localhost",
            "webAuthnPolicyPasswordlessRpEntityName": "Matura", "webAuthnPolicyPasswordlessRpId": "",
            "webAuthnPolicyPasswordlessPasskeysEnabled": True}},
        "clients": [
            {"id": "c1", "clientId": "matura-admin", "secret": OLD_SECRET, "serviceAccountsEnabled": True},
            {"id": "c2", "clientId": "matura-console", "baseUrl": local + "/portal/account", "directAccessGrantsEnabled": True,
             "redirectUris": [local + "/invitations/accept", local + "/portal/*", "http://localhost:6005/*"], "webOrigins": ["+"],
             "attributes": {"post.logout.redirect.uris": local + "/portal/*##http://localhost:6005/*", "kept": "yes"}},
            {"id": "c3", "clientId": "matura-cli", "redirectUris": ["http://127.0.0.1/*"]},
            {"id": "c4", "clientId": "canvas", "redirectUris": ["http://localhost:7777/callback"]},
            {"id": "c5", "clientId": "far", "redirectUris": ["https://far.example.com/callback"]}],
        "idps": [{"alias": "google", "providerId": "google", "config": {}}],
        "users": {"master": [user("a", "admin", "password")], "matura": [
            user("u1", "ana@x.test", "password", "webauthn"), user("u2", "ben@x.test", "password", "otp"),
            user("u3", "cho@x.test", "webauthn-passwordless"),
            user("u4", "dee@x.test", "webauthn-passwordless", federated=[{"identityProvider": "google"}])]},
    }


state = {}


class Keycloak(http.server.BaseHTTPRequestHandler):
    def answer(self, code, body=None):
        raw = b"" if body is None else json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do(self):
        url = urllib.parse.urlsplit(self.path)
        query = dict(urllib.parse.parse_qsl(url.query))
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode()
        if url.path.endswith("/token"):
            form = dict(urllib.parse.parse_qsl(raw))
            if form["grant_type"] == "password":
                good = state["passwords"].get(form["username"]) == form["password"] or "password" in state["stubborn"] and form["password"] == OLD
                return self.answer(200, {"access_token": "t"}) if good else self.answer(401, {"error": "invalid_grant"})
            good = state["clients"][0]["secret"] == form["client_secret"] or "secret" in state["stubborn"] and form["client_secret"] == OLD_SECRET
            return self.answer(200, {"access_token": "t"}) if good else self.answer(401, {"error": "unauthorized_client"})
        state["calls"].append(f"{self.command} {url.path}")
        realm, path = re.fullmatch(r"/admin/realms/(\w+)(/.*)?", url.path).groups()
        path, body = path or "", json.loads(raw) if raw else None
        users = state["users"][realm]
        if path == "" and self.command == "GET":
            return self.answer(200, state["realms"][realm])
        if path == "" and self.command == "PUT":  # as Keycloak: attributes that are left out go, other fields stay
            state["realms"][realm].update(body)
            return self.answer(204)
        if path == "/clients" and self.command == "GET":
            return self.answer(200, [c for c in state["clients"] if query.get("clientId", c["clientId"]) == c["clientId"]])
        if m := re.fullmatch(r"/clients/(\w+)", path):
            c = next(c for c in state["clients"] if c["id"] == m[1])
            if "console" not in state["stubborn"] or c["clientId"] != "matura-console":
                c.update(body)
            return self.answer(204)
        if path == "/identity-provider/instances":
            return self.answer(200, state["idps"])
        if path == "/users":
            found = [u for u in users if query.get("username", u["username"]) == u["username"]]
            return self.answer(200, found[int(query.get("first", 0)):])
        u = next(u for u in users if u["id"] == path.split("/")[2])
        rest = path.split("/", 3)[3]
        if rest == "reset-password":
            state["passwords"][u["username"]] = body["value"]
            return self.answer(204)
        if rest == "federated-identity":
            return self.answer(200, u.get("federated", []))
        if self.command == "DELETE":
            u["credentials"] = [c for c in u["credentials"] if c["id"] != rest.split("/")[1]]
            return self.answer(204)
        return self.answer(200, u["credentials"])

    do_GET = do_PUT = do_POST = do_DELETE = do

    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Keycloak)
threading.Thread(target=server.serve_forever, daemon=True).start()


def run(**more):
    env = {"PATH": os.environ["PATH"], "KC_ADMIN_USER": "admin", "KC_ADMIN_PASSWORD": NEW, "OLD_ADMIN_USER": "admin",
           "OLD_ADMIN_PASSWORD": OLD, "MATURA_KEYCLOAK_CLIENT_SECRET": NEW_SECRET, "OLD_CLIENT_SECRET": OLD_SECRET,
           "MATURA_PUBLIC_URL": "https://id.example.com", **more}
    p = subprocess.run([sys.executable, "-I", "-B", script, "--url", f"http://127.0.0.1:{server.server_port}", "--issuer",
                        "https://login.example.com/realms/matura"], env=env, capture_output=True, text=True, timeout=60)
    out = p.stdout + p.stderr
    for secret in (NEW, NEW_SECRET, OLD_SECRET, "mail-secret"):
        check("  no secret is printed", secret not in out, "(a secret)")
    return p.returncode, out


def fresh(*stubborn):
    state.clear()
    state.update(copy.deepcopy(development()), stubborn=set(stubborn))


fresh()
code, said = run()
realm, console = state["realms"]["matura"], state["clients"][1]
check("a development realm becomes the installation's own", code == 0, said)
check("the administrator has the new password", state["passwords"]["admin"] == NEW)
check("maturad's client has the new secret", state["clients"][0]["secret"] == NEW_SECRET)
check("the portal's client has the new addresses only", console["redirectUris"] == [
    "https://id.example.com/invitations/accept", "https://id.example.com/agents/consent", "https://id.example.com/portal/*"]
    and console["baseUrl"] == "https://id.example.com/portal/account"
    and console["attributes"]["post.logout.redirect.uris"] == "https://id.example.com/portal/*", console)
check("and takes no passwords, and keeps what is not Matura's",
      console["directAccessGrantsEnabled"] is False and console["attributes"]["kept"] == "yes", console)
check("the test mail server is gone", realm["smtpServer"] == {}, realm)
check("TLS is asked for again, and no fixed address is left", realm["sslRequired"] == "external"
      and realm["attributes"] == {"adminEventsExpiration": "7776000", "client-policies.profiles": '["localhost"]'}
      and realm["webAuthnPolicyRpId"] == "" and realm["webAuthnPolicyRpEntityName"] == "Matura", realm)
check("the app's client is left alone, which is said", state["clients"][3]["redirectUris"] == ["http://localhost:7777/callback"]
      and "* The app's client canvas" in said and "client far" not in said and "client matura-cli" not in said, said)
check("passkeys of the old address are gone, other credentials stay", [[c["type"] for c in u["credentials"]] for u in state["users"]["matura"]]
      == [["password"], ["password", "otp"], [], []], state["users"]["matura"])
check("who cannot sign in without them is named", "cho@x.test HAS NO PASSWORD" in said and "dee@x.test HAS" not in said, said)
check("the new address for Google is said", "https://login.example.com/realms/matura/broker/google/endpoint" in said, said)
code, said = run()
check("a second run changes nothing for the worse", code == 0 and "* ana" not in said, said)

fresh()
code, said = run(MATURA_KEYCLOAK_SMTP_HOST="smtp.x.test", MATURA_KEYCLOAK_SMTP_AUTH="true", MATURA_KEYCLOAK_SMTP_USER="u",
                 MATURA_KEYCLOAK_SMTP_PASSWORD="mail-secret")
check("a mail server that was given is set", code == 0 and state["realms"]["matura"]["smtpServer"]["host"] == "smtp.x.test", said)
for stubborn, text in (("password", "NOT SO: the old administrator's password"), ("secret", "NOT SO: the old client secret"),
                       ("console", "LEFT: matura-console redirectUris: http://localhost:6005/*")):
    fresh(stubborn)
    code, said = run()
    check(f"it fails when the old {stubborn} stays", code != 0 and text in said, said)
fresh()
state["passwords"]["admin"] = "changed by hand"
code, said = run()
check("an administrator's password nobody gave stops it", code != 0 and "neither" in said, said)
check("  before anything is changed", not [c for c in state["calls"] if not c.startswith("GET")], state["calls"])
fresh()
code, said = run(KC_ADMIN_PASSWORD=OLD)
check("the published password is not taken for a new one", code != 0 and not state["calls"], said)
sys.exit(1 if failed else 0)
