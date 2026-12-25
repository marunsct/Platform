#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Makes the realm of a development stack, moved to a production installation, that installation's own: what the
repository publishes for development is replaced, and what named the computer it was developed on. scripts/matura-compose
adopt runs it while nothing but itself reaches Keycloak; it may run again.

    KC_ADMIN_USER=admin KC_ADMIN_PASSWORD=<new> OLD_ADMIN_USER=admin OLD_ADMIN_PASSWORD=<old> \\
    MATURA_KEYCLOAK_CLIENT_SECRET=<new> OLD_CLIENT_SECRET=<old> MATURA_PUBLIC_URL=https://id.example.com \\
        python3 adopt_realm.py --url http://keycloak:6002 --issuer https://login.example.com/realms/matura

It changes the master realm's administrator's password, the secret of maturad's client, the portal's client (as
realm/matura-realm.json has it), the mail server (MATURA_KEYCLOAK_SMTP_*; none given: none), addresses fixed in the realm,
and removes the passkeys and security keys, which only work at the address they were registered at. Then it proves that
the old password and the old secret are refused and the new ones taken. It prints no secret. Lines that start with "* "
are for whoever runs the installation.
"""
import argparse
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

here = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, here)
from realm_mail import wanted as mail_wanted  # noqa: E402
from require_operator_second_factor import Keycloak  # noqa: E402

REALM = "matura"
ADMIN_CLIENT, CONSOLE = "matura-admin", "matura-console"
OURS = {ADMIN_CLIENT, CONSOLE, "matura-api", "admin-cli"}
# this computer, and the names of a development stack's own services
LOCAL = re.compile(r"(?i)\b(localhost|127(\.\d+){3}|mailpit)\b|\[::1\]|\.localhost\b")
PASSKEYS = {"webauthn", "webauthn-passwordless"}


def setting(name):
    value = os.environ.get(name, "")
    if not value:
        sys.exit(f"{name} is not set")
    return value


def grant(url, realm, form):
    """An access token, or None when Keycloak refuses the credentials."""
    try:
        with urllib.request.urlopen(f"{url}/realms/{realm}/protocol/openid-connect/token",
                                    urllib.parse.urlencode(form).encode(), timeout=60) as res:
            return json.load(res)["access_token"]
    except urllib.error.HTTPError as err:
        body = err.read().decode(errors="replace")
        # only a clear refusal counts as one: anything else would pass for proof that a password is gone
        if err.code in (400, 401) and re.search(r'"error"\s*:\s*"(invalid_grant|unauthorized_client|invalid_client)"', body):
            return None
        sys.exit(f"Keycloak answered {err.code} to a token request in {realm}: {body[:300]}")


def admin(url, user, password):
    return grant(url, "master", {"grant_type": "password", "client_id": "admin-cli", "username": user, "password": password})


def service(url, secret):
    return grant(url, REALM, {"grant_type": "client_credentials", "client_id": ADMIN_CLIENT, "client_secret": secret})


class Admin:
    """Keycloak's admin API with a token that is always fresh: the master realm's live for a minute."""

    def __init__(self, url, user, password):
        self.url, self.user, self.password, self.token, self.at = url, user, password, None, 0

    def __call__(self, realm=REALM):
        if self.token is None or time.monotonic() - self.at > 20:
            self.token, self.at = admin(self.url, self.user, self.password), time.monotonic()
            if self.token is None:
                sys.exit("the administrator's new password is refused")
        return Keycloak(self.url, realm, self.token)


def new_admin_password(url, user, password, old_user, old_password):
    if admin(url, user, password) is None:
        token = admin(url, old_user, old_password)
        if token is None:
            sys.exit("Keycloak takes neither the development stack's administrator's password nor the new one")
        master = Keycloak(url, "master", token)
        found = master.call("GET", "/users?exact=true&username=" + urllib.parse.quote(old_user, safe=""))
        if len(found) != 1:
            sys.exit(f"the master realm has {len(found)} accounts named {old_user}")
        if user != old_user:
            sys.exit(f"the administrator of the development stack is {old_user}, not {user}")
        master.call("PUT", f"/users/{found[0]['id']}/reset-password", {"type": "password", "value": password, "temporary": False})
    print("done: the administrator's password")


def client(kc, client_id):
    found = kc.call("GET", "/clients?clientId=" + urllib.parse.quote(client_id, safe=""))
    if len(found) != 1:
        sys.exit(f'the realm has {len(found)} clients "{client_id}"')
    return found[0]


def console_wanted(public_url):
    """The portal's client as a new installation gets it, without its mappers, which the realm update looks after."""
    with open(os.path.join(here, "realm", "matura-realm.json"), encoding="utf-8") as f:
        want = next(c for c in json.load(f)["clients"] if c["clientId"] == CONSOLE)
    want = json.loads(json.dumps(want).replace("${MATURA_PUBLIC_URL}", public_url))
    return {k: v for k, v in want.items() if k not in ("protocolMappers", "defaultClientScopes", "optionalClientScopes")}


