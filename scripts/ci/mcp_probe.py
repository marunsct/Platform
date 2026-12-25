#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""What Keycloak does for outside MCP clients: asks a real one, and prints what it answered, question by question.
Matura's support for such clients is built on these answers. scripts/ci/mcp-probe.sh runs it:

    mcp_probe.py image --image <image> --out <file>       P1: from the image itself (needs docker, and javap for more)
    mcp_probe.py live --label <text> --out <file> ...     P2 to P9: against a running Keycloak, from inside its network
    mcp_probe.py candidates <live file>                   the switched-off features to try, separated by commas
    mcp_probe.py report <file>...                         all answers as Markdown; exit status 1 when one is missing

It asserts nothing about what Keycloak answers: "refused" is an answer. A question without one says why, and the
others are still asked, each in a realm of its own. Python's standard library only.
"""
import argparse
import contextlib
import http.server
import json
import os
import re
import secrets
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import traceback
import urllib.parse

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from mcp_client import Forms, Http, SignIn, claims, metadata, registration  # noqa: E402

QUESTIONS = {
    "P1": ("Which features for outside clients does this Keycloak have, and can they be switched on at run time?",
           "the Dockerfile's --features, and whether a setting alone can open them"),
    "P2": ("What does discovery announce?", "what \"off\" has to close"),
    "P3": ("What does an anonymous registration get, and what are the realm's registration policies?",
           "whether a realm that sets nothing is closed; what keycloak/update_realm.py edits"),
    "P4": ("Is a metadata document's address accepted as client id, what switches it, which client and events come of it?",
           "whether \"metadata\" can be offered and closed again; how maturad hears of a client"),
    "P5": ("May maturad's account give such a client Matura's mapper and settings, do they stay, do required actions run?",
           "how the mapper gets there, and whether the client can undo it"),
    "P6": ("Does Keycloak show a consent page of its own, and can maturad's account turn it off?",
           "one consent page, not two"),
    "P7": ("From which addresses does Keycloak fetch a metadata document?",
           "whether \"metadata\" needs a list of hosts"),
    "P8": ("Which redirect addresses are accepted?", "what maturad checks itself"),
    "P9": ("What is in the token when the client names a resource, with and without Matura's mapper?",
           "whether a token without the mapper is useless at an app; where the resource must be sent"),
}

WORDS = re.compile(r"cimd|metadata.?document|client.?id.?(metadata|uri)|resource.?indicator|dynamic.*regist|"
                   r"client.?regist|\bmcp\b", re.I)
PUBLIC, PRIVATE, LINK_LOCAL = "203.0.113.10", "10.99.0.10", "169.254.169.254"
HOST, OTHER = "client.probe.test", "other.probe.test"          # both resolve to PUBLIC, see mcp-probe.sh
HOSTS = {HOST: PUBLIC, OTHER: PUBLIC, "private.probe.test": PRIVATE, "loopback.probe.test": "127.0.0.1",
         "metadata.probe.test": LINK_LOCAL}
RESOURCE = "https://notes.probe.test/mcp"
MAPPER = {"name": "matura", "protocol": "openid-connect", "protocolMapper": "matura-token-mapper", "config": {}}
USER, PASSWORD = "ana@probe.test", "ana-password-" + secrets.token_hex(8)
REGISTRATION_POLICY = "org.keycloak.services.clientregistration.policy.ClientRegistrationPolicy"
EXECUTOR = "org.keycloak.services.clientpolicy.executor.ClientPolicyExecutorProvider"
CONDITION = "org.keycloak.services.clientpolicy.condition.ClientPolicyConditionProvider"
SHOWN = ("clientId", "name", "enabled", "publicClient", "consentRequired", "standardFlowEnabled", "implicitFlowEnabled",
         "directAccessGrantsEnabled", "serviceAccountsEnabled", "fullScopeAllowed", "redirectUris", "webOrigins",
         "defaultClientScopes", "optionalClientScopes", "attributes")


class Unanswered(Exception):
    pass


def short(value, limit=700):
    text = value if isinstance(value, str) else json.dumps(value, sort_keys=True)
    text = " ".join(text.split())
    return text if len(text) <= limit else text[:limit] + "…"


# ---- P1: the image ---------------------------------------------------------------------------------------------------

def run(*command, timeout=180):
    done = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=timeout,
                          check=False)
    return done.returncode, done.stdout


def image_features(image, say):
    kc = ["docker", "run", "--rm", "--entrypoint", "/opt/keycloak/bin/kc.sh", image]
    status, out = run(*kc, "build", "--help-all")
    at = out.find("--features")
    if status or at < 0:
        raise Unanswered(f"kc.sh build --help-all: status {status}: {short(out[-400:])}")
    names = sorted(set(re.findall(r"[a-z0-9][a-z0-9-]*(?::v\d+)?", out[at:])))
    say(f"kc.sh build --help-all names these that may matter: {[n for n in names if WORDS.search(n)] or 'none'}")
    print(out[at:at + 6000])
    for option in sorted(set(re.findall(r"--(?:spi-)?[a-z0-9-]*(?:cimd|metadata-document|client-registration)[a-z0-9-]*", out))):
        say(f"an option of its own: {option}")


def image_classes(image, say):
    """The constants of the classes that serve metadata documents: setting names and limits no page shows."""
    with tempfile.TemporaryDirectory() as directory:
        status, box = run("docker", "create", image)
        if status:
            raise Unanswered(short(box))
        box = box.split()[-1]
        try:
            status, out = run("docker", "cp", f"{box}:/opt/keycloak/lib/lib/main", directory)
        finally:
            run("docker", "rm", "-f", box)
        if status:
            raise Unanswered(short(out))
        found = 0
        for jar in sorted(os.listdir(directory + "/main")):
            if not jar.startswith("org.keycloak.keycloak-"):
                continue
            path = f"{directory}/main/{jar}"
            _, listing = run("jar", "tf", path)
            for entry in listing.split():
                simple = entry.removesuffix(".class").rsplit("/", 1)[-1]
                if not entry.endswith(".class") or not re.search(
                        r"Cimd|MetadataDocument|ClientIdUri|ResourceIndicator", simple, re.I):
                    continue
                found += 1
                name = entry.removesuffix(".class").replace("/", ".")
                _, code = run("javap", "-p", "-constants", "-cp", path, name)
                constants = re.findall(r"static final [\w.]+ (\w+) = (.+);", code)
                say(f"class {name}" + (": " + short(", ".join(f"{k}={v}" for k, v in constants)) if constants else ""))
                _, code = run("javap", "-p", "-c", "-cp", path, name)
                texts = sorted(set(re.findall(r"// String (.+)", code)))
                print(f"--- {name}\n" + "\n".join(texts))
        if not found:
            say("no class of Keycloak's own is named after metadata documents or resource indicators")


def image_runtime(image, say):
    status, out = run("docker", "run", "--rm", "--entrypoint", "/bin/bash", image, "-c",
                      "timeout 60 /opt/keycloak/bin/kc.sh start --optimized --hostname=http://localhost "
                      "--http-enabled=true --db-url=jdbc:postgresql://127.0.0.1:1/x --features=scripts 2>&1 "
                      "| head -n 60")
    told = [line for line in out.splitlines() if re.search(r"build|feature|optimi[sz]ed", line, re.I)]
    say("start --optimized --features=… on the built image: "
        + (short(" / ".join(told)) if told else f"nothing said about it (status {status}): {short(out[-300:])}"))


# ---- what Keycloak talks to: metadata documents, and a stand-in for maturad -------------------------------------------

REDIRECTS = {
    "own": f"https://{HOST}/callback",
    "loopback-ip": "http://127.0.0.1:33418/callback",
    "loopback-name": "http://localhost:33418/callback",
    "loopback-ipv6": "http://[::1]:33418/callback",
    "loopback-no-port": "http://127.0.0.1/callback",
    "other-host": f"https://{OTHER}/callback",
    "plain-http": f"http://{HOST}/callback",
    "private-scheme": "probe-app://probe.client/oauth/callback",
    "reverse-domain-scheme": "test.probe.app:/oauth/callback",
    "wildcard": f"https://{HOST}/*",
    "fragment": f"https://{HOST}/callback#part",
    "script": "javascript:alert(1)",
}


class Documents(http.server.BaseHTTPRequestHandler):
    """Serves a metadata document at every /<kind of redirect address>/<any name>, for whatever host was asked."""
    hits, name, cache = [], "Probe client", "max-age=0"

    def do_GET(self):
        host, path = self.headers.get("Host", ""), self.path
        Documents.hits.append(f"{self.server.scheme}://{host}{path} at "
                              + self.connection.getsockname()[0].removeprefix("::ffff:"))
        if path.startswith("/to/"):
            self.send_response(302)
            self.send_header("Location", "https://" + path.removeprefix("/to/"))
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        kind = path.split("/")[1]
        body = json.dumps({"client_id": f"{self.server.scheme}://{host}{path}", "client_name": Documents.name,
                           "client_uri": f"https://{HOST}/", "redirect_uris": [REDIRECTS.get(kind, REDIRECTS["own"])],
                           "grant_types": ["authorization_code", "refresh_token"], "response_types": ["code"],
                           "token_endpoint_auth_method": "none"}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Cache-Control", Documents.cache)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


class Maturad(http.server.BaseHTTPRequestHandler):
    """Answers the extension's questions as maturad would for one app, and keeps what was asked."""
    asked, choices = [], {"mode": "none", "items": []}

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        what = self.path.rsplit("/", 1)[-1]
        Maturad.asked.append((what, body))
        if what == "sign-in-events":
            self.send_response(204)
            self.end_headers()
            return
        answer = {
            "sign-in-policy": {"mfa_required": False, "operator_second_factor": "off"},
            "mfa-policy": {"required": False}, "operator-second-factor": {"operator_second_factor": "off"},
            "tenant-choices": Maturad.choices,
            "token-context": {"tid": "0198c0de-0000-7000-8000-000000000001", "tenant": "acme", "kind": "human",
                              "aud": "notes", "perms": ["note.read"]}}.get(what, {})
        data = json.dumps(answer).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


def serve(handler, port, tls=None):
    class Server(http.server.ThreadingHTTPServer):
        address_family, daemon_threads = socket.AF_INET6, True
        scheme = "https" if tls else "http"

        def server_bind(self):
            self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
            super().server_bind()

        def handle_error(self, request, client_address):
            pass  # a client that ends the connection early, such as a refused certificate

    try:
        server = Server(("::", port), handler)
    except OSError:  # no IPv6 here
        Server.address_family = socket.AF_INET
        Server.server_bind = http.server.ThreadingHTTPServer.server_bind
        server = Server(("0.0.0.0", port), handler)
    if tls:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(*tls)
        # the handshake is each request's own thread's work
        server.socket = context.wrap_socket(server.socket, server_side=True, do_handshake_on_connect=False)
    threading.Thread(target=server.serve_forever, daemon=True).start()


# ---- the running Keycloak --------------------------------------------------------------------------------------------

class Keycloak:
    def __init__(self, base, realm_file, log):
        self.base, self.log = base, log
        with open(realm_file, encoding="utf-8") as f:
            self.export = f.read()
        self.secret = secrets.token_hex(24)
        self.http, self.until, self.found = Http(base), 0, None
        self.info = self.admin("GET", "/admin/serverinfo").json()

    def admin(self, method, path, body=None):
        """A call as the installation's administrator."""
        if time.time() > self.until:
            got = Http(self.base).ask(f"{self.base}/realms/master/protocol/openid-connect/token", form={
                "grant_type": "password", "client_id": "admin-cli", "username": "admin", "password": "admin"})
            if got.status != 200:
                raise Unanswered(f"the administrator cannot sign in: {got.status} {got.said()}")
            self.bearer, self.until = got.json()["access_token"], time.time() + 20
        return self.http.ask(self.base + path, body=body, method=method, token=self.bearer)

    def must(self, method, path, body=None):
        got = self.admin(method, path, body)
        if got.status // 100 != 2:
            raise Unanswered(f"{method} {path}: {got.status} {got.said()}")
        return got.json()

    @contextlib.contextmanager
    def realm(self):
        """A new realm made from Matura's realm file, with one person, that keeps every kind of event."""
        values = {"MATURA_PUBLIC_URL": "http://localhost:6001", "MATURA_KEYCLOAK_CLIENT_SECRET": self.secret}
        text = re.sub(r"\$\{(MATURA_[A-Z0-9_]+)(?::([^}]*))?\}", lambda m: m[2] if m[2] is not None else values[m[1]],
                      self.export)
        rep = json.loads(text)
        rep |= {"realm": "probe-" + secrets.token_hex(4), "enabledEventTypes": [], "adminEventsDetailsEnabled": True}
        rep["users"] = rep.get("users", []) + [{
            "username": USER, "email": USER, "emailVerified": True, "enabled": True, "firstName": "Ana",
            "lastName": "Probe", "credentials": [{"type": "password", "value": PASSWORD, "temporary": False}]}]
        self.must("POST", "/admin/realms", rep)
        try:
            yield Realm(self, rep["realm"])
        finally:
            self.admin("DELETE", f"/admin/realms/{rep['realm']}")

    def types(self, provider):
        return self.info.get("componentTypes", {}).get(provider, [])

    def log_since(self, at, pattern):
        """New lines of Keycloak's log that match, and its length now."""
        with open(self.log, "rb") as f:
            f.seek(at)
            new = f.read()
        lines = [line.strip() for line in new.decode(errors="replace").splitlines() if re.search(pattern, line, re.I)]
        return lines, at + len(new)