def own_addresses(kc, public_url):
    console, want = client(kc, CONSOLE), console_wanted(public_url)
    attributes = {**(console.get("attributes") or {}), **want.pop("attributes", {})}
    kc.call("PUT", f"/clients/{console['id']}", {**console, "rootUrl": "", "adminUrl": "", **want, "attributes": attributes})
    print(f'done: the addresses of "{CONSOLE}"')

    realm = kc.call("GET", "")
    change = {"realm": REALM, "smtpServer": mail_wanted() or {}}
    if realm.get("sslRequired") == "none":
        change["sslRequired"] = "external"
    attributes = realm.get("attributes") or {}
    if attributes.get("frontendUrl"):  # Keycloak removes the attributes that the request leaves out
        change["attributes"] = {k: v for k, v in attributes.items() if k != "frontendUrl"}
    for prefix in ("webAuthnPolicy", "webAuthnPolicyPasswordless"):
        origins = realm.get(prefix + "ExtraOrigins") or []
        kept = [o for o in origins if not LOCAL.search(o)]
        if realm.get(prefix + "RpId") or kept != origins:
            # Keycloak sets such a policy as a whole. An empty RpId is the address of the sign-in pages
            passwordless = prefix != "webAuthnPolicy"
            change.update({k: v for k, v in realm.items() if k.startswith(prefix)
                           and k.startswith("webAuthnPolicyPasswordless") == passwordless})
            change.update({prefix + "RpId": "", prefix + "ExtraOrigins": kept})
    kc.call("PUT", "", change)
    print("done: the realm sends mail through " + change["smtpServer"]["host"] if change["smtpServer"]
          else "done: the realm has no mail server")


def people(admin_api):
    first = 0
    while page := admin_api().call("GET", f"/users?briefRepresentation=true&max=100&first={first}"):
        yield from page
        first += len(page)


def remove_passkeys(admin_api):
    """They are bound to the old address: whoever has nothing else for a second factor could never sign in again."""
    for user in people(admin_api):
        path = f"/users/{user['id']}"
        kinds = admin_api().call("GET", path + "/credentials")
        dead = [c for c in kinds if c["type"] in PASSKEYS]
        for c in dead:
            admin_api().call("DELETE", f"{path}/credentials/{c['id']}")
        if not dead:
            continue
        name = user.get("email") or user["username"]
        rest = {c["type"] for c in kinds} - PASSKEYS
        print(f"* {name}: {len(dead)} passkeys or security keys of the old address were removed; register them again.")
        if "password" not in rest and not admin_api().call("GET", path + "/federated-identity"):
            print(f"* {name} HAS NO PASSWORD and cannot sign in until you set one: Forgot password, or the People page.")


def local_values(value, path=""):
    """Every text in value that names this computer, with where it stands."""
    if isinstance(value, dict):
        for k, v in value.items():
            yield from local_values(v, f"{path}.{k}" if path else k)
    elif isinstance(value, list):
        for v in value:
            yield from local_values(v, path)
    elif isinstance(value, str) and LOCAL.search(value):
        yield path, value