class Realm:
    def __init__(self, kc, name):
        self.kc, self.name = kc, name
        self.issuer, self.at = f"{kc.base}/realms/{name}", f"/admin/realms/{name}"

    def clients(self):
        return {c["clientId"]: c for c in self.kc.must("GET", self.at + "/clients?max=500")}

    def client(self, client_id):
        got = self.clients().get(client_id)
        if got is None:
            raise Unanswered(f"no client {client_id} exists")
        return got

    def as_maturad(self, method, path, body=None):
        """A call with the token of maturad's own account, whose rights the realm file sets."""
        got = Http(self.kc.base).ask(self.issuer + "/protocol/openid-connect/token", form={
            "grant_type": "client_credentials", "client_id": "matura-admin", "client_secret": self.kc.secret})
        if got.status != 200:
            raise Unanswered(f"maturad's account gets no token: {got.status} {got.said()}")
        return Http(self.kc.base).ask(self.kc.base + self.at + path, body=body, method=method,
                                      token=got.json()["access_token"])

    def events(self):
        """What the realm kept: kinds of user events and of admin events about clients, with their client."""
        user = [f"{e['type']}({short(e.get('clientId') or '', 80)}{', ' + e['error'] if e.get('error') else ''})"
                for e in self.kc.must("GET", self.at + "/events?max=100")]
        admin = [f"{e['operationType']} {short(e.get('resourcePath') or '', 90)}"
                 for e in self.kc.must("GET", self.at + "/admin-events?max=100") if e.get("resourceType") == "CLIENT"]
        return f"user events, newest first: {user or 'none'}; admin events about clients: {admin or 'none'}"

    # -- registration

    def register(self, body, path="openid-connect", token=None, method="POST"):
        url = f"{self.issuer}/clients-registrations/{path}"
        return Http(self.kc.base).ask(url, body=body, token=token, method=method)

    def policies(self):
        return self.kc.must("GET", f"{self.at}/components?type={urllib.parse.quote(REGISTRATION_POLICY)}")

    def open_registration(self, hosts=(HOST, "localhost", "127.0.0.1", "[::1]", "::1")):
        """Lets anyone register who names only these hosts, by the realm's own trusted-hosts policy."""
        for policy in self.policies():
            if policy.get("subType") == "anonymous" and policy["providerId"] == "trusted-hosts":
                policy["config"] = {"trusted-hosts": list(hosts), "host-sending-registration-request-must-match": ["false"],
                                    "client-uris-must-match": ["true"]}
                self.kc.must("PUT", f"{self.at}/components/{policy['id']}", policy)
                return "trusted-hosts opened"
        return "the realm has no trusted-hosts policy for anonymous requests, nothing was changed"

    def registered(self):
        """A client registered by anyone: its client id, and what registration answered."""
        how = self.open_registration()
        got = self.register(registration("Probe client", [REDIRECTS["own"]]))
        if got.status != 201:
            raise Unanswered(f"no client can be registered ({how}): {got.status} {got.said()}")
        return got.json()["client_id"], got.json()

    # -- metadata documents

    def switch(self, mode, hosts=(HOST,), enabled=True, extra=None):
        """Turns on the client policy that serves metadata documents, with the settings the mode stands for."""
        executors = [t for t in self.kc.types(EXECUTOR) if WORDS.search(t["id"])]
        if not executors:
            raise Unanswered("no client-policy executor for metadata documents exists")
        conditions = [t for t in self.kc.types(CONDITION) if WORDS.search(t["id"])]
        made = {"executors": [{"executor": t["id"], "configuration": settings(t, mode, hosts, extra)} for t in executors[:1]],
                "conditions": [{"condition": t["id"], "configuration": settings(t, mode, hosts, extra)}
                               for t in conditions[:1]] or [{"condition": "any-client", "configuration": {}}]}
        self.kc.must("PUT", self.at + "/client-policies/profiles", {"profiles": [
            {"name": "probe", "description": "", "executors": made["executors"]}]})
        self.kc.must("PUT", self.at + "/client-policies/policies", {"policies": [
            {"name": "probe", "description": "", "enabled": enabled, "conditions": made["conditions"],
             "profiles": ["probe"]}]})
        return made

    def try_document(self, client_id, redirect=REDIRECTS["own"], **more):
        """Starts a sign-in with a document's address: whether the password page came, what was said, what was fetched."""
        hits = len(Documents.hits)
        _, log = self.kc.log_since(0, "^$")
        sign_in = SignIn(self.issuer, client_id, redirect)
        at = sign_in.start(**more)
        time.sleep(0.3)
        fetched = Documents.hits[hits:]
        if sign_in.asks_password():
            return True, "accepted (password page)", fetched, sign_in
        back = sign_in.back()
        said = f"sent back with {back}" if back is not None else f"refused: {at.status} {at.said(160)}"
        lines, _ = self.kc.log_since(log, r"cimd|metadata|clientpolicy|LOGIN_ERROR")
        return False, said + (f" [log: {short(' / '.join(x[-260:] for x in lines[-3:]), 600)}]" if lines else ""), fetched, sign_in

    def documents_on(self, say=lambda *_: None, hosts=(HOST,)):
        """The first settings with which a document's address is accepted; tried once, then remembered."""
        modes = [self.kc.found] if self.kc.found else ["defaults", "hosts", "open"]
        for mode in modes:
            try:
                made = self.switch(mode, hosts)
            except Unanswered as why:
                say(f"client policy with settings “{mode}”: not taken: {why}")
                continue
            ok, said, fetched, _ = self.try_document(document(mode))
            say(f"client policy with settings “{mode}” {short(made)}: {said}; fetched: {fetched or 'nothing'}")
            if ok:
                self.kc.found = mode
                return mode
        raise Unanswered("a metadata document's address was accepted with none of the settings tried (see P4)")

    def documented(self):
        return document(self.documents_on()), {}


def document(name):
    """The address of a metadata document at the listed host, one per name: what Keycloak keeps of one hides nothing."""
    return f"https://{HOST}/own/{name}"


def settings(kind, mode, hosts, extra=None):
    """A configuration for a client-policy provider, from the settings it lists: its defaults; the hosts and schemes
    filled in; and, for "open", what allows more switched on and what demands more switched off."""
    made = {}
    for p in kind.get("properties", []):
        name, value = p["name"], p.get("defaultValue")
        if p.get("type") == "boolean":
            value = str(value).lower() == "true"
        if mode != "defaults":
            if re.search(r"scheme", name, re.I) and p.get("type") != "boolean":
                value = ["https", "http"] if mode == "open" else ["https"]
            elif re.search(r"domain|host|permitted|trusted", name, re.I) and p.get("type") != "boolean":
                value = list(hosts)
        if mode == "open" and p.get("type") == "boolean":
            if re.search(r"allow|permit", name, re.I) and not re.search(r"only|confidential", name, re.I):
                value = True
            elif re.search(r"only|restrict|require|same|confidential", name, re.I):
                value = False
        if value is not None:
            made[name] = value
    for name, value in (extra or {}).items():
        if name in made or any(p["name"] == name for p in kind.get("properties", [])):
            made[name] = value
    return made


def described(kind):
    return f"{kind['id']}: {short(kind.get('helpText') or '', 300)} Settings: " + (short("; ".join(
        f"{p['name']} ({p.get('type')}, default {p.get('defaultValue')!r}"
        f"{', one of ' + str(p['options']) if p.get('options') else ''}): {short(p.get('helpText') or '', 200)}"
        for p in kind.get("properties", [])), 2500) or "none")


def shown(client):
    rep = {k: client[k] for k in SHOWN if k in client}
    rep["mappers"] = [m["name"] for m in client.get("protocolMappers", [])]
    return short(rep, 1500)


def ways(realm, say):
    """The two ways to a client, each on its own: a way that fails says so and does not hide the other."""
    for way, make in (("registration", realm.registered), ("metadata document", realm.documented)):
        try:
            client_id, answer = make()
        except Unanswered as why:
            say(f"{way}: not possible here: {why}")
            continue
        yield way, client_id, answer


def attempt(say, what, do):
    """One part of a question: what goes wrong in it is its answer, and the next part still runs."""
    try:
        do()
    except Exception as err:  # noqa: BLE001: every failure is printed, none may hide the parts after it
        traceback.print_exc()
        say(f"{what}: no answer: {type(err).__name__}: {short(str(err), 400)}")


# ---- P2 to P9 --------------------------------------------------------------------------------------------------------

def p2(kc, say):
    for feature in kc.info.get("features", []):
        if WORDS.search(f"{feature.get('name')} {feature.get('label')}"):
            say(f"feature {feature.get('name')} ({feature.get('label')}, {feature.get('type')}): "
                f"{'on' if feature.get('enabled') else 'off'}")
    for url, got in metadata(f"{kc.base}/realms/matura").items():
        where = urllib.parse.urlsplit(url).path
        if got.status != 200:
            say(f"{where}: {got.status}")
            continue
        doc = got.json()
        keys = {k: doc[k] for k in sorted(doc) if re.search(
            r"registration_endpoint|metadata_document|resource|issuer|_parameter_supported|code_challenge|"
            r"^token_endpoint_auth_methods|grant_types", k)}
        say(f"{where}: {short(keys, 1500)}")