def look(admin_api, issuer):
    """Lists what the realm holds; False when something of Matura's own still names the development stack."""
    kc, clean = admin_api(), True
    realm = kc.call("GET", "")
    print(f"sslRequired {realm.get('sslRequired')}, in the master realm {admin_api('master').call('GET', '').get('sslRequired')}")
    # not the client policies, which name this computer as where a program on it is sent back to (update_realm.py)
    fixed = {k: v for k, v in realm.items() if k.startswith("webAuthnPolicy")}
    fixed.update({k: v for k, v in (realm.get("attributes") or {}).items() if not k.startswith("client-policies")})
    for path, value in local_values(fixed):
        clean = False
        print(f"LEFT: the realm's {path}: {value}")
    for c in sorted(kc.call("GET", "/clients?max=1000"), key=lambda c: c["clientId"]):
        print(f"  {c['clientId']}  {' '.join(sorted(c.get('redirectUris') or [])) or '-'}")
        found = list(local_values({k: v for k, v in c.items()
                                   if k in ("rootUrl", "baseUrl", "adminUrl", "redirectUris", "webOrigins", "attributes")}))
        if c["clientId"] in OURS:
            for path, value in found:
                clean = False
                print(f"LEFT: {c['clientId']} {path}: {value}")
        elif found and c["clientId"] != "matura-cli":  # matura login comes back to the person's own computer
            print(f"* The app's client {c['clientId']} names the visitor's own computer ({', '.join(sorted({v for _, v in found}))}): "
                  "signing in to it works in a browser on this server only.")
    for p in kc.call("GET", "/identity-provider/instances?max=1000"):
        print(f"* The identity provider {p['alias']} ({p['providerId']}) must allow the new redirect address {issuer}/broker/{p['alias']}/endpoint")
        for path, value in local_values(p.get("config") or {}):
            print(f"* The identity provider {p['alias']} has an address that only the old set-up reached: {path} {value}")
    others = [u["username"] for u in admin_api("master").call("GET", "/users?max=1000") if u["username"] != admin_api.user]
    if others:
        print("* Other accounts of Keycloak's master realm keep their passwords: " + ", ".join(sorted(others)))
    return clean


def main():
    p = argparse.ArgumentParser(description="Make the realm of a development stack a production installation's own.")
    p.add_argument("--url", required=True, help="Keycloak's address, without /realms/…")
    p.add_argument("--issuer", required=True, help="the realm's new public address")
    args = p.parse_args()
    url, public_url = args.url.rstrip("/"), setting("MATURA_PUBLIC_URL").rstrip("/")
    user, password = setting("KC_ADMIN_USER"), setting("KC_ADMIN_PASSWORD")
    old_user, old_password = setting("OLD_ADMIN_USER"), setting("OLD_ADMIN_PASSWORD")
    secret, old_secret = setting("MATURA_KEYCLOAK_CLIENT_SECRET"), setting("OLD_CLIENT_SECRET")
    if password == old_password or secret == old_secret:
        sys.exit("the new password and secret must not be the development stack's")

    new_admin_password(url, user, password, old_user, old_password)
    admin_api = Admin(url, user, password)
    master = admin_api("master")
    if master.call("GET", "").get("sslRequired") == "none":
        master.call("PUT", "", {"realm": "master", "sslRequired": "external"})
    kc = admin_api()
    c = client(kc, ADMIN_CLIENT)
    kc.call("PUT", f"/clients/{c['id']}", {**c, "secret": secret})
    print(f'done: the secret of "{ADMIN_CLIENT}"')
    own_addresses(kc, public_url)
    remove_passkeys(admin_api)
    clean = look(admin_api, args.issuer.rstrip("/"))

    for refused, what in ((admin(url, old_user, old_password) is None, "the old administrator's password is refused"),
                          (service(url, old_secret) is None, "the old client secret is refused"),
                          (service(url, secret) is not None, "the new client secret is taken")):
        print(("proven: " if refused else "NOT SO: ") + what)
        clean = clean and refused
    if not clean:
        sys.exit("the realm still holds something of the development stack")
    return 0


if __name__ == "__main__":
    sys.exit(main())