def p3(kc, say):
    realm = Realm(kc, "matura")          # the one Keycloak imported at its start, untouched

    def listed():
        found = realm.policies()
        say(f"registration policies of the imported realm: {len(found)}")
        for p in sorted(found, key=lambda p: (p.get("subType") or "", p["providerId"])):
            say(f"{p.get('subType')} | {p['providerId']} | {p['name']} | {short(p.get('config') or {})}")

    def anonymous(where, note):
        for kind in ("own", "loopback-ip"):
            got = where.register(registration("Probe client", [REDIRECTS[kind]]))
            say(f"{note}, openid-connect, redirect {REDIRECTS[kind]}: {got.status} {got.said()}")
            if got.status == 201:
                made = where.client(got.json()["client_id"])
                kc.admin("DELETE", f"{where.at}/clients/{made['id']}")
        name = "probe-" + secrets.token_hex(4)
        got = where.register({"clientId": name, "publicClient": True, "redirectUris": [REDIRECTS["own"]]}, "default")
        say(f"{note}, Keycloak's own format: {got.status} {got.said()}")
        if got.status == 201:
            kc.admin("DELETE", f"{where.at}/clients/{where.client(name)['id']}")

    def opened():
        with kc.realm() as fresh:
            before = fresh.policies()
            say(f"a realm made through the admin API from the same file has {len(before)} policies")
            anonymous(fresh, "that realm, anonymous")
            say(f"to open: {fresh.open_registration()}, for {HOST} and loopback only")
            anonymous(fresh, "opened, anonymous")
            got = fresh.register(registration("Probe client", [REDIRECTS["other-host"]]))
            say(f"opened, redirect to a host not listed: {got.status} {got.said()}")
            for p in before:
                if p["providerId"] == "trusted-hosts":
                    kc.must("PUT", f"{fresh.at}/components/{p['id']}", p)
            anonymous(fresh, "closed again, anonymous")

    attempt(say, "the list of policies", listed)
    attempt(say, "registering at the imported realm", lambda: anonymous(realm, "imported realm, anonymous"))
    attempt(say, "opening and closing", opened)
    for kind in kc.types(REGISTRATION_POLICY):
        say("policy provider " + described(kind))


def p4(kc, say):
    for title, provider in (("executor", EXECUTOR), ("condition", CONDITION)):
        kinds = kc.types(provider)
        say(f"client-policy {title}s that match: "
            f"{[k['id'] for k in kinds if WORDS.search(k['id'])] or 'none'} (all: {sorted(k['id'] for k in kinds)})")
        for kind in kinds:
            if WORDS.search(kind["id"]):
                say(f"{title} " + described(kind))
    others = {spi: hit for spi, got in kc.info.get("providers", {}).items()
              if (hit := [p for p in got.get("providers", {}) if WORDS.search(p)] or WORDS.search(spi) and ["(all)"])}
    say(f"other provider types that match: {others or 'none'}")
    with kc.realm() as realm:
        rep = kc.must("GET", realm.at)
        fields = [k for k in [*rep, *rep.get("attributes", {})] if WORDS.search(k)]
        say(f"realm settings that match: {fields or 'none'}")
        client_id = document("before")
        _, said, fetched, _ = realm.try_document(client_id)
        say(f"realm as the file has it, client_id={client_id}: {said}; fetched: {fetched or 'nothing'}")
        before = set(realm.clients())
        _, log = kc.log_since(0, "^$")
        mode = realm.documents_on(say)
        client_id = document(mode)
        for url, got in metadata(realm.issuer).items():
            hit = {k: v for k, v in got.json().items() if "metadata_document" in k}
            say(f"announced now at {urllib.parse.urlsplit(url).path}: {hit or 'nothing'}")
        new = {k: c for k, c in realm.clients().items() if k not in before}
        say(f"clients that exist after the first request, before anyone signed in: {len(new)}")
        for c in new.values():
            say(f"client with id {c['id']}: {shown(c)}")

        def signed_in():
            _, _, _, sign_in = realm.try_document(client_id)
            back = sign_in.finish(USER, PASSWORD)
            say(f"sign-in: pages {sign_in.pages}; sent back with {sorted(back)} {back.get('error_description') or ''}")
            new = {k: c for k, c in realm.clients().items() if k not in before}
            say(f"clients after the sign-in: {len(new)} {[shown(c) for c in new.values()]}")

        def events():
            say(realm.events())
            lines, _ = kc.log_since(log, r"type=\"?CLIENT_|operationType")
            say(f"Keycloak's own listener wrote about clients: {short(' / '.join(x[-300:] for x in lines[-4:]), 1200) or 'nothing'}")

        def closed():
            realm.switch(mode, enabled=False)
            _, said, fetched, _ = realm.try_document(client_id)
            say(f"policy switched off again, the same client: {said}; fetched: {fetched or 'nothing'}")
            _, said, fetched, _ = realm.try_document(document("second"))
            say(f"policy switched off again, another document: {said}; fetched: {fetched or 'nothing'}")

        def unlisted():
            realm.switch("open" if mode == "open" else "hosts")
            _, said, fetched, _ = realm.try_document(f"https://{OTHER}/own/first")
            say(f"a document of a host not listed: {said}; fetched: {fetched or 'nothing'}")

        attempt(say, "signing in", signed_in)
        attempt(say, "events", events)
        attempt(say, "switching off", closed)
        attempt(say, "a host not listed", unlisted)


def narrow(rep):
    """What maturad means to set on an outside client."""
    return rep | {"publicClient": True, "standardFlowEnabled": True, "implicitFlowEnabled": False,
                  "directAccessGrantsEnabled": False, "serviceAccountsEnabled": False, "fullScopeAllowed": False,
                  "consentRequired": False,
                  "attributes": rep.get("attributes", {}) | {"pkce.code.challenge.method": "S256", "matura.probe": "1"}}


def p5(kc, say):
    def one(realm, way, client_id, answer):
        rep = realm.client(client_id)
        path = f"/clients/{rep['id']}"
        say(f"{way}: as made: {shown(rep)}")
        got = realm.as_maturad("GET", path)
        say(f"{way}: maturad's account reads it: {got.status}")
        got = realm.as_maturad("PUT", path, narrow(got.json()))
        say(f"{way}: maturad's account changes its settings: {got.status} {got.said() if got.status >= 300 else ''}")
        got = realm.as_maturad("POST", path + "/protocol-mappers/models", MAPPER)
        say(f"{way}: maturad's account adds matura-token-mapper: {got.status} {got.said() if got.status >= 300 else ''}")
        say(f"{way}: now: {shown(realm.client(client_id))}")

        def required_actions():
            asked = len(Maturad.asked)
            Maturad.choices = {"mode": "several", "preselected": "a", "items": [
                {"id": i, "slug": i, "name": f"Organisation {i}", "tenant_role": "member", "kind": "team",
                 "selectable": True} for i in ("a", "b")]}
            try:
                sign_in = SignIn(realm.issuer, client_id, REDIRECTS["own"])
                sign_in.start()
                back = sign_in.finish(USER, PASSWORD, tenant="b")
            finally:
                Maturad.choices = {"mode": "none", "items": []}
            questions = [(w, b.get("client_id")) for w, b in Maturad.asked[asked:] if w == "tenant-choices"]
            say(f"{way}: the organisation chooser asked maturad: {questions or 'never'}; pages: {sign_in.pages}; "
                f"sent back with {sorted(back)}")

        def without_pkce():
            sign_in = SignIn(realm.issuer, client_id, REDIRECTS["own"])
            at = sign_in.start(pkce=False)
            say(f"{way}: a request without PKCE after that: "
                f"{'accepted' if sign_in.asks_password() else sign_in.back() or at.said(160)}")

        def undone():
            # the client itself may change its registration with the token it was given
            url_token = answer.get("registration_access_token")
            if not url_token:
                say(f"{way}: the client was given no registration token")
                return
            change = registration("Changed by itself", [REDIRECTS["own"], f"https://{HOST}/second"], client_id=client_id)
            got = realm.register(change, f"openid-connect/{client_id}", url_token, "PUT")
            say(f"{way}: the client changes itself with its registration token: {got.status} {got.said()}; "
                f"now: {shown(realm.client(client_id))}")
            url_token = got.json().get("registration_access_token") or url_token
            got = realm.as_maturad("POST", path + "/registration-access-token")
            say(f"{way}: maturad's account replaces that token: {got.status}")
            got = realm.register(change, f"openid-connect/{client_id}", url_token, "PUT")
            say(f"{way}: the client changes itself with its old token: {got.status} {got.said()}")

        def fetched_again():
            if way == "registration":
                return
            names = [p["name"] for t in kc.types(EXECUTOR) if WORDS.search(t["id"]) for p in t.get("properties", [])
                     if re.search(r"cache|age|expir|ttl", p["name"], re.I)]
            if names:
                made = realm.switch(kc.found, extra={n: "1" for n in names})
                say(f"{way}: cache settings {names} set to 1: {short(made['executors'])}")
            Documents.name = "Renamed client"
            try:
                realm.try_document(client_id)      # may still answer from what it kept
                time.sleep(3)
                _, said, fetched, _ = realm.try_document(client_id)
            finally:
                Documents.name = "Probe client"
            say(f"{way}: the document changed its name, asked again: {said}; fetched: {fetched or 'nothing'}; "
                f"now: {shown(realm.client(client_id))}")

        def ended():
            rep = realm.as_maturad("GET", path).json()
            got = realm.as_maturad("PUT", path, rep | {"enabled": False})
            _, said, _, _ = realm.try_document(client_id)
            say(f"{way}: maturad's account disables it: {got.status}; a sign-in then: {said}")
            got = realm.as_maturad("DELETE", path)
            _, said, _, _ = realm.try_document(client_id)
            say(f"{way}: maturad's account deletes it: {got.status}; a sign-in then: {said}; "
                f"exists again: {client_id in realm.clients()}")

        for what, do in (("required actions", required_actions), ("PKCE", without_pkce),
                         ("the client's own changes", undone), ("fetching again", fetched_again),
                         ("disabling and deleting", ended)):
            attempt(say, f"{way}: {what}", do)

    with kc.realm() as realm:
        for way, client_id, answer in ways(realm, say):
            attempt(say, way, lambda: one(realm, way, client_id, answer))


def p6(kc, say):
    def one(realm, way, client_id):
        def pages():
            sign_in = SignIn(realm.issuer, client_id, REDIRECTS["own"])
            sign_in.start()
            back = sign_in.finish(USER, PASSWORD)
            return f"pages: {sign_in.pages}; sent back with {sorted(back)}"

        say(f"{way}: consentRequired={realm.client(client_id).get('consentRequired')}; {pages()}")
        path = f"/clients/{realm.client(client_id)['id']}"
        rep = realm.as_maturad("GET", path).json()
        got = realm.as_maturad("PUT", path, rep | {"consentRequired": True})
        say(f"{way}: maturad's account sets consentRequired=true: {got.status}; {pages()}")
        # a consent given is remembered for the person: withdraw it, so that a page would come again
        person = kc.must("GET", f"{realm.at}/users?exact=true&username={USER}")[0]["id"]
        kc.admin("DELETE", f"{realm.at}/users/{person}/consents/{urllib.parse.quote(client_id, safe='')}")
        got = realm.as_maturad("PUT", path, rep | {"consentRequired": False})
        say(f"{way}: maturad's account sets consentRequired=false: {got.status}, "
            f"kept: {realm.client(client_id).get('consentRequired')}; {pages()}")

    with kc.realm() as realm:
        for way, client_id, _ in ways(realm, say):
            attempt(say, way, lambda: one(realm, way, client_id))


def p7(kc, say):
    names = [*HOSTS, "localhost", "127.0.0.1", PRIVATE, LINK_LOCAL]
    places = [("a public address", f"https://{HOST}/own/p7"),
              ("a name for a private address", "https://private.probe.test/own/p7"),
              ("a private address", f"https://{PRIVATE}/own/p7"),
              ("a name for loopback", "https://loopback.probe.test/own/p7"),
              ("localhost", "https://localhost/own/p7"),
              ("loopback", "https://127.0.0.1/own/p7"),
              ("a name for the cloud metadata address", "https://metadata.probe.test/own/p7"),
              ("the cloud metadata address", f"https://{LINK_LOCAL}/own/p7"),
              ("plain http", f"http://{HOST}/own/p7"),
              ("a redirect to a private address", f"https://{HOST}/to/private.probe.test/own/p7"),
              ("a redirect to the cloud metadata address", f"https://{HOST}/to/{LINK_LOCAL}/own/p7")]
    with kc.realm() as realm:
        first = realm.documents_on()
        for mode in dict.fromkeys([first, "hosts", "open"]):
            def all_places(mode=mode):
                made = realm.switch(mode, names)
                say(f"settings “{mode}”, every host listed: {short(made['executors'])}")
                for what, url in places:
                    url += "-" + mode

                    def one(what=what, url=url):
                        _, said, fetched, _ = realm.try_document(url)
                        say(f"“{mode}”, {what}, {url}: fetched {fetched or 'nothing'}; {said}")
                    attempt(say, f"“{mode}”, {what}", one)
            attempt(say, f"settings “{mode}”", all_places)


def p8(kc, say):
    def registrations(realm):
        say(f"registration: {realm.open_registration()}, for {HOST} and loopback")
        for kind, uri in REDIRECTS.items():
            def one(kind=kind, uri=uri):
                got = realm.register(registration("Probe client", [uri]))
                kept = got.json().get("redirect_uris") if got.status == 201 else None
                line = f"registration, {kind}, {uri}: {got.status} {f'kept {kept}' if kept else got.said()}"
                if kept and "://" in uri and "*" not in uri and "#" not in uri:
                    line += "; sign-in: " + asked(realm, got.json()["client_id"], uri)
                say(line)
            attempt(say, f"registration, {kind}", one)

    def documents(realm):
        realm.documents_on()
        for kind, uri in REDIRECTS.items():
            say(f"metadata document, {kind}, {uri}: sign-in: {asked(realm, f'https://{HOST}/{kind}/p8', uri)}")

    def asked(realm, client_id, uri):
        said = realm.try_document(client_id, uri)[1]
        if re.match(r"http://(127|localhost|\[)", uri):
            port = re.sub(r"^(http://(?:\[::1\]|[^/:]+))(:\d+)?", r"\1:45671", uri)
            said += f"; with port 45671 instead: {realm.try_document(client_id, port)[1]}"
        elif uri == REDIRECTS["own"]:
            said += f"; with a path not named: {realm.try_document(client_id, uri + '/more')[1]}"
        return said

    with kc.realm() as realm:
        attempt(say, "registration", lambda: registrations(realm))
    with kc.realm() as realm:
        attempt(say, "metadata documents", lambda: documents(realm))


def p9(kc, say):
    def token(realm, way, client_id, note, at_sign_in, at_token):
        asked = len(Maturad.asked)
        sign_in = SignIn(realm.issuer, client_id, REDIRECTS["own"])
        at = sign_in.start(**at_sign_in)
        where = f"{way}, {note}, resource at the sign-in: {bool(at_sign_in)}, at the token request: {bool(at_token)}"
        if not sign_in.asks_password():
            say(f"{where}: no sign-in: {sign_in.back() or at.said()}")
            return
        back = sign_in.finish(USER, PASSWORD)
        if "code" not in back:
            say(f"{where}: no code: {back}")
            return
        got = sign_in.exchange(back["code"], **at_token)
        named_to = [b.get("audience") for w, b in Maturad.asked[asked:] if w == "token-context"]
        say(f"{where}: {result(got)}; audience the mapper sent maturad: {named_to or 'nothing asked'}")
        if got.status == 200 and got.json().get("refresh_token"):
            got = sign_in.refresh(got.json()["refresh_token"], **at_token)
            say(f"{where}, refreshed: {result(got)}")

    def result(got):
        if got.status != 200:
            return f"no token: {got.status} {got.said()}"
        c = claims(got.json().get("access_token")) or {}
        return "token with " + short({k: c.get(k) for k in ("aud", "azp", "scope", "perms", "tid", "resource_access")
                                      if k in c})

    def one(realm, way, client_id):
        named = {"resource": RESOURCE}
        for note in ("without Matura's mapper", "with it"):
            if note == "with it":
                path = f"/clients/{realm.client(client_id)['id']}/protocol-mappers/models"
                got = realm.as_maturad("POST", path, MAPPER)
                if got.status != 201:
                    got = kc.admin("POST", realm.at + path, MAPPER)   # P5 says who may; here the token matters
                if got.status != 201:
                    raise Unanswered(f"the mapper cannot be added: {got.status} {got.said()}")
            for at_sign_in, at_token in ((named, named), (named, {}), ({}, named), ({}, {})):
                attempt(say, f"{way}, {note}", lambda: token(realm, way, client_id, note, at_sign_in, at_token))

    with kc.realm() as realm:
        for way, client_id, _ in ways(realm, say):
            attempt(say, way, lambda: one(realm, way, client_id))


# ---- the commands ----------------------------------------------------------------------------------------------------

def collect(label, questions):
    """Asks each (question, function) and keeps the lines each said; a missing answer is kept with its reason."""
    result = {"label": label, "answers": {}}
    for question, ask in questions:
        lines = []

        def say(line, lines=lines):
            print(f"{question} [{label}] {line}", flush=True)
            lines.append(line)
        entry = result["answers"].setdefault(question, {"lines": lines, "missing": None})
        try:
            ask(say)
        except Exception as err:  # noqa: BLE001: the other questions are still asked
            traceback.print_exc()
            entry["missing"] = f"{type(err).__name__}: {short(str(err), 500)}"
            if isinstance(err, Unanswered):
                entry["missing"] = short(str(err), 700)
            print(f"{question} [{label}] NO ANSWER: {entry['missing']}", flush=True)
        if entry["lines"] is not lines:
            entry["lines"] += lines
    return result


def live(args):
    serve(Documents, 443, (args.cert, args.key))
    serve(Documents, 80)
    serve(Maturad, args.maturad_port)
    kc = Keycloak(args.url, args.realm_file, args.log)
    asks = [("P2", p2), ("P3", p3), ("P4", p4), ("P5", p5), ("P6", p6), ("P7", p7), ("P8", p8), ("P9", p9)]
    result = collect(args.label, [(q, lambda say, ask=ask: ask(kc, say)) for q, ask in asks])
    result["features"] = kc.info.get("features", [])
    result["version"] = kc.info.get("systemInfo", {}).get("version")
    return result


def image(args):
    result = {"label": "the image", "answers": {}}
    lines, missing = [], []
    for part in (image_features, image_classes, image_runtime):
        got = collect("the image", [("P1", lambda say, part=part: part(args.image, say))])["answers"]["P1"]
        lines += got["lines"]
        if got["missing"]:
            missing.append(f"{part.__name__}: {got['missing']}")
    result["answers"]["P1"] = {"lines": lines, "missing": "; ".join(missing) or None}
    return result


def candidates(path):
    with open(path, encoding="utf-8") as f:
        features = json.load(f).get("features", [])
    names = [f["name"] for f in features if not f.get("enabled") and WORDS.search(f"{f.get('name')} {f.get('label')}")]
    print(",".join(sorted({re.sub(r"-v(\d+)$", r":v\1", n.lower().replace("_", "-")) for n in names})))


def report(paths):
    parts = []
    for path in paths:
        with contextlib.suppress(OSError, ValueError), open(path, encoding="utf-8") as f:
            parts.append(json.load(f))
    out, gone = ["# What Keycloak does for outside MCP clients", ""], []
    for part in parts:
        if part.get("features"):
            matching = [f"{f['name']} ({f.get('type')}, {'on' if f.get('enabled') else 'off'})" for f in part["features"]
                        if WORDS.search(f"{f.get('name')} {f.get('label')}")]
            out.append(f"- {part['label']}: Keycloak {part.get('version')}; features that match: {', '.join(matching) or 'none'}")
    for question, (text, decides) in QUESTIONS.items():
        out += ["", f"## {question}. {text}", "", f"Decides: {decides}."]
        answers = [(p["label"], p["answers"][question]) for p in parts if question in p["answers"]]
        if not answers:
            gone.append(question)
            out += ["", "**No answer**: this part of the probe did not run."]
        for label, answer in answers:
            # a feature that is off cannot answer everything, so one run with a full answer is enough
            out += ["", f"**{label}**", ""] + ["- " + line.replace("|", "\\|").replace("<", "&lt;") for line in answer["lines"]]
            if answer["missing"]:
                out.append(f"- **No answer** to the rest: {answer['missing']}")
        if answers and all(answer["missing"] for _, answer in answers):
            gone.append(question)
    partly = [f"{q} ({p['label']})" for p in parts for q, answer in p["answers"].items()
              if any(": no answer: " in line for line in answer["lines"])]
    out += ["", f"Questions without an answer: {', '.join(gone) or 'none'}.",
            f"Questions with a part that has none: {', '.join(partly) or 'none'}."]
    print("\n".join(out))
    if os.environ.get("GITHUB_ACTIONS"):   # readable without the log; GitHub shows ten of a step at most
        for question in QUESTIONS:
            lines = [f"[{p['label']}] {x}" for p in reversed(parts) if question in p["answers"]
                     for x in p["answers"][question]["lines"]]
            body = "\n".join(short(x, 420) for x in lines)[:3800]
            title = f"{question} {QUESTIONS[question][0]}".replace(",", "%2C").replace(":", "%3A")
            print(f"::notice title={title}::"
                  + body.replace("%", "%25").replace("\r", "").replace("\n", "%0A"), file=sys.stderr)
    return 1 if gone else 0


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)
    p = commands.add_parser("image")
    p.add_argument("--image", required=True)
    p.add_argument("--out", required=True)
    p = commands.add_parser("live")
    for name in ("label", "url", "realm-file", "log", "cert", "key", "out"):
        p.add_argument("--" + name, required=True)
    p.add_argument("--maturad-port", type=int, required=True)
    commands.add_parser("candidates").add_argument("file")
    commands.add_parser("report").add_argument("file", nargs="+")
    args = parser.parse_args()
    if args.command == "candidates":
        return candidates(args.file)
    if args.command == "report":
        return report(args.file)
    result = image(args) if args.command == "image" else live(args)
    with open(args.out, "w", encoding="utf-8") as f:
        json.dump(result, f)
    return 0


if __name__ == "__main__":
    sys.exit(main())
