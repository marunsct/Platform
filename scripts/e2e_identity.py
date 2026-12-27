# SPDX-License-Identifier: Apache-2.0
"""End-to-end check of MFA enforcement, step-up (acr), recovery-code prompts, sessions, tenant SSO (OIDC and SAML),
SSO-only with break-glass, roles from the groups in a sign-in (TS12, TS13), the first sign-in with a social account
(access features §2.3) and linking and disconnecting one from a signed-in account, against Keycloak 26.8 with the Matura extension and the realm from
keycloak/realm, and a maturad that uses it (MATURA_AUTH=oidc, MATURA_ENV=development, MATURA_KEYCLOAK_CLIENT_SECRET
set, superuser database URL so the script can seed rows).

    MATURA_E2E_KEYCLOAK=http://localhost:8190 MATURA_E2E_MATURAD=http://localhost:8091 \
    MATURA_E2E_DATABASE=postgres://postgres@localhost:55432/matura python3 scripts/e2e_identity.py

MATURA_E2E_PUBLIC_URL (default MATURA_E2E_MATURAD) is the MATURA_PUBLIC_URL the realm was imported with.
MATURA_E2E_MAILPIT (default http://localhost:6003) is where Keycloak's mail lands. Without psql on this machine,
MATURA_E2E_PSQL gives the command that runs it, instead of MATURA_E2E_DATABASE, for example
"docker compose -f deploy/compose/compose.yaml exec -T postgres psql -U postgres -d matura".

The SAML part runs when MATURA_E2E_SAMLIDP is where this script reaches a mock identity provider started as

    go run ./cmd/matura-mockidp -addr :9400 -issuer http://localhost:9400 -choose \
        -user 'sara@saml-e2e.test:Sara Saml' -user 'mallory@evil.test:Mallory' \
        -user 'nora@saml-e2e.test:Nora New:e2e-eng' -user 'olga@saml-e2e.test:Olga New:e2e-eng'

and with it the part of roles from the groups in a sign-in, by SAML and by OIDC (client matura, secret matura-secret).

MATURA_E2E_SAML_METADATA is the metadata URL maturad and Keycloak fetch (default $MATURA_E2E_SAMLIDP/saml/metadata);
for addresses that are not public, maturad needs MATURA_OUTBOUND_ALLOW.

The part of `matura login` runs when MATURA_E2E_CLI is the matura command built from cmd/matura.

The linking part is skipped in a realm that has a provider named google or github: it makes and removes its own.

Needs requests and beautifulsoup4. It turns on direct grants for matura-console (to get an owner token) and creates
throwaway realms as the tenant's OIDC identity provider and as a social one, which it deletes. Do not run it against
a shared realm.
"""
import base64, hashlib, hmac, json, os, re, secrets, shlex, shutil, struct, sys, tempfile, time, uuid
import requests
import http.cookiejar
import urllib.parse
from bs4 import BeautifulSoup
import subprocess

KC = os.environ.get("MATURA_E2E_KEYCLOAK", "http://localhost:6002")
MD = os.environ.get("MATURA_E2E_MATURAD", "http://localhost:6001")
MAIL = os.environ.get("MATURA_E2E_MAILPIT", "http://localhost:6003")
# the portal's redirect URI in the realm: ${MATURA_PUBLIC_URL}/invitations/accept
REDIRECT = os.environ.get("MATURA_E2E_PUBLIC_URL", MD).rstrip("/") + "/invitations/accept"
PSQL = shlex.split(os.environ.get("MATURA_E2E_PSQL", "")) or ["psql", os.environ["MATURA_E2E_DATABASE"]]


def sql(q):
    return subprocess.run([*PSQL, "-v", "ON_ERROR_STOP=1", "-tAc", q], check=True, capture_output=True, text=True).stdout.strip()


class Browser:
    """Just enough of a browser: cookies by name and path (Keycloak's are Secure, Version=1, on plain-HTTP localhost,
    which http.cookiejar will not send back)."""

    def __init__(self):
        self.s = requests.Session()
        self.s.trust_env = False
        self.jar = {}
        self.headers = self.s.headers

    def _cookie(self, url):
        path = requests.utils.urlparse(url).path
        return "; ".join(f"{n}={v}" for (n, p), v in self.jar.items() if path.startswith(p.rstrip("/")))

    def request(self, method, url, allow_redirects=False, **kw):
        while True:
            h = dict(kw.pop("headers", {}) or {})
            c = self._cookie(url)
            if c:
                h["Cookie"] = c
            r = self.s.request(method, url, headers=h, allow_redirects=False, **kw)
            for raw in r.raw.headers.get_all("Set-Cookie") or []:
                nv, *attrs = raw.split(";")
                n, _, v = nv.partition("=")
                path = next((a.split("=", 1)[1] for a in attrs if a.strip().lower().startswith("path=")), "/")
                maxage = next((a.split("=", 1)[1] for a in attrs if a.strip().lower().startswith("max-age=")), None)
                if maxage == "0" or v == "":
                    self.jar.pop((n.strip(), path.strip()), None)
                else:
                    self.jar[(n.strip(), path.strip())] = v.strip()
            if not allow_redirects or r.status_code not in (301, 302, 303, 307):
                return r
            url, method, kw = requests.compat.urljoin(url, r.headers["Location"]), "GET", {}

    def get(self, url, allow_redirects=True, **kw):
        return self.request("GET", url, allow_redirects=allow_redirects, **kw)

    def post(self, url, allow_redirects=True, **kw):
        return self.request("POST", url, allow_redirects=allow_redirects, **kw)

    def put(self, url, **kw):
        return self.request("PUT", url, **kw)

    def delete(self, url, **kw):
        return self.request("DELETE", url, **kw)


def sess():
    return Browser()


class Admin(Browser):
    """The Keycloak administrator; the master realm's tokens live a minute, so each is renewed in good time."""

    since = 0

    def request(self, method, url, **kw):
        if time.time() - self.since > 30:
            self.since = time.time()
            t = sess().post(f"{KC}/realms/master/protocol/openid-connect/token", data={
                "client_id": "admin-cli", "username": "admin", "password": "admin", "grant_type": "password"}).json()
            self.headers["Authorization"] = "Bearer " + t["access_token"]
        return super().request(method, url, **kw)


def admin():
    return Admin()


A = admin()


def kc_user(realm, email, password):
    r = A.post(f"{KC}/admin/realms/{realm}/users", json={"username": email, "email": email, "emailVerified": True,
               "enabled": True, "firstName": "Test", "lastName": "User",
               "credentials": [{"type": "password", "value": password, "temporary": False}]})
    assert r.status_code in (201, 409), r.text
    return A.get(f"{KC}/admin/realms/{realm}/users", params={"email": email, "exact": "true"}).json()[0]["id"]


def totp(secret_b32, t=None):
    key = secret_b32.encode()  # Keycloak's totpSecret field is the raw key
    counter = int((t or time.time()) // 30)
    h = hmac.new(key, struct.pack(">Q", counter), hashlib.sha1).digest()
    o = h[-1] & 0x0F
    return "%06d" % ((struct.unpack(">I", h[o:o + 4])[0] & 0x7FFFFFFF) % 1000000)


def start_login(s, extra=None):
    verifier = secrets.token_urlsafe(48)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
    params = {"client_id": "matura-console", "redirect_uri": REDIRECT,
              "response_type": "code", "scope": "openid", "code_challenge": challenge,
              "code_challenge_method": "S256", "state": "x"}
    params.update(extra or {})
    s.verifier = verifier
    url = f"{KC}/realms/matura/protocol/openid-connect/auth?" + requests.compat.urlencode(params)
    return s.get(url, allow_redirects=True)


def form_post(s, page, data, form_id=None):
    soup = BeautifulSoup(page.text, "html.parser")
    form = soup.find("form", id=form_id) if form_id else soup.find("form")
    assert form is not None, page.text[:2000]
    fields = {i.get("name"): i.get("value", "") for i in form.find_all("input") if i.get("name")}
    fields.update(data)
    return s.post(form.get("action") or page.url, data=fields, allow_redirects=False)


def follow(s, r):
    while r.status_code in (302, 303) and not r.headers["Location"].startswith(REDIRECT):
        r = s.get(r.headers["Location"], allow_redirects=False)
    return r


def done(r):
    return r.status_code in (302, 303) and r.headers["Location"].startswith(REDIRECT) \
        and "code=" in r.headers["Location"]


def start(s, extra=None):
    """An authorisation request that stops at the redirect back to the app, or at the first page."""
    s.verifier = secrets.token_urlsafe(48)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(s.verifier.encode()).digest()).rstrip(b"=").decode()
    params = {"client_id": "matura-console", "redirect_uri": REDIRECT, "response_type": "code", "scope": "openid",
              "code_challenge": challenge, "code_challenge_method": "S256", "state": "x"}
    params.update(extra or {})
    return follow(s, s.get(f"{KC}/realms/matura/protocol/openid-connect/auth?" +
                           requests.compat.urlencode(params), allow_redirects=False))


def page_kind(r):
    """Which step of a sign-in a response is."""
    if done(r):
        return "done"
    soup = BeautifulSoup(r.text, "html.parser")
    for kind, name in (("enrol-totp", "totpSecret"), ("recovery-setup", "generatedRecoveryAuthnCodes"),
                       ("recovery-code", "recoveryCodeInput"), ("otp", "otp"), ("new-password", "password-new"),
                       ("register", "password-confirm"), ("password", "password"), ("profile", "firstName")):
        if soup.find("input", {"name": name}) is not None:
            return kind
    return "other"


def text(r):
    return " ".join(BeautifulSoup(r.text, "html.parser").get_text(" ").split())


def field(r, name):
    return BeautifulSoup(r.text, "html.parser").find("input", {"name": name})["value"]


def submit(s, r, data, form_id=None):
    return follow(s, form_post(s, r, data, form_id))


def password(s, r, user, pw="correct-horse-battery"):
    return submit(s, r, {"username": user, "password": pw})


def enrol_totp(s, r):
    secret = field(r, "totpSecret")
    return secret, submit(s, r, {"totp": totp(secret), "userLabel": "phone"})


def enter_otp(s, r, secret):
    time.sleep(31 - time.time() % 30)  # a code may be used only once: wait for one that has not been
    return submit(s, r, {"otp": totp(secret)})


def save_recovery_codes(s, r):
    codes = [c for c in re.split(r"[,\s]+", field(r, "generatedRecoveryAuthnCodes")) if c]
    return codes, submit(s, r, {"userLabel": "codes"}, "kc-recovery-codes-settings-form")


def claims(s, r):
    """Exchanges the code the sign-in ended with and returns the access token's claims."""
    code = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers["Location"]).query)["code"][0]
    t = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "grant_type": "authorization_code", "client_id": "matura-console", "code": code,
        "redirect_uri": REDIRECT, "code_verifier": s.verifier}).json()
    payload = t["access_token"].split(".")[1]
    return json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))


def acr(s, r):
    return claims(s, r).get("acr") if done(r) else "no sign-in: " + page_kind(r)


def direct_grant(user, pw="correct-horse-battery", **more):
    return sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "client_id": "matura-console", "grant_type": "password", "username": user, "password": pw,
        "scope": "openid", **more}).json()


def console_token(user):
    """A fresh access token for maturad, which lives five minutes."""
    return direct_grant(user)["access_token"]


def mail_link(to):
    """The newest link Keycloak mailed to the address."""
    for _ in range(60):
        found = requests.get(f"{MAIL}/api/v1/search", params={"query": f"to:{to}"}).json().get("messages") or []
        if found:
            body = requests.get(f"{MAIL}/api/v1/message/{found[0]['ID']}").json()["Text"]
            return re.search(r"https?://\S+action-token\S+", body).group(0)
        time.sleep(1)
    raise AssertionError(f"no mail to {to}")


ok = True


def check(cond, msg):
    global ok
    print(("PASS " if cond else "FAIL ") + msg)
    ok = ok and cond


# --- MFA policy ---------------------------------------------------------------------------------------------------
RUN = uuid.uuid4().hex[:6]
DOMAIN = f"acme-{RUN}.test"
email = f"mfa-{RUN}@{DOMAIN}"
uid = kc_user("matura", email, "correct-horse-battery")
tid = str(uuid.uuid4())
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{uid}', '{email}', true, 'active', nextval('matura_version_seq'));
INSERT INTO tenant (id, slug, name, kind, status, version, access_v2_at) VALUES ('{tid}', 'acme-{tid[:6]}', 'Acme', 'company', 'active', nextval('matura_version_seq'), now());
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{uid}', 'owner', 'active', nextval('matura_version_seq'));""")

s = sess()
r = form_post(s, start_login(s), {"username": email, "password": "correct-horse-battery"})
r = follow(s, r)
check(done(r), "no MFA policy: password alone signs in")
check(acr(s, r) == "1", "a password sign-in has acr 1, and no recovery codes are asked for without a second factor")

sql(f"INSERT INTO security_policy (tenant_id, require_mfa, version) VALUES ('{tid}', true, nextval('matura_version_seq'))")
s = sess()
r = form_post(s, start_login(s), {"username": email, "password": "correct-horse-battery"})
r = follow(s, r)
page = s.get(r.headers["Location"]) if r.status_code in (302, 303) else r
check("totp" in page.text.lower() and not done(r), "MFA required: sign-in stops at TOTP enrolment")
soup = BeautifulSoup(page.text, "html.parser")
secret_input = soup.find("input", {"name": "totpSecret"})
secret = secret_input["value"] if secret_input else None
check(secret is not None, "TOTP secret offered")
if secret:
    r = follow(s, form_post(s, page, {"totp": totp(secret), "userLabel": "phone"}))
    check(page_kind(r) == "recovery-setup", f"after enrolling TOTP recovery codes are asked for: {page_kind(r)}")
    codes, r = save_recovery_codes(s, r)
    check(done(r) and len(codes) >= 10, f"with {len(codes)} recovery codes saved the sign-in finishes")
    check(acr(s, r) == "2", "the sign-in that enrolled a second factor has acr 2")
    s = sess()
    r = follow(s, form_post(s, start_login(s), {"username": email, "password": "correct-horse-battery"}))
    page = s.get(r.headers["Location"]) if r.status_code in (302, 303) else r
    check(not done(r) and BeautifulSoup(page.text, "html.parser").find("input", {"name": "otp"}) is not None,
          "next sign-in asks for the one-time code")
    r = enter_otp(s, page, secret)
    check(done(r), "with the code the sign-in finishes, and recovery codes are not asked for again")
    check(acr(s, r) == "2", "a sign-in with a second factor has acr 2")

    # the phone is lost: a recovery code stands in for it
    s = sess()
    page = password(s, start(s), email)
    other = BeautifulSoup(page.text, "html.parser").find("form", id="kc-select-try-another-way-form")
    check(other is not None, "the code page offers another way")
    if other is not None:
        page = follow(s, s.post(other["action"], data={"tryAnotherWay": "on"}, allow_redirects=False))
        # one form per choice, each holding the execution it selects
        choice = next((li.form for li in BeautifulSoup(page.text, "html.parser").find_all("li")
                       if li.form is not None and "Recovery" in li.get_text()), None)
        check(choice is not None, f"recovery codes are one of the choices: {text(page)[:200]}")
        if choice is not None:
            page = follow(s, s.post(choice["action"], allow_redirects=False,
                                    data={"authenticationExecution": choice.find("input")["value"]}))
            check(page_kind(page) == "recovery-code", f"the recovery code page: {page_kind(page)}")
            r = submit(s, page, {"recoveryCodeInput": codes[0]})
            check(acr(s, r) == "2", "a recovery code signs in with acr 2")

# --- maturad session and MFA endpoints with a real token ----------------------------------------------------------
A.put(f"{KC}/admin/realms/matura/clients/" +
      A.get(f"{KC}/admin/realms/matura/clients", params={"clientId": "matura-console"}).json()[0]["id"],
      json={"clientId": "matura-console", "directAccessGrantsEnabled": True})
owner_email = f"owner-{RUN}@{DOMAIN}"
oid = kc_user("matura", owner_email, "correct-horse-battery")
tok = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token",
                  data={"client_id": "matura-console", "grant_type": "password", "username": owner_email,
                        "password": "correct-horse-battery", "scope": "openid"}).json()
check("access_token" in tok, "owner gets a token (direct grant enabled on the private instance)")
M = sess()
M.headers["Authorization"] = "Bearer " + tok["access_token"]
me = M.get(f"{MD}/v1/me/sessions").json()
check(len(me["items"]) == 1 and me["items"][0]["current"], f"GET /v1/me/sessions lists the current session: {me}")
mfa = M.get(f"{MD}/v1/me/mfa").json()
check(mfa["configured"] is False and mfa["required"] is False, f"GET /v1/me/mfa: {mfa}")
sql(f"INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{oid}', 'owner', 'active', nextval('matura_version_seq'))")
# acme verifies the members' email domain, so its owner governs them
sql(f"INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version) VALUES ('{tid}', '{DOMAIN}', 'c', now(), nextval('matura_version_seq'))")
r = M.get(f"{MD}/v1/tenants/{tid}/members/{uid}/sessions")
check(r.status_code == 200, f"owner lists a member's sessions: {r.status_code} {r.text[:200]}")
r = M.post(f"{MD}/v1/tenants/{tid}/members/{uid}:reset-mfa")
check(r.status_code == 200 and r.json()["removed"] == 2, f"owner resets the member's MFA: {r.status_code} {r.text[:200]}")
creds = A.get(f"{KC}/admin/realms/matura/users/{uid}/credentials").json()
check([c["type"] for c in creds] == ["password"], f"only the password is left: {[c['type'] for c in creds]}")

# --- sign-in events in the audit log -----------------------------------------------------------------------------
# an organisation of its own, which asks for no second factor, so that the password grant signs its member in
signer, wrong = f"events-{RUN}@events-{RUN}.test", f"wrong-{secrets.token_hex(8)}"
signer_id, events_tid = kc_user("matura", signer, "correct-horse-battery"), str(uuid.uuid4())
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{signer_id}', '{signer}', true, 'active', nextval('matura_version_seq'));
INSERT INTO tenant (id, slug, name, kind, status, version, access_v2_at) VALUES ('{events_tid}', 'events-{RUN}', 'Events', 'company', 'active', nextval('matura_version_seq'), now());
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{events_tid}', '{signer_id}', 'owner', 'active', nextval('matura_version_seq'))""")
session = direct_grant(signer)
check("access_token" in session, f"the member signs in: {session.get('error_description', '')}")
check("access_token" not in direct_grant(signer, wrong), "a wrong password does not")
out = sess().post(f"{KC}/realms/matura/protocol/openid-connect/logout", data={
    "client_id": "matura-console", "refresh_token": session.get("refresh_token", "")})
check(out.status_code == 204, f"and signs out: {out.status_code} {out.text[:200]}")
expected = {"user.signed_in", "user.sign_in_failed", "user.signed_out"}
for _ in range(30):  # Keycloak reports them from a queue, beside the sign-in
    recorded_events = set(sql(f"SELECT action FROM audit_event WHERE tenant_id = '{events_tid}' "
                              f"AND actor_id = '{signer_id}'").split())
    if expected <= recorded_events:
        break
    time.sleep(1)
check(expected <= recorded_events,
      f"the organisation's audit log has the sign-in, the failure and the sign-out: {sorted(recorded_events)}")
check(sql(f"SELECT count(*) FROM audit_event WHERE tenant_id = '{events_tid}' AND data::text LIKE '%{wrong}%'") == "0",
      "and nothing of what was typed as the password")

# --- SSO ----------------------------------------------------------------------------------------------------------
idp_realm = "wt-identity-acme-idp"
A.delete(f"{KC}/admin/realms/{idp_realm}")
A.post(f"{KC}/admin/realms", json={"realm": idp_realm, "enabled": True, "clients": [{
    "clientId": "matura", "enabled": True, "publicClient": False, "secret": "idp-secret",
    "standardFlowEnabled": True, "redirectUris": [f"{KC}/realms/matura/broker/*"]}]}).raise_for_status()
kc_user(idp_realm, f"dana@{DOMAIN}", "idp-password-123")
kc_user(idp_realm, "eve@evil.test", "idp-password-123")
slug = sql(f"SELECT slug FROM tenant WHERE id = '{tid}'")
connection = {"protocol": "oidc", "discovery_url": f"{KC}/realms/{idp_realm}", "client_id": "matura",
              "client_secret": "idp-secret"}
# an identity provider can sign in as anyone in the domains, so an admin (who could point it at their own) may not
adm_email = f"adm-{RUN}@{DOMAIN}"
adm_id = kc_user("matura", adm_email, "correct-horse-battery")
# the token first: acme requires a second factor, so its members get none from the password grant
adm = sess()
adm.headers["Authorization"] = "Bearer " + console_token(adm_email)
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{adm_id}', '{adm_email}', true, 'active', nextval('matura_version_seq'))
  ON CONFLICT (id) DO NOTHING;
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{adm_id}', 'admin', 'active', nextval('matura_version_seq'))""")
r = adm.post(f"{MD}/v1/tenants/{tid}/sso", json=connection)
check(r.status_code == 403, f"an admin cannot connect an identity provider: {r.status_code} {r.text[:200]}")
seen = adm.get(f"{MD}/v1/tenants/{tid}/domains")
check(seen.status_code == 200, f"the admin's token works for what admins may do: {seen.status_code} {seen.text[:200]}")
r = M.post(f"{MD}/v1/tenants/{tid}/sso", json=connection)
check(r.status_code == 201, f"connect an OIDC IdP: {r.status_code} {r.text[:300]}")
alias = f"t-{slug}"
d = sess().get(f"{MD}/v1/sso/discover", params={"email": f"dana@{DOMAIN}"}).json()
check(d.get("idp_hint") == alias, f"discovery: {d}")


def sso_login(user):
    s = sess()
    page = start_login(s, {"kc_idp_hint": alias})
    r = form_post(s, page, {"username": user, "password": "idp-password-123"})
    return s, follow(s, r)


s, r = sso_login(f"dana@{DOMAIN}")
check(done(r), f"dana signs in through the tenant IdP: {r.status_code} {r.headers.get('Location', '')[:120]}")
dana = A.get(f"{KC}/admin/realms/matura/users", params={"email": f"dana@{DOMAIN}", "exact": "true"}).json()
joined = dana and sql(f"SELECT tenant_role FROM membership WHERE tenant_id = '{tid}' AND user_id = '{dana[0]['id']}'")
check(joined == "member", f"dana joined the tenant just in time: {joined!r}")

s, r = sso_login("eve@evil.test")
page = r if r.status_code == 200 else s.get(r.headers["Location"]) if r.status_code in (302, 303) else r
check(not done(r) and "verified domains" in page.text, "eve@evil.test is refused by the tenant IdP check")
evil = A.get(f"{KC}/admin/realms/matura/users", params={"email": "eve@evil.test", "exact": "true"}).json()
check(evil == [], "no account was created for eve")

frank = kc_user("matura", f"frank@{DOMAIN}", "frank-local-password")
kc_user(idp_realm, f"frank@{DOMAIN}", "idp-password-123")
s, r = sso_login(f"frank@{DOMAIN}")
links = A.get(f"{KC}/admin/realms/matura/users/{frank}/federated-identity").json()
check(done(r) and [l["identityProvider"] for l in links] == [alias],
      f"an existing account with the verified-domain email is linked, not duplicated: {links}")

# --- step-up (acr) ------------------------------------------------------------------------------------------------
stepper = f"step-{RUN}@home-{RUN}.test"
kc_user("matura", stepper, "correct-horse-battery")
s = sess()
r = password(s, start(s), stepper)
check(acr(s, r) == "1", "step-up: a user without a second factor starts at acr 1")
r = start(s)
check(done(r), "the session signs in to the next request without a prompt")
r = start(s, {"acr_values": "2"})
check(page_kind(r) == "enrol-totp", f"acr_values=2 asks for a second factor, not the password: {page_kind(r)}")
if page_kind(r) == "enrol-totp":
    step_secret, r = enrol_totp(s, r)
    check(page_kind(r) == "recovery-setup", f"step-up enrolment asks for recovery codes: {page_kind(r)}")
    _, r = save_recovery_codes(s, r)
    check(acr(s, r) == "2", "after step-up the token has acr 2")
    r = start(s, {"acr_values": "2"})
    check(acr(s, r) == "2", "the session keeps acr 2")
    s = sess()
    r = password(s, start(s), stepper)
    check(page_kind(r) == "otp", f"a user with a second factor is asked for it unprompted: {page_kind(r)}")

# an enrolment that is started and abandoned gives nothing
walker = f"walk-{RUN}@home-{RUN}.test"
kc_user("matura", walker, "correct-horse-battery")
s = sess()
password(s, start(s), walker)
r = start(s, {"acr_values": "2"})
check(page_kind(r) == "enrol-totp", f"step-up stops at enrolment: {page_kind(r)}")
r = start(s, {"acr_values": "2"})
check(page_kind(r) == "enrol-totp", f"abandoning the enrolment does not give acr 2: {page_kind(r)}")
r = start(s)
check(not done(r) or acr(s, r) != "2", f"nor does a request without acr_values: {page_kind(r)}")

# a user whose factor was added after a password sign-in is challenged for it when the app asks for acr 2
late = f"late-{RUN}@home-{RUN}.test"
kc_user("matura", late, "correct-horse-battery")
first, second = sess(), sess()
password(first, start(first), late)
password(second, start(second), late)
r = start(first, {"acr_values": "2"})
late_secret, r = enrol_totp(first, r)
_, r = save_recovery_codes(first, r)
r = start(second, {"claims": json.dumps({"id_token": {"acr": {"essential": True, "values": ["2"]}}})})
check(page_kind(r) == "otp", f"an essential acr 2 request challenges the factor: {page_kind(r)}")
if page_kind(r) == "otp":
    r = enter_otp(second, r, late_secret)
    check(acr(second, r) == "2", "the challenged session reaches acr 2")

# --- a social identity provider (post-login flow) -----------------------------------------------------------------
social_realm = "wt-identity-social"
A.delete(f"{KC}/admin/realms/{social_realm}")
A.post(f"{KC}/admin/realms", json={"realm": social_realm, "enabled": True, "clients": [{
    "clientId": "matura", "enabled": True, "publicClient": False, "secret": "social-secret",
    "standardFlowEnabled": True, "redirectUris": [f"{KC}/realms/matura/broker/*"]}]}).raise_for_status()
base = f"{KC}/realms/{social_realm}/protocol/openid-connect"
social = f"wt-social-{RUN}"
A.post(f"{KC}/admin/realms/matura/identity-provider/instances", json={
    "alias": social, "providerId": "oidc", "enabled": True, "trustEmail": True,
    "firstBrokerLoginFlowAlias": "first broker login", "postBrokerLoginFlowAlias": "matura post broker login",
    "config": {"clientId": "matura", "clientSecret": "social-secret", "authorizationUrl": base + "/auth",
               "tokenUrl": base + "/token", "defaultScope": "openid email profile", "syncMode": "IMPORT",
               "clientAuthMethod": "client_secret_post"}}).raise_for_status()


def social_login(user, s=None):
    s = s or sess()
    page = start(s, {"kc_idp_hint": social})
    r = password(s, page, user, "idp-password-123")
    if page_kind(r) == "profile":
        r = submit(s, r, {})
    return s, r


hobby = f"hobby-{RUN}@home-{RUN}.test"
kc_user(social_realm, hobby, "idp-password-123")
s, r = social_login(hobby)
check(acr(s, r) == "1", f"social sign-in without a second factor: acr 1 ({text(r)[:200] if not done(r) else ''})")
r = start(s)
check(done(r), f"a social session signs in to the next request without a prompt: {page_kind(r)}")
r = start(s, {"acr_values": "2"})
check(page_kind(r) == "enrol-totp", f"step-up from a social session: {page_kind(r)}")
if page_kind(r) == "enrol-totp":
    hobby_secret, r = enrol_totp(s, r)
    _, r = save_recovery_codes(s, r)
    check(acr(s, r) == "2", "step-up from a social session reaches acr 2")
    s, r = social_login(hobby)
    check(page_kind(r) == "otp", f"the next social sign-in asks for the factor: {page_kind(r)}")
    if page_kind(r) == "otp":
        r = enter_otp(s, r, hobby_secret)
        check(acr(s, r) == "2", "social sign-in with the factor has acr 2")

# --- the first sign-in with Google or GitHub (access features §2.3) -----------------------------------------------
# The throwaway social realm stands in for both: one provider that Keycloak trusts for addresses (as Google), one it
# does not (as GitHub). Both use Matura's first-login flow, as maturad makes the real ones.
KCR = f"{KC}/admin/realms/matura"
FIRST_LOGIN = "matura social first login"


def first_login_provider(trusted):
    alias = f"wt-firstlogin-{'trusted' if trusted else 'untrusted'}-{RUN}"
    A.post(f"{KCR}/identity-provider/instances", json={
        "alias": alias, "providerId": "oidc", "enabled": True, "trustEmail": trusted,
        "firstBrokerLoginFlowAlias": FIRST_LOGIN, "postBrokerLoginFlowAlias": "matura post broker login",
        "config": {"clientId": "matura", "clientSecret": "social-secret", "authorizationUrl": base + "/auth",
                   "tokenUrl": base + "/token", "defaultScope": "openid email profile", "syncMode": "IMPORT",
                   "clientAuthMethod": "client_secret_post"}}).raise_for_status()
    return alias


as_google, as_github = first_login_provider(True), first_login_provider(False)


def first_login(alias, user, extra=None):
    s = sess()
    page = start_login(s, {"kc_idp_hint": alias, **(extra or {})})
    return s, follow(s, form_post(s, page, {"username": user, "password": "idp-password-123"}))


def account(address):
    found = A.get(f"{KCR}/users", params={"email": address, "exact": "true"}).json()
    return found[0] if found else None


def links(address):
    a = account(address)
    return [l["identityProvider"] for l in A.get(f"{KCR}/users/{a['id']}/federated-identity").json()] if a else []


def social_address(kind):
    address = f"{kind}-{RUN}@home-{RUN}.test"
    kc_user(social_realm, address, "idp-password-123")
    return address


# a new account: confirmed when the provider is trusted for addresses, else confirmed by mail first
fresh = social_address("fresh")
s, r = first_login(as_google, fresh)
check(done(r) and account(fresh) and account(fresh)["emailVerified"] and links(fresh) == [as_google],
      f"a first social sign-in makes a confirmed account: {page_kind(r)} {text(r)[:200] if not done(r) else ''}")
unsure = social_address("unsure")
s, r = first_login(as_github, unsure)
check(not done(r) and account(unsure) and not account(unsure)["emailVerified"] and "open the link" in text(r).lower(),
      f"an address the provider is not trusted for is confirmed by mail before the sign-in ends: {text(r)[:200]}")
r = follow(s, s.get(mail_link(unsure), allow_redirects=False))
check(done(r) and account(unsure)["emailVerified"], f"and the mailed link finishes it: {page_kind(r)} {text(r)[:200]}")

# an existing confirmed account: linked only after it is proven
proven = f"proven-{RUN}@home-{RUN}.test"
kc_user("matura", proven, "correct-horse-battery")
kc_user(social_realm, proven, "idp-password-123")
s, r = first_login(as_google, proven)
check(not done(r) and "already exists" in text(r).lower(),
      f"an existing confirmed account is not linked without asking: {text(r)[:200]}")
r = submit(s, r, {"submitAction": "linkAccount"})
proof = text(r)
other = BeautifulSoup(r.text, "html.parser").find("form", id="kc-select-try-another-way-form")
if other is not None:  # prove it by signing in to it, rather than by mail
    page = follow(s, s.post(other["action"], data={"tryAnotherWay": "on"}, allow_redirects=False))
    choice = next((li.form for li in BeautifulSoup(page.text, "html.parser").find_all("li")
                   if li.form is not None and "mail" not in li.get_text().lower()), None)
    if choice is not None:
        r = follow(s, s.post(choice["action"], allow_redirects=False,
                             data={"authenticationExecution": choice.find("input")["value"]}))
if page_kind(r) == "password":
    check(links(proven) == [], "nothing is linked before the proof")
    r = submit(s, r, {"password": "correct-horse-battery"})
    check(done(r) and links(proven) == [as_google], f"proven by its password, the account is linked: {page_kind(r)}")
else:
    check("email" in proof.lower() and links(proven) == [], f"proof is asked for by mail: {proof[:200]}")
    r = follow(s, s.get(mail_link(proven), allow_redirects=False))
    check(done(r) and links(proven) == [as_google], f"proven by the mailed link, the account is linked: {page_kind(r)}")

# an account someone registered with the address and never confirmed: never linked (the pre-registration takeover)
squatted = f"squatted-{RUN}@home-{RUN}.test"
A.post(f"{KCR}/users", json={"username": squatted, "email": squatted, "emailVerified": False, "enabled": True,
       "requiredActions": ["VERIFY_EMAIL"], "credentials": [{"type": "password", "value": "mallory-knows-this",
                                                              "temporary": False}]}).raise_for_status()
kc_user(social_realm, squatted, "idp-password-123")
s, r = first_login(as_google, squatted)
check(not done(r) and "never confirmed" in text(r) and "Forgot password" in text(r),
      f"an unconfirmed account with the address is refused, with what to do: {text(r)[:300]}")
check(links(squatted) == [] and not account(squatted)["emailVerified"], "and it is not linked or confirmed")
A.put(f"{KCR}/users/{account(squatted)['id']}", json={"emailVerified": True, "requiredActions": []}).raise_for_status()
s, r = first_login(as_google, squatted)
check(not done(r) and "already exists" in text(r).lower(),
      f"once its address is confirmed, it may be linked after proof: {text(r)[:200]}")

# (a provider that gives no address is refused with social_no_email: unit tests only, as the throwaway realm that
# stands in for the provider asks its own users for an address before it answers)

# registration closed: only an invitation for exactly the address, or a usable sign-up code, makes an account
realm_rep = A.get(KCR).json()
A.put(KCR, json={"registrationAllowed": False}).raise_for_status()
try:
    stranger = social_address("stranger")
    s, r = first_login(as_google, stranger)
    check(not done(r) and "does not take new accounts" in text(r) and account(stranger) is None,
          f"registration closed: a new social account is refused: {text(r)[:200]}")
    guest = social_address("guest")
    sql(f"""INSERT INTO invitation (id, tenant_id, email, tenant_role, delivery, token_hash, expires_at, state, version)
        VALUES (gen_random_uuid(), '{tid}', '{guest.upper()}', 'member', 'link', sha256('{guest}'::bytea),
        now() + interval '1 day', 'pending', nextval('matura_version_seq'))""")
    s, r = first_login(as_google, guest)
    check(done(r) and account(guest) is not None, f"an invited address may make one: {page_kind(r)} {text(r)[:200]}")
    # a sign-up link of an organisation of its own (a person who needs no second factor makes it)
    linker = f"linker-{RUN}@home-{RUN}.test"
    kc_user("matura", linker, "correct-horse-battery")
    L = sess()
    L.headers["Authorization"] = "Bearer " + console_token(linker)
    org = L.post(f"{MD}/v1/tenants", json={"slug": f"demo-{RUN}", "name": "Demo"})
    check(org.status_code == 201, f"an organisation for the sign-up link: {org.status_code} {org.text[:200]}")
    made = L.post(f"{MD}/v1/tenants/{org.json()['id']}/signup-links", json={"label": "first login"})
    check(made.status_code == 201, f"a sign-up link: {made.status_code} {made.text[:200]}")
    code = urllib.parse.parse_qs(urllib.parse.urlparse(made.json()["url"]).query)["code"][0]
    demo = social_address("demo")
    s, r = first_login(as_google, demo, {"matura_signup": "no-such-code"})
    check(not done(r) and account(demo) is None, f"a dead sign-up code does not: {text(r)[:200]}")
    s, r = first_login(as_google, demo, {"matura_signup": code})
    check(done(r) and account(demo) is not None,
          f"the request's sign-up code reaches maturad and makes the account: {page_kind(r)} {text(r)[:200]}")
finally:
    A.put(KCR, json={"registrationAllowed": realm_rep["registrationAllowed"]}).raise_for_status()

# --- linking Google and GitHub from a signed-in account (plan of 2026-11-30, portals and linking, §3) ---------------
# The same requests as the portal's "Sign-in methods": kc_action=idp_link:<alias> with max_age, then maturad's
# /v1/me/identities. Stand-ins of the throwaway social realm take the names google and github. Being of another kind
# than maturad makes them, maturad reports them as not on; listing, recording and disconnecting work as for real ones.
# Keycloak asks "Do you want to link your account with …?" before it goes to the provider.
SECOND = "idp-password-123"


def action_status(r):
    q = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers.get("Location", "")).query)
    return q.get("kc_action_status", [None])[0]


def access_token(s, r):
    """Exchanges the code the sign-in ended with and returns the access token."""
    code = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers["Location"]).query)["code"][0]
    return sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "grant_type": "authorization_code", "client_id": "matura-console", "code": code,
        "redirect_uri": REDIRECT, "code_verifier": s.verifier}).json()["access_token"]


def mine(token, method="GET", path=""):
    return requests.request(method, f"{MD}/v1/me/identities{path}", headers={"Authorization": "Bearer " + token})


def account_id(realm, address):
    return A.get(f"{KC}/admin/realms/{realm}/users", params={"email": address, "exact": "true"}).json()[0]["id"]


def ask_link(s, alias, max_age="300"):
    return start(s, {"kc_action": "idp_link:" + alias, "max_age": max_age})


def link(s, alias, user):
    """From Keycloak's confirmation through the provider's sign-in, to where that ends."""
    r = ask_link(s, alias)
    r = submit(s, r, {"continue": ""})
    if page_kind(r) == "password":
        r = password(s, r, user, SECOND)
    if page_kind(r) == "profile":
        r = submit(s, r, {})
    return r


def recorded(user_id, action):
    return int(sql(f"SELECT count(*) FROM audit_event WHERE tenant_id IS NULL "
                   f"AND action = 'account.identity.{action}' AND target = 'users/{user_id}/identities/google'"))


def mailed(to, subject):
    for _ in range(60):
        found = requests.get(f"{MAIL}/api/v1/search", params={"query": f'to:{to} subject:"{subject}"'}).json()
        if found.get("messages"):
            return True
        time.sleep(1)
    return False


taken = [n for n in ("google", "github") if A.get(f"{KCR}/identity-provider/instances/{n}").status_code != 404]
if taken:
    print(f"SKIP linking: the realm has the providers {taken}, which this script does not replace")
else:
    try:
        for name in ("google", "github"):
            A.post(f"{KCR}/identity-provider/instances", json={
                "alias": name, "providerId": "oidc", "enabled": True, "trustEmail": name == "google",
                "firstBrokerLoginFlowAlias": FIRST_LOGIN, "postBrokerLoginFlowAlias": "matura post broker login",
                "config": {"clientId": "matura", "clientSecret": "social-secret", "authorizationUrl": base + "/auth",
                           "tokenUrl": base + "/token", "defaultScope": "openid email profile", "syncMode": "IMPORT",
                           "clientAuthMethod": "client_secret_post"}}).raise_for_status()
        person, other = f"linking-{RUN}@home-{RUN}.test", f"linking2-{RUN}@home-{RUN}.test"
        person_id = kc_user("matura", person, "correct-horse-battery")
        kc_user("matura", other, "correct-horse-battery")
        theirs = social_address("theirs")  # their account at the provider, of another address
        s = sess()
        r = password(s, start(s), person)
        check(done(r), f"the person signs in with a password: {page_kind(r)}")
        time.sleep(2)
        r = ask_link(s, "google", max_age="1")
        check(page_kind(r) == "password" and "re-authenticate" in text(r).lower(),
              f"a session older than max_age signs in again before linking: {text(r)[:200]}")
        r = ask_link(s, "google")
        check(not done(r) and "link your account" in text(r).lower(), f"linking is confirmed first: {text(r)[:200]}")
        r = submit(s, r, {"cancel-aia": "true"})
        check(done(r) and action_status(r) == "cancelled" and links(person) == [],
              f"cancelling comes back with kc_action_status=cancelled and links nothing: {action_status(r)}")
        r = link(s, "google", theirs)
        check(done(r) and action_status(r) == "success" and links(person) == ["google"],
              f"linked from a signed-in account: {page_kind(r)} {action_status(r)} {text(r)[:200]}")
        token = access_token(s, r)
        got = mine(token, "POST", ":sync")
        google = next((p for p in got.json().get("providers", []) if p["alias"] == "google"), {})
        check(got.status_code == 200 and google.get("linked") and google.get("username") == theirs
              and google.get("can_unlink"), f"maturad lists the link: {got.status_code} {got.text[:300]}")
        check(recorded(person_id, "linked") == 1, "and records it in the audit log")
        check(mailed(person, "Google was connected"), "and mails the person")

        s2 = sess()
        r = start(s2, {"kc_idp_hint": "google"})
        r = password(s2, r, theirs, SECOND)
        check(done(r) and claims(s2, r).get("sub") == person_id,
              f"signing in with the provider reaches the same account: {page_kind(r)} {text(r)[:200]}")

        s3 = sess()
        password(s3, start(s3), other)
        r = link(s3, "google", theirs)
        check(not done(r) and "already linked to another user" in text(r) and links(other) == [],
              f"an identity linked elsewhere is refused on Keycloak's page: {text(r)[:300]}")
        back = BeautifulSoup(r.text, "html.parser").find("a", id="backToApplication")
        check(back is not None and back["href"].endswith("/portal/account"),
              f"which offers the way back to the account page: {back}")

        r = mine(direct_grant(person)["access_token"], "DELETE", "/google")  # a token without a recent sign-in
        check(r.status_code == 401 and r.json()["type"] == "urn:matura:problem:insufficient-user-authentication"
              and r.json()["max_age"] == 300 and links(person) == ["google"],
              f"disconnecting wants a recent sign-in: {r.status_code} {r.text[:300]}")
        r = start(s, {"max_age": "300"})  # as the portal signs in again; this session is recent enough
        token = access_token(s, r)
        r = mine(token, "DELETE", "/google")
        check(r.status_code == 204 and links(person) == [], f"disconnected: {r.status_code} {r.text[:300]}")
        check(recorded(person_id, "unlinked") == 1, "the disconnect is in the audit log")
        check(mailed(person, "Google was disconnected"), "and mailed")

        # a link made elsewhere (here by the administrator; Keycloak's account page does the same) is seen later
        A.post(f"{KCR}/users/{person_id}/federated-identity/google", json={
            "identityProvider": "google", "userId": account_id(social_realm, theirs), "userName": theirs
        }).raise_for_status()
        mine(token).raise_for_status()
        check(recorded(person_id, "linked") == 2, "a link made elsewhere is recorded when it is next seen")

        # the last way in is kept
        for c in A.get(f"{KCR}/users/{person_id}/credentials").json():
            A.delete(f"{KCR}/users/{person_id}/credentials/{c['id']}").raise_for_status()
        s4 = sess()
        r = password(s4, start(s4, {"kc_idp_hint": "google"}), theirs, SECOND)
        token = access_token(s4, r)
        got = mine(token).json()
        google = next(p for p in got["providers"] if p["alias"] == "google")
        check(not got["password"] and not google["can_unlink"] and google.get("reason") == "last-sign-in-method",
              f"the only way in is marked as such: {got}")
        r = mine(token, "DELETE", "/google")
        check(r.status_code == 409 and r.json()["type"] == "urn:matura:problem:last-sign-in-method" and links(person) == ["google"],
              f"and is not disconnected: {r.status_code} {r.text[:300]}")
        r = start(s4, {"kc_action": "UPDATE_PASSWORD"})
        if page_kind(r) == "password":
            r = password(s4, r, theirs, SECOND)
        r = submit(s4, r, {"password-new": "another-correct-horse", "password-confirm": "another-correct-horse"})
        check(done(r) and action_status(r) == "success", f"a password is set from the account: {page_kind(r)}")
        r = mine(access_token(s4, r), "DELETE", "/google")
        check(r.status_code == 204 and links(person) == [], f"after which it disconnects: {r.status_code} {r.text[:300]}")
    finally:
        for name in ("google", "github"):
            A.delete(f"{KCR}/identity-provider/instances/{name}")

# --- SSO only, with break-glass -----------------------------------------------------------------------------------
member = f"member-{RUN}@{DOMAIN}"
member_id = kc_user("matura", member, "correct-horse-battery")
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{member_id}', '{member}', true, 'active', nextval('matura_version_seq'));
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{member_id}', 'admin', 'active', nextval('matura_version_seq'));
DELETE FROM security_policy WHERE tenant_id = '{tid}'""")
boss = f"boss-{RUN}@{DOMAIN}"  # an owner: the break-glass account
boss_id = kc_user("matura", boss, "correct-horse-battery")
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{boss_id}', '{boss}', true, 'active', nextval('matura_version_seq'));
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{boss_id}', 'owner', 'active', nextval('matura_version_seq'))""")
owner_token = direct_grant(owner_email)
check("access_token" in owner_token, "before SSO-only the password grant works")
M.headers["Authorization"] = "Bearer " + owner_token["access_token"]

s = sess()
check(done(password(s, start(s), member)), "before SSO-only a domain user signs in with a password")
r = M.request("PATCH", f"{MD}/v1/tenants/{tid}/sso", json={"sso_only": True})
check(r.status_code == 200 and r.json()["sso_only"] is True, f"require SSO: {r.status_code} {r.text[:300]}")

s = sess()
r = password(s, start(s), member)
check(not done(r) and "requires single sign-on" in text(r), f"SSO-only refuses a domain user's password: {text(r)[:200]}")
r = start(s)
check(not done(r), "and leaves no session behind")
grant = direct_grant(member)
check("access_token" not in grant and "single sign-on" in grant.get("error_description", ""),
      f"SSO-only refuses the password grant: {grant}")
s = sess()
r = password(s, start(s), late)
check(page_kind(r) == "otp", f"a user outside the domains still uses a password: {page_kind(r)}")

# break-glass: the owner's password still works, with a second factor
s = sess()
r = password(s, start(s), boss)
check(page_kind(r) == "enrol-totp", f"break-glass requires a second factor: {page_kind(r)} {text(r)[:200]}")
boss_secret, r = enrol_totp(s, r)
check(page_kind(r) == "recovery-setup", f"the break-glass account saves recovery codes: {page_kind(r)}")
_, r = save_recovery_codes(s, r)
check(acr(s, r) == "2", "break-glass signs in with acr 2")
uses = sql(f"SELECT count(*) FROM audit_event WHERE tenant_id = '{tid}' AND action = 'sso.break_glass'")
check(uses == "1", f"break-glass use is audited: {uses}")
time.sleep(31 - time.time() % 30)
grant = direct_grant(boss, totp=totp(boss_secret))
check("access_token" not in grant and "single sign-on" in grant.get("error_description", ""),
      f"break-glass is not for the password grant, even with the code: {grant}")

# sign-up
for address, allowed in ((f"joiner-{RUN}@{DOMAIN}", False), (f"joiner-{RUN}@home-{RUN}.test", True)):
    s = sess()
    page = start(s)
    link = BeautifulSoup(page.text, "html.parser").find("a", href=re.compile("login-actions/registration"))
    page = follow(s, s.get(requests.compat.urljoin(KC, link["href"]), allow_redirects=False))
    r = submit(s, page, {"email": address, "firstName": "Jo", "lastName": "Iner", "password": "correct-horse-battery",
                         "password-confirm": "correct-horse-battery"})
    made = A.get(f"{KC}/admin/realms/matura/users", params={"email": address, "exact": "true"}).json()
    if allowed:
        check(len(made) == 1, f"sign-up outside the domains works: {text(r)[:200]}")
    else:
        check(made == [] and "requires single sign-on" in text(r), f"SSO-only refuses sign-up: {text(r)[:300]}")


# forgotten password
def forgot(user):
    s = sess()
    page = start(s)
    link = BeautifulSoup(page.text, "html.parser").find("a", href=re.compile("login-actions/reset-credentials"))
    page = follow(s, s.get(requests.compat.urljoin(KC, link["href"]), allow_redirects=False))
    submit(s, page, {"username": user})
    r = follow(s, s.get(mail_link(user), allow_redirects=False))
    return s, r


s, r = forgot(member)
check(page_kind(r) not in ("new-password", "done") and "requires single sign-on" in text(r),
      f"SSO-only refuses a forgotten-password link: {page_kind(r)} {text(r)[:200]}")
s, r = forgot(boss)
check(page_kind(r) == "otp", f"the break-glass reset asks for the second factor first: {page_kind(r)} {text(r)[:200]}")
if page_kind(r) == "otp":
    r = enter_otp(s, r, boss_secret)
    check(page_kind(r) == "new-password", f"then for the new password: {page_kind(r)} {text(r)[:200]}")
    r = submit(s, r, {"password-new": "another-horse-battery", "password-confirm": "another-horse-battery"})
    check(acr(s, r) == "2", f"the break-glass reset signs in with acr 2: {page_kind(r)} {text(r)[:200]}")
    r = start(s, {"acr_values": "2"})
    check(done(r), f"and a step-up needs nothing more: {page_kind(r)}")
s, r = forgot(late)
check(page_kind(r) == "otp", f"any user with a second factor gives it before a new password: {page_kind(r)}")
forced = f"forced-{RUN}@{DOMAIN}"
forced_id = kc_user("matura", forced, "correct-horse-battery")
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{forced_id}', '{forced}', true, 'active', nextval('matura_version_seq'));
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{forced_id}', 'owner', 'active', nextval('matura_version_seq'))""")
s, r = forgot(forced)  # a break-glass account that has no second factor yet enrols one on the way
if page_kind(r) == "new-password":
    r = submit(s, r, {"password-new": "another-horse-battery", "password-confirm": "another-horse-battery"})
check(page_kind(r) == "enrol-totp", f"a reset enrols a required second factor before signing in: {page_kind(r)} {text(r)[:200]}")
check(not done(start(s)), "and gives no session until it is enrolled")

# nor does a link to set the password, as user import sends
r = A.put(f"{KC}/admin/realms/matura/users/{member_id}/execute-actions-email", json=["UPDATE_PASSWORD"],
          params={"client_id": "matura-console", "redirect_uri": REDIRECT})
check(r.status_code == 204, f"send a set-password link: {r.status_code} {r.text[:200]}")
s = sess()
page = follow(s, s.get(mail_link(member), allow_redirects=False))
for _ in range(3):  # "click here to proceed", then the new password
    if page_kind(page) == "new-password":
        page = submit(s, page, {"password-new": "another-horse-battery", "password-confirm": "another-horse-battery"})
        break
    link = BeautifulSoup(page.text, "html.parser").find("a", href=re.compile("action-token"))
    if link is None:
        break
    page = follow(s, s.get(requests.compat.urljoin(KC, link["href"]), allow_redirects=False))
check(not done(page), f"the link's page: {page_kind(page)} {text(page)[:200]}")
r = start(s)
check(not done(r), f"setting a password through the link does not sign a domain user in: {page_kind(r)}")

# an existing social account cannot get around it
social_member = f"socialite-{RUN}@{DOMAIN}"
kc_user(social_realm, social_member, "idp-password-123")
s, r = social_login(social_member)
check(not done(r) and "requires single sign-on" in text(r), f"SSO-only refuses social sign-in: {text(r)[:200]}")
newcomer_sso = f"newsocial-{RUN}@{DOMAIN}"
kc_user(social_realm, newcomer_sso, "idp-password-123")
s, r = first_login(as_google, newcomer_sso)
check(not done(r) and "single sign-on" in text(r) and account(newcomer_sso) is None,
      f"SSO-only refuses a first social sign-in before any account is made: {text(r)[:200]}")

# the tenant's identity provider is the way in
kc_user(idp_realm, f"sam-{RUN}@{DOMAIN}", "idp-password-123")
s, r = sso_login(f"sam-{RUN}@{DOMAIN}")
check(done(r), f"SSO sign-in works with SSO-only: {text(r)[:200] if not done(r) else ''}")
check(acr(s, r) == "1", "SSO sign-in has acr 1 (the identity provider's MFA is not Keycloak's to report)")
asking = sess()
r = start(asking, {"kc_idp_hint": alias, "claims": json.dumps({"id_token": {"acr": {"essential": True, "values": ["2"]}}})})
if page_kind(r) == "password":
    r = password(asking, r, f"sam-{RUN}@{DOMAIN}", "idp-password-123")
check(not done(r) or acr(asking, r) != "1", f"a request that insists on acr 2 is not answered with acr 1 as if met: {page_kind(r)}")
r = start(s)
check(done(r), f"an SSO session signs in to the next request without a prompt: {page_kind(r)}")
r = start(s, {"acr_values": "2"})
check(page_kind(r) == "enrol-totp", f"step-up from an SSO session asks for a factor, not a password: {page_kind(r)}")
if page_kind(r) == "enrol-totp":
    _, r = enrol_totp(s, r)
    _, r = save_recovery_codes(s, r)
    check(acr(s, r) == "2", "step-up from an SSO session reaches acr 2")

r = M.request("PATCH", f"{MD}/v1/tenants/{tid}/sso", json={"sso_only": False})
check(r.status_code == 200 and r.json()["sso_only"] is False, f"stop requiring SSO: {r.status_code} {r.text[:200]}")
s = sess()
check(done(password(s, start(s), member, "another-horse-battery")), "then domain users sign in with a password again")

# --- installation operators need a second factor (plan 23, D4) ------------------------------------------------------
KCM = f"{KC}/admin/realms/matura"
OP_ROLE = A.get(f"{KCM}/roles/matura-operator").json()


def operator_user(address, uid=None):
    """An account holding the operator role."""
    uid = uid or kc_user("matura", address, "correct-horse-battery")
    A.post(f"{KCM}/users/{uid}/role-mappings/realm", json=[OP_ROLE]).raise_for_status()
    return uid


def admin_api(t):
    b = sess()
    b.headers["Authorization"] = "Bearer " + t["access_token"]
    return b.get(f"{MD}/admin/v1/stats").status_code


def admin_refusal(t):
    """The problem /admin/v1 refuses the token with, "" when it does not."""
    b = sess()
    b.headers["Authorization"] = "Bearer " + t["access_token"]
    r = b.get(f"{MD}/admin/v1/stats")
    return "" if r.status_code == 200 else r.json()["type"].removeprefix("urn:matura:problem:")


def jwt_claims(t):
    payload = t["access_token"].split(".")[1]
    return json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))


def code_tokens(s, r):
    """The tokens of the code a sign-in ended with."""
    code = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers["Location"]).query)["code"][0]
    return sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "grant_type": "authorization_code", "client_id": "matura-console", "code": code,
        "redirect_uri": REDIRECT, "code_verifier": s.verifier}).json()


def refreshed(t):
    return sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "grant_type": "refresh_token", "client_id": "matura-console", "refresh_token": t["refresh_token"]}).json()


op = f"operator-{RUN}@home-{RUN}.test"
operator_user(op)
grant = direct_grant(op)
check("access_token" not in grant and "second factor" in grant.get("error_description", ""),
      f"an operator without a second factor gets no password grant, and is told why: {grant}")
s = sess()
r = password(s, start(s), op)
check(page_kind(r) == "enrol-totp", f"an operator's sign-in stops to enrol a second factor: {page_kind(r)}")
if page_kind(r) == "enrol-totp":
    leaver = sess()  # who leaves the enrolment page has no session
    password(leaver, start(leaver), op)
    check(not done(start(leaver)), "and there is no session until then")
    op_secret, r = enrol_totp(s, r)
    _, r = save_recovery_codes(s, r)
    check(acr(s, r) == "2", "once enrolled the operator is signed in with acr 2")
    grant = direct_grant(op)
    check("access_token" not in grant, f"no password grant without the one-time code: {grant}")
    time.sleep(31 - time.time() % 30)
    grant = direct_grant(op, totp=totp(op_secret))
    check("access_token" in grant and admin_api(grant) == 200, f"with it the grant works on /admin/v1: {str(grant)[:200]}")
    # maturad asks the token for the factor (plan 23, F2): a grant that checked a code says acr 2, refreshed too
    check(jwt_claims(grant)["acr"] == "2", f"a password grant with a one-time code has acr 2: {jwt_claims(grant)['acr']}")
    again = refreshed(grant)
    check(jwt_claims(again)["acr"] == "2" and admin_api(again) == 200, "and so has its refresh")
    s = sess()
    r = password(s, start(s), op)
    check(page_kind(r) == "otp", f"the operator's next sign-in asks for the code: {page_kind(r)}")
    s, r = forgot(op)
    check(page_kind(r) == "otp", f"an operator gives the code before a new password: {page_kind(r)}")

social_op = f"socialop-{RUN}@home-{RUN}.test"
kc_user(social_realm, social_op, "idp-password-123")
s, r = social_login(social_op)  # the first sign-in makes the account; the role comes after
social_account = A.get(f"{KCM}/users", params={"email": social_op, "exact": "true"}).json()
if social_account:
    operator_user(social_op, social_account[0]["id"])
    s, r = social_login(social_op)
    check(page_kind(r) == "enrol-totp", f"a social sign-in asks an operator to enrol: {page_kind(r)}")
else:
    check(False, f"the social sign-in made an account: {text(r)[:200]}")

# matura login: the operator signs in from the command line, in a browser that this script plays
CLI = os.environ.get("MATURA_E2E_CLI")
if not CLI:
    print("SKIP matura login: MATURA_E2E_CLI is not set")
else:
    cli_home = tempfile.mkdtemp(prefix="matura-cli-")
    cli_env = {"PATH": os.environ["PATH"], "HOME": cli_home, "XDG_CONFIG_HOME": cli_home, "MATURA_URL": MD}
    printed = []  # everything the command said, to look for secrets in

    def matura(*args):
        p = subprocess.run([CLI, *args], env=cli_env, capture_output=True, text=True, timeout=120)
        printed.append(p.stdout + p.stderr)
        return p

    def kept_sign_in():
        folder = os.path.join(cli_home, "matura")
        files = os.listdir(folder) if os.path.isdir(folder) else []
        return [os.path.join(folder, f) for f in files]

    def cli_auth(**change):
        """The first answer to an authorisation request of matura-cli's."""
        params = {"client_id": "matura-cli", "redirect_uri": "http://127.0.0.1:49152/callback", "scope": "openid",
                  "response_type": "code", "code_challenge": "47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU",
                  "code_challenge_method": "S256", "state": "x", **change}
        return sess().get(f"{KC}/realms/matura/protocol/openid-connect/auth?" + requests.compat.urlencode(
            {k: v for k, v in params.items() if v is not None}), allow_redirects=False)

    p = subprocess.Popen([CLI, "login", "--no-browser", "--timeout", "3m"], env=cli_env, stdout=subprocess.PIPE,
                         stderr=subprocess.PIPE, text=True)
    said, address = "", None
    for line in p.stderr:
        said += line
        address = re.search(r"https?://\S+/auth\?\S+", line)
        if address:
            break
    s = sess()
    r = None
    if address:
        r = password(s, follow(s, s.get(address.group(0), allow_redirects=False)), op)
        check(page_kind(r) == "otp", f"matura login asks the operator for the code: {page_kind(r)}")
        r = enter_otp(s, r, op_secret)  # ends on the page the command itself serves
    else:
        p.kill()
    out, err = p.communicate(timeout=60)
    printed.append(said + out + err)
    check(p.returncode == 0 and f"as {op}" in out, f"matura login: {p.returncode} {out[-300:]} {err[-500:]}")
    check(r is not None and r.status_code == 200 and "Go back to the terminal" in r.text, "the browser is told so")
    files = kept_sign_in()
    check(len(files) == 1 and os.stat(files[0]).st_mode & 0o777 == 0o600,
          f"the sign-in is kept for its owner only: {[(f, oct(os.stat(f).st_mode)) for f in files]}")
    if p.returncode == 0 and len(files) == 1:
        first = json.load(open(files[0]))
        c = jwt_claims(first)
        check(c["azp"] == "matura-cli" and "matura-api" in str(c["aud"]) and c["acr"] == "2" and c.get("sid"),
              f"its token is for maturad, with a second factor: {({k: c.get(k) for k in ('azp', 'aud', 'acr', 'scope')})}")
        done_ = matura("doctor", "--json")
        lines = json.loads(done_.stdout)["checks"]
        check(done_.returncode == 0 and not [x for x in lines if x["status"] in ("fail", "skipped")],
              f"matura doctor finds nothing wrong: {lines}")
        done_ = matura("check", "--json")
        check(done_.returncode == 0 and "controls" in json.loads(done_.stdout), f"matura check: {done_.stderr[:300]}")

        with open(files[0], "w") as f:  # about to expire
            json.dump({**first, "expires_at": "2020-01-01T00:00:00Z"}, f)
        done_ = matura("check", "--json")
        second = json.load(open(files[0]))
        check(done_.returncode == 0 and second["access_token"] != first["access_token"]
              and second["refresh_token"] != first["refresh_token"] and jwt_claims(second)["acr"] == "2"
              and os.stat(files[0]).st_mode & 0o777 == 0o600, f"the sign-in is renewed: {done_.returncode} {done_.stderr[:300]}")

        job = os.path.join(cli_home, "job-token")
        done_ = matura("token", "create", "--name", f"e2e-{RUN}", "--scope", "readiness:read", "--token-file", job)
        token_ = open(job).read().strip() if done_.returncode == 0 else ""
        made_ = re.search(r"[0-9a-f-]{36}", done_.stdout)
        b = sess()
        b.headers["Authorization"] = "Bearer " + token_
        check(token_.startswith("mop_") and b.get(f"{MD}/admin/v1/stats").status_code == 200,
              f"matura token create: {done_.returncode} {done_.stderr[:300]}")
        if made_:
            check(f"e2e-{RUN}" in matura("token", "list").stdout and matura("token", "revoke", made_.group(0)).returncode == 0
                  and b.get(f"{MD}/admin/v1/stats").status_code == 401, "and list and revoke")

        for _ in range(30):  # Keycloak reports sign-ins from a queue
            recorded = sql("SELECT count(*) FROM audit_event WHERE action = 'user.signed_in' "
                           f"AND data->>'client_id' = 'matura-cli' AND actor_id = '{c['sub']}'")
            if recorded != "0":
                break
            time.sleep(1)
        check(recorded != "0", "the sign-in is in the audit log")

        check(done(start(s)), "the same browser is signed in to the portal")
        done_ = matura("logout")
        check(done_.returncode == 0 and not kept_sign_in(), f"matura logout: {done_.returncode} {done_.stderr[:300]}")
        over = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
            "grant_type": "refresh_token", "client_id": "matura-cli", "refresh_token": second["refresh_token"]}).json()
        check(over.get("error") == "invalid_grant", f"the refresh token works no more: {over.get('error')}")
        check(done(start(s)), "and the portal in the browser stays signed in")
        check(matura("check").returncode == 2, "matura check has no sign-in left")
        everything = "\n".join(printed)
        check(not [x for x in (first["access_token"], first["refresh_token"], second["access_token"], second["refresh_token"],
                              token_) if x and x in everything] and not re.search(r"[?&]code=", everything),
              "no token and no code was printed")
    shutil.rmtree(cli_home)

    # what its client may not do
    for what, grant_ in {"a password": {"grant_type": "password", "username": op, "password": "correct-horse-battery",
                                        "totp": totp(op_secret)},
                         "a client's own token": {"grant_type": "client_credentials"}}.items():
        got = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token",
                          data={"client_id": "matura-cli", "scope": "openid", **grant_}).json()
        check("access_token" not in got and got.get("error"), f"matura-cli gets no token for {what}: {got.get('error')}")
    for what, change in {"no PKCE": {"code_challenge": None, "code_challenge_method": None},
                         "plain PKCE": {"code_challenge_method": "plain"}, "the implicit flow": {"response_type": "token"},
                         "offline access": {"scope": "openid offline_access"}}.items():
        r = cli_auth(**change)
        to = r.headers.get("Location", "")
        check(r.status_code in (302, 303) and to.startswith("http://127.0.0.1:49152/callback") and "error=" in to,
              f"matura-cli is refused {what}: {r.status_code} {to[:200]}")
    for redirect in ("http://localhost:49152/callback", "https://127.0.0.1/callback", "https://evil.example.test/callback",
                     "http://127.0.0.1.evil.example.test/callback"):
        r = cli_auth(redirect_uri=redirect)
        check(r.status_code == 400, f"matura-cli does not go back to {redirect}: {r.status_code}")

# through an organisation's identity provider: the operator gives Matura's factor as well
sso_op = f"ssoop-{RUN}@{DOMAIN}"
kc_user(idp_realm, sso_op, "idp-password-123")
s, r = sso_login(sso_op)
check(done(r), f"before holding the role, SSO signs in without a second factor: {page_kind(r)}")
sso_uid = A.get(f"{KCM}/users", params={"email": sso_op, "exact": "true"}).json()[0]["id"]
operator_user(sso_op, sso_uid)
s, r = sso_login(sso_op)
check(page_kind(r) == "enrol-totp", f"an operator's SSO sign-in stops to enrol: {page_kind(r)} {text(r)[:200]}")
if page_kind(r) == "enrol-totp":
    leaver, _ = sso_login(sso_op)
    check(not done(start(leaver)), "and gives no session until then")
    sso_secret, r = enrol_totp(s, r)
    if page_kind(r) == "recovery-setup":
        _, r = save_recovery_codes(s, r)
    check(done(r), f"then the SSO sign-in finishes: {page_kind(r)} {text(r)[:200]}")
    s, r = sso_login(sso_op)
    check(page_kind(r) == "otp", f"the next SSO sign-in asks for the code: {page_kind(r)}")
    if page_kind(r) == "otp":
        r = enter_otp(s, r, sso_secret)
        check(done(r), f"and finishes with it: {page_kind(r)}")
        # Keycloak says acr 1 for a sign-in through an identity provider: maturad asks for a step-up
        t = code_tokens(s, r)
        check(jwt_claims(t)["acr"] == "1" and admin_refusal(t) == "operator-second-factor-required",
              f"an operator's SSO token is asked for a second factor: {jwt_claims(t)['acr']} {admin_refusal(t)!r}")
        r = start(s, {"acr_values": "2"})
        check(page_kind(r) == "otp", f"the step-up asks for the code: {page_kind(r)}")
        if page_kind(r) == "otp":
            r = enter_otp(s, r, sso_secret)
            t = code_tokens(s, r)
            check(jwt_claims(t)["acr"] == "2" and admin_api(t) == 200 and admin_api(refreshed(t)) == 200,
                  f"stepped up, the operator is let in: {jwt_claims(t)['acr']} {admin_refusal(t)!r}")

# a role given after the sign-in: the open session is refused until it steps up
late_op = f"lateop-{RUN}@home-{RUN}.test"
late_uid = kc_user("matura", late_op, "correct-horse-battery")
s = sess()
t = code_tokens(s, password(s, start(s), late_op))
operator_user(late_op, late_uid)
t = refreshed(t)
check(admin_refusal(t) == "operator-second-factor-required", f"a session older than the role: {admin_refusal(t)!r}")
r = start(s, {"acr_values": "2"})
check(page_kind(r) == "enrol-totp", f"its step-up sets up a factor: {page_kind(r)}")
if page_kind(r) == "enrol-totp":
    _, r = enrol_totp(s, r)
    _, r = save_recovery_codes(s, r)
    check(admin_api(code_tokens(s, r)) == 200, "and then it is the operator's")

# a client's service account holding the role is no operator (plan 23, F1), however its client is set up
for label, attributes in (("plain", {}), ("with sessions", {"client_credentials.use_refresh_token": "true"})):
    cid = f"svc-op-{RUN}-{len(attributes)}"
    A.post(f"{KCM}/clients", json={"clientId": cid, "enabled": True, "publicClient": False, "secret": "svc-secret",
           "serviceAccountsEnabled": True, "standardFlowEnabled": False,
           "attributes": {"standard.token.exchange.enabled": "true", **attributes},
           "protocolMappers": [{"name": f"audience {a}", "protocol": "openid-connect",
                                "protocolMapper": "oidc-audience-mapper",
                                "config": {"included.client.audience": a, "access.token.claim": "true"}}
                               for a in ("matura-api", cid)]}).raise_for_status()
    uuid_ = A.get(f"{KCM}/clients", params={"clientId": cid}).json()[0]["id"]
    operator_user(cid, A.get(f"{KCM}/clients/{uuid_}/service-account-user").json()["id"])
    asked = {"client_id": cid, "client_secret": "svc-secret"}
    t = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token",
                    data={"grant_type": "client_credentials", **asked}).json()
    exchanged = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "grant_type": "urn:ietf:params:oauth:grant-type:token-exchange", "subject_token": t["access_token"],
        "subject_token_type": "urn:ietf:params:oauth:token-type:access_token", **asked}).json()
    for kind, got in (("client credentials", t), ("exchanged", exchanged)):
        refusal = admin_refusal(got) if "access_token" in got else str(got)
        check(refusal == "operator-service-account", f"a service account ({label}, {kind}) is refused: {refusal!r}")
    A.delete(f"{KCM}/clients/{uuid_}")

# a realm imported before this: nothing is asked until the script has changed it
for flow in A.get(f"{KCM}/authentication/flows").json():
    base = f"{KCM}/authentication/flows/{urllib.parse.quote(flow['alias'])}/executions"
    for e in A.get(base).json():
        if e.get("providerId") == "matura-sign-in-policy" and e.get("authenticationConfig"):
            config = A.get(f"{KCM}/authentication/config/{e['authenticationConfig']}").json()
            if config["config"].pop("second_factor_role", None):
                A.put(f"{KCM}/authentication/config/{config['id']}", json=config).raise_for_status()
sso_flow = f"{KCM}/authentication/flows/{urllib.parse.quote('matura sso post login')}/executions"
for e in A.get(sso_flow).json():
    if e.get("displayName") == "matura sso operator":
        A.delete(f"{KCM}/authentication/executions/{e['id']}").raise_for_status()
old = f"oldop-{RUN}@home-{RUN}.test"
operator_user(old)
s = sess()
check(done(password(s, start(s), old)), "an earlier realm asks an operator for nothing")
grant = direct_grant(old)
check("access_token" in grant, "and gives a password grant")
check(admin_refusal(grant) == "operator-second-factor-required",
      "which maturad refuses where it asks for a second factor (a new installation)")


def existing_realm(*args):
    script = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "keycloak",
                          "require_operator_second_factor.py")
    done_ = subprocess.run([sys.executable, "-I", script, "--url", KC, *args], capture_output=True, text=True,
                           env={**os.environ, "KC_ADMIN_USER": "admin", "KC_ADMIN_PASSWORD": "admin"})
    check(done_.returncode == 0, f"require_operator_second_factor.py {' '.join(args)}: {done_.stderr[:500]}")
    return done_.stdout


out = existing_realm()
check(f"{old}: NO SECOND FACTOR" in out and "Nothing was changed" in out, f"the script says who is affected: {out}")
check("access_token" in direct_grant(old), "and without --apply changes nothing")
existing_realm("--apply")
out = existing_realm("--apply")
check("already requires" in out, f"run again it has nothing to do: {out}")
check("access_token" not in direct_grant(old), "afterwards no password grant without a second factor")
s = sess()
r = password(s, start(s), old)
check(page_kind(r) == "enrol-totp", f"and the browser sign-in enrols one: {page_kind(r)}")
s, r = sso_login(sso_op)
check(page_kind(r) == "otp", f"through SSO too: {page_kind(r)} {text(r)[:200]}")
if page_kind(r) == "otp":
    r = enter_otp(s, r, sso_secret)
    check(done(r), f"the added sub-flow finishes the sign-in: {page_kind(r)} {text(r)[:200]}")

# the MFA policy holds for the password grant, which cannot enrol a factor
sql(f"INSERT INTO security_policy (tenant_id, require_mfa, version) VALUES ('{tid}', true, nextval('matura_version_seq'))")
grant = direct_grant(member, "another-horse-battery")
check("access_token" not in grant, f"MFA policy: no password grant without a one-time code: {grant}")

# --- a second factor the realm cannot give (review 2026-11-27, identity and access, finding 3) ----------------------
def required_action(alias, enabled):
    url = f"{KCM}/authentication/required-actions/{alias}"
    action = A.get(url).json()
    A.put(url, json={**action, "enabled": enabled}).raise_for_status()


def requirement(flow, match, value):
    """Sets a step's requirement and returns the one it had."""
    url = f"{KCM}/authentication/flows/{urllib.parse.quote(flow)}/executions"
    step = next(e for e in A.get(url).json() if match(e))
    A.put(url, json={**step, "requirement": value}).raise_for_status()
    return step["requirement"]


def refused(s, r, why, what):
    check(not done(r) and "needs a second factor" in text(r) and why in text(r) and "administrator" in text(r),
          f"{what} fails and says why: {page_kind(r)} {text(r)[:300]}")
    r = start(s)
    check(not done(r), f"{what}: no session is left behind")


def newcomer(kind, operator=False):
    address = f"{kind}-{RUN}@home-{RUN}.test"
    uid = kc_user("matura", address, "correct-horse-battery")
    if operator:
        operator_user(address, uid)
    return address, uid


strict, strict_id = newcomer("strict")
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{strict_id}', '{strict}', true, 'active', nextval('matura_version_seq'));
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{strict_id}', 'member', 'active', nextval('matura_version_seq'))""")
late_social = f"latesocial-{RUN}@home-{RUN}.test"
kc_user(social_realm, late_social, "idp-password-123")
social_login(late_social)  # makes the account; the role comes after
operator_user(late_social, A.get(f"{KCM}/users", params={"email": late_social, "exact": "true"}).json()[0]["id"])
late_sso = f"latesso-{RUN}@{DOMAIN}"
kc_user(idp_realm, late_sso, "idp-password-123")
sso_login(late_sso)
operator_user(late_sso, A.get(f"{KCM}/users", params={"email": late_sso, "exact": "true"}).json()[0]["id"])
early, _ = newcomer("early")  # signed in at level 1 before anything is wrong
early_s = sess()
check(done(password(early_s, start(early_s), early)), "a level-1 session")
try:
    required_action("CONFIGURE_TOTP", False)
    for what, address, extra in (
            ("a member of an organisation that requires a second factor", strict, None),
            ("a new operator", newcomer("newop", True)[0], None),
            ("a sign-in that asks for acr 2", newcomer("asks")[0], {"acr_values": "2"})):
        s = sess()
        refused(s, password(s, start(s, extra), address), "CONFIGURE_TOTP", what)
        creds = A.get(f"{KCM}/users", params={"email": address, "exact": "true"}).json()[0]["id"]
        creds = [c["type"] for c in A.get(f"{KCM}/users/{creds}/credentials").json()]
        check(creds == ["password"], f"{what} is not offered recovery codes first: {creds}")
    check("access_token" not in direct_grant(strict), "nor does the password grant give them a token")
    s = sess()
    check(acr(s, password(s, start(s), newcomer("plain")[0])) == "1", "who needs no second factor still signs in")
    r = start(early_s, {"acr_values": "2"})
    check(not done(r) and "CONFIGURE_TOTP" in text(r), f"a step-up fails too: {page_kind(r)} {text(r)[:300]}")
    # recovery codes can be set up with the password alone: they do not stand in for a factor nobody can have
    codes_user, _ = newcomer("codes")
    s = sess()
    r = password(s, start(s, {"kc_action": "CONFIGURE_RECOVERY_AUTHN_CODES"}), codes_user)
    check(page_kind(r) == "recovery-setup", f"recovery codes set up at level 1: {page_kind(r)}")
    codes, r = save_recovery_codes(s, r)
    check(acr(s, r) == "1", "that sign-in has acr 1")
    # with nothing that requires a factor, recovery codes alone do not raise the sign-in (access features §1.3)
    s = sess()
    r = password(s, start(s), codes_user)
    check(acr(s, r) == "1", f"the next one asks for nothing and enrols nothing: {page_kind(r)} {text(r)[:200]}")
    s = sess()
    r = password(s, start(s, {"acr_values": "2"}), codes_user)
    check(page_kind(r) == "recovery-code", f"an app that asks for level 2 gets the code form: {page_kind(r)}")
    refused(s, submit(s, r, {"recoveryCodeInput": codes[0]}), "CONFIGURE_TOTP", "a sign-in with only recovery codes")
    s, r = social_login(late_social)
    refused(s, r, "CONFIGURE_TOTP", "an operator's social sign-in")
    s, r = sso_login(late_sso)
    refused(s, r, "CONFIGURE_TOTP", "an operator's SSO sign-in")
    s, r = forgot(strict)
    if page_kind(r) == "new-password":
        r = submit(s, r, {"password-new": "another-horse-battery", "password-confirm": "another-horse-battery"})
    refused(s, r, "CONFIGURE_TOTP", "a forgotten-password link")
    s = sess()
    check(page_kind(password(s, start(s), op)) == "otp", "who has a factor is asked for it as before")
finally:
    required_action("CONFIGURE_TOTP", True)
s = sess()
r = password(s, start(s), newcomer("healed", True)[0])
check(page_kind(r) == "enrol-totp", f"with the action back, an operator enrols again: {page_kind(r)}")

# a flow that no longer asks for the factor a person has
factors = lambda e: e.get("displayName") == "matura browser second factor"
was = requirement("matura browser level 2", factors, "DISABLED")
try:
    s = sess()
    refused(s, password(s, start(s), op), "not asked for", "a sign-in whose flow skips the second factor")
finally:
    requirement("matura browser level 2", factors, was)
codes_step = lambda e: e.get("displayName") == "matura direct grant otp"
s = sess()
_, r = enrol_totp(s, password(s, start(s), strict))
_, r = save_recovery_codes(s, r)
check(acr(s, r) == "2", f"a member who must have a factor enrols one: {page_kind(r)}")
was = requirement("matura direct grant", codes_step, "DISABLED")
try:
    grant = direct_grant(strict)
    check("access_token" not in grant,
          f"a password grant that checks no code gives who needs a factor nothing: {str(grant)[:200]}")
finally:
    requirement("matura direct grant", codes_step, was)

r = M.delete(f"{MD}/v1/tenants/{tid}/sso")
check(r.status_code == 204, f"disconnect the IdP: {r.status_code} {r.text[:200]}")

# --- the app's client, made by applying its manifest (plan 23, F3) -------------------------------------------------
APP = f"made-{RUN}"
APP_REDIRECT = f"https://{APP}.example.test/cb"
time.sleep(31 - time.time() % 30)
OPM = sess()
OPM.headers["Authorization"] = "Bearer " + direct_grant(op, totp=totp(op_secret))["access_token"]


def apply(manifest, dry=False):
    r = OPM.request("PUT", f"{MD}/admin/v1/apps/{manifest['slug']}" + ("?dry_run=true" if dry else ""), json=manifest)
    assert r.status_code == 200, r.text
    return r.json()["client"]


def kc_client(client_id):
    found = A.get(f"{KCM}/clients", params={"clientId": client_id}).json()
    return found[0] if found else None


manifest = {"slug": APP, "name": "Made", "auth": {"redirect_uris": [APP_REDIRECT], "public_client": True},
            "roles": [{"name": "editor", "permissions": ["note.write"]}], "default_role": "editor",
            "owner_role": "editor"}
got = apply(manifest, dry=True)
check(got["state"] == "created" and kc_client(APP) is None, f"a dry run says the client would be made: {got['state']}")
got = apply(manifest)
check(got["state"] == "created" and "secret" not in got, f"applying makes a public client: {got}")
made = kc_client(APP)
check(made["publicClient"] and not made["fullScopeAllowed"] and not made["serviceAccountsEnabled"]
      and not made["directAccessGrantsEnabled"] and not made["implicitFlowEnabled"]
      and made["attributes"]["pkce.code.challenge.method"] == "S256"
      and [m["protocolMapper"] for m in made["protocolMappers"]] == ["matura-token-mapper"],
      f"with no more than an app needs: {made}")
got = apply(manifest)
check(got["state"] == "unchanged", f"applying it again changes nothing in Keycloak: {got}")
sql(f"""INSERT INTO tenant_app (tenant_id, app_id, status, version)
SELECT '{tid}', id, 'enabled', nextval('matura_version_seq') FROM app WHERE slug = '{APP}'""")
sql(f"DELETE FROM security_policy WHERE tenant_id = '{tid}'")
app_person = f"appuser-{RUN}@home-{RUN}.test"
person_id = kc_user("matura", app_person, "correct-horse-battery")
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version) VALUES ('{person_id}', '{app_person}', true, 'active', nextval('matura_version_seq'));
INSERT INTO membership (tenant_id, user_id, tenant_role, status, version) VALUES ('{tid}', '{person_id}', 'owner', 'active', nextval('matura_version_seq'))""")


def app_sign_in(client_id, redirect, user, pkce=True, **exchange):
    """Signs in to the app's client with a password and returns the token endpoint's answer, or why not."""
    s = sess()
    verifier = secrets.token_urlsafe(48)
    params = {"client_id": client_id, "redirect_uri": redirect, "response_type": "code", "scope": "openid",
              "state": "x", "matura_tenant": tid}
    if pkce:
        params.update(code_challenge_method="S256",
                      code_challenge=base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest())
                      .rstrip(b"=").decode())
    r = s.get(f"{KC}/realms/matura/protocol/openid-connect/auth?" + requests.compat.urlencode(params),
              allow_redirects=False)
    if r.status_code == 200:
        r = form_post(s, r, {"username": user, "password": "correct-horse-battery"})
    while r.status_code in (302, 303) and not r.headers["Location"].startswith(redirect):
        r = s.get(r.headers["Location"], allow_redirects=False)
    if r.status_code not in (302, 303):
        return {"error": f"{r.status_code} {text(r)[:300]}"}
    q = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers["Location"]).query)
    if "code" not in q:
        return {"error": q.get("error_description", q.get("error"))}
    return sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
        "grant_type": "authorization_code", "client_id": client_id, "code": q["code"][0], "redirect_uri": redirect,
        "code_verifier": verifier, **exchange}).json()


t = app_sign_in(APP, APP_REDIRECT, app_person)
c = jwt_claims(t) if "access_token" in t else {}
aud = c.get("aud") if isinstance(c.get("aud"), list) else [c.get("aud")]
check(APP in aud and "matura-api" not in aud and c.get("tid") == tid and c.get("perms") == ["note.write"],
      f"its token is for the app, with the organisation and permissions: {c or t}")
check("realm_access" not in c, f"and holds no realm role: {c.get('realm_access')}")
# a person made operator hands the app no operator access: the app's tokens carry no realm role
session = t
operator_user(app_person, person_id)
t = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
    "grant_type": "refresh_token", "client_id": APP, "refresh_token": session.get("refresh_token")}).json()
check("access_token" in t and "realm_access" not in jwt_claims(t) and admin_refusal(t) == "unauthenticated",
      f"an operator's app token is nothing to /admin/v1: {str(t)[:200]}")
A.delete(f"{KCM}/users/{person_id}/role-mappings/realm", json=[OP_ROLE]).raise_for_status()
t = app_sign_in(APP, APP_REDIRECT, app_person, pkce=False)
check("access_token" not in t and "code_challenge" in str(t), f"a sign-in without PKCE is refused: {t}")
r = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
    "grant_type": "password", "client_id": APP, "username": app_person, "password": "correct-horse-battery"}).json()
check("access_token" not in r, f"no password grant for it: {r}")

# hand-made settings stay; managed ones follow the manifest
A.put(f"{KCM}/clients/{made['id']}", json={"clientId": APP, "description": "ours",
      "attributes": {"access.token.lifespan": "120"}}).raise_for_status()
A.post(f"{KCM}/clients/{made['id']}/protocol-mappers/models", json={
    "name": "extra", "protocol": "openid-connect", "protocolMapper": "oidc-hardcoded-claim-mapper",
    "config": {"claim.name": "extra", "claim.value": "kept", "access.token.claim": "true",
               "jsonType.label": "String"}}).raise_for_status()
got = apply(manifest)
check(got["state"] == "unchanged", f"hand-made settings are not differences: {got}")
manifest["auth"].update(redirect_uris=[APP_REDIRECT, APP_REDIRECT + "2"],
                        post_logout_redirect_uris=[f"https://{APP}.example.test/"])
got = apply(manifest)
now_ = kc_client(APP)
check(got["state"] == "updated" and sorted(now_["redirectUris"]) == [APP_REDIRECT, APP_REDIRECT + "2"]
      and now_["description"] == "ours" and now_["attributes"]["access.token.lifespan"] == "120"
      and now_["attributes"]["post.logout.redirect.uris"] == f"https://{APP}.example.test/"
      and sorted(m["protocolMapper"] for m in now_["protocolMappers"])
      == ["matura-token-mapper", "oidc-hardcoded-claim-mapper"],
      f"an update changes what the manifest says and nothing else, with a hand-added mapper there: {got} {now_}")
check(apply(manifest)["state"] == "unchanged", "and is then in step")
manifest["auth"].pop("post_logout_redirect_uris")
got = apply(manifest)
check(got["state"] == "updated" and "post.logout.redirect.uris" not in kc_client(APP)["attributes"]
      and apply(manifest)["state"] == "unchanged", f"a removed post-logout URI goes: {got}")

# confidential: the secret once, and it works
backend = {"slug": f"back-{RUN}", "name": "Back", "auth": {"redirect_uris": [APP_REDIRECT]},
           "roles": [{"name": "editor", "permissions": ["note.write"]}], "default_role": "editor"}
got = apply(backend)
secret = got.get("secret", "")
check(got["state"] == "created" and secret and "secret" not in apply(backend), f"a secret, once: {got['state']}")
sql(f"""INSERT INTO tenant_app (tenant_id, app_id, status, version)
SELECT '{tid}', id, 'enabled', nextval('matura_version_seq') FROM app WHERE slug = '{backend['slug']}'""")
t = app_sign_in(backend["slug"], APP_REDIRECT, app_person, client_secret=secret)
check("access_token" in t and backend["slug"] in str(jwt_claims(t)["aud"]), f"the secret signs people in: {str(t)[:200]}")
t = app_sign_in(backend["slug"], APP_REDIRECT, app_person)
check("access_token" not in t, f"and nothing does without it: {str(t)[:200]}")
t = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
    "grant_type": "client_credentials", "client_id": backend["slug"], "client_secret": secret}).json()
check("access_token" not in t, f"the client has no service account: {str(t)[:200]}")
backend["auth"]["public_client"] = True
check(apply(backend)["state"] == "updated" and kc_client(backend["slug"])["publicClient"], "made public")
backend["auth"]["public_client"] = False
got = apply(backend)
check(got["state"] == "updated" and got.get("secret"), f"confidential again, with a secret: {got}")
t = app_sign_in(backend["slug"], APP_REDIRECT, app_person, client_secret=got.get("secret", ""))
check("access_token" in t, f"which works: {str(t)[:200]}")

# clients Matura did not make are not its to touch
hand = f"byhand-{RUN}"
A.post(f"{KCM}/clients", json={"clientId": hand, "enabled": True, "publicClient": True,
       "redirectUris": ["https://hand.example.test/*"]}).raise_for_status()
for slug, client_id, state in ((f"hand-{RUN}", hand, "unmanaged"), (f"res-{RUN}", "matura-console", "refused"),
                               (f"res3-{RUN}", "matura-cli", "refused"),
                               (f"res2-{RUN}", "realm-management", "refused")):
    before = kc_client(client_id)
    got = apply({**manifest, "slug": slug, "client_id": client_id})
    check(before is not None and got["state"] == state and kc_client(client_id) == before,
          f"{client_id} is left alone ({state}): {got}")
    sql(f"DELETE FROM app_role WHERE app_id = (SELECT id FROM app WHERE slug = '{slug}'); "
        f"DELETE FROM app_permission WHERE app_id = (SELECT id FROM app WHERE slug = '{slug}'); "
        f"DELETE FROM app WHERE slug = '{slug}'")  # a run against the same stack registers them again
A.delete(f"{KCM}/clients/{kc_client(hand)['id']}")
for client_id in (APP, backend["slug"]):
    A.delete(f"{KCM}/clients/{kc_client(client_id)['id']}")

# --- a SAML identity provider (cmd/matura-mockidp) ----------------------------------------------------------------
SAMLIDP = os.environ.get("MATURA_E2E_SAMLIDP")
if not SAMLIDP:
    print("SKIP SAML: MATURA_E2E_SAMLIDP is not set")
else:
    metadata = os.environ.get("MATURA_E2E_SAML_METADATA", SAMLIDP + "/saml/metadata")
    domain, sara, mallory = "saml-e2e.test", "sara@saml-e2e.test", "mallory@evil.test"
    sql(f"DELETE FROM tenant_domain WHERE domain = '{domain}'; "  # left by an earlier run
        f"INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version) "
        f"VALUES ('{tid}', '{domain}', 'c', now(), nextval('matura_version_seq'))")
    nora, olga = "nora@saml-e2e.test", "olga@saml-e2e.test"
    for address in (sara, mallory, nora, olga, "victim@saml-e2e.test"):
        for u in A.get(f"{KC}/admin/realms/matura/users", params={"email": address, "exact": "true"}).json():
            A.delete(f"{KC}/admin/realms/matura/users/{u['id']}")
    sql(f"DELETE FROM security_policy WHERE tenant_id = '{tid}'")  # so the owner can use the password grant
    M.headers["Authorization"] = "Bearer " + console_token(owner_email)
    r = M.post(f"{MD}/v1/tenants/{tid}/sso", json={"protocol": "saml", "metadata_url": metadata})
    check(r.status_code == 201 and r.json()["protocol"] == "saml", f"connect a SAML IdP: {r.status_code} {r.text[:300]}")

    def to_idp(address):
        """Signs in through the SAML IdP up to the form that carries its response back to Keycloak."""
        s = sess()
        page = start(s, {"kc_idp_hint": alias})
        assert "SAMLRequest" in page.text, text(page)[:500]
        picker = form_post(s, page, {})  # Keycloak's auto-submitted AuthnRequest
        answer = form_post(s, picker, {"login_hint": address})  # the mock's pick list
        assert "SAMLResponse" in answer.text, answer.text[:500]
        return s, answer

    def from_idp(s, answer, **change):
        return follow(s, form_post(s, answer, change))

    s, answer = to_idp(sara)
    r = from_idp(s, answer)
    check(acr(s, r) == "1", f"sara signs in through the SAML IdP: {text(r)[:300] if not done(r) else ''}")
    account = A.get(f"{KC}/admin/realms/matura/users", params={"email": sara, "exact": "true"}).json()
    check(len(account) == 1 and account[0]["firstName"] == "Sara" and account[0]["lastName"] == "Saml",
          f"the account has the asserted attributes: {account}")
    joined = account and sql(f"SELECT tenant_role FROM membership WHERE tenant_id = '{tid}' AND user_id = '{account[0]['id']}'")
    check(joined == "member", f"sara joined the tenant just in time: {joined!r}")

    s, answer = to_idp(sara)
    signed = base64.b64decode(field(answer, "SAMLResponse"))
    forged = signed.replace(sara.encode(), b"victim@saml-e2e.test")
    r = from_idp(s, answer, SAMLResponse=base64.b64encode(forged).decode())
    victims = A.get(f"{KC}/admin/realms/matura/users", params={"email": "victim@saml-e2e.test", "exact": "true"}).json()
    check(forged != signed and not done(r) and victims == [],
          f"a response altered after signing is refused: {r.status_code} {text(r)[:200]}")

    s, answer = to_idp(mallory)
    r = from_idp(s, answer)
    check(not done(r) and "verified domains" in text(r), f"the IdP cannot sign in an address elsewhere: {text(r)[:200]}")

    r = M.request("PATCH", f"{MD}/v1/tenants/{tid}/sso", json={"sso_only": True})
    check(r.status_code == 200, f"require SAML SSO: {r.status_code} {r.text[:200]}")
    s, answer = to_idp(sara)
    check(done(from_idp(s, answer)), "SAML sign-in works with SSO-only")

    # roles from the groups in the sign-in (docs/guide/sso.md, §7a), by SAML and then by OIDC against the same mock
    SSO = f"{MD}/v1/tenants/{tid}/sso"
    r = M.post(f"{MD}/v1/tenants/{tid}/scim/group-mappings", json={"group": "e2e-eng", "app": APP, "role": "editor"})
    check(r.status_code == 201, f"map a group to a role: {r.status_code} {r.text[:200]}")

    def send_groups(address, *groups):
        sess().post(f"{SAMLIDP}/groups", data={"user": address, "group": list(groups)}).raise_for_status()

    def by_saml(address):
        s, answer = to_idp(address)
        return s, from_idp(s, answer)

    def by_oidc(address):
        s = sess()
        return s, submit(s, start(s, {"kc_idp_hint": alias}), {"login_hint": address})  # the mock's pick list

    def groups_and_role(address):
        """The groups maturad has of the person, and whether they hold the mapped role."""
        who = f"(SELECT id FROM app_user WHERE email = '{address}' AND status = 'active')"
        return (sql(f"SELECT coalesce(string_agg(group_name, ',' ORDER BY group_name), '') FROM sso_group_member "
                    f"WHERE tenant_id = '{tid}' AND user_id IN {who}"),
                sql(f"SELECT count(*) FROM role_grant g JOIN app a ON a.id = g.app_id WHERE g.tenant_id = '{tid}' "
                    f"AND g.subject_id IN {who} AND a.slug = '{APP}' AND g.role = 'editor' AND g.status = 'active'") == "1")

    def account_api(s, attributes):
        """Changes the signed-in person's account through Keycloak's account API, as its account pages do."""
        verifier, target = secrets.token_urlsafe(48), f"{KC}/realms/matura/account/"
        challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
        r = s.get(f"{KC}/realms/matura/protocol/openid-connect/auth?" + requests.compat.urlencode({
            "client_id": "account-console", "redirect_uri": target, "response_type": "code", "scope": "openid",
            "code_challenge": challenge, "code_challenge_method": "S256", "state": "x"}), allow_redirects=False)
        while r.status_code in (302, 303) and not r.headers["Location"].startswith(target):
            r = s.get(r.headers["Location"], allow_redirects=False)
        query = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers.get("Location", "")).query)
        if "code" not in query:
            return None, f"no token for the account pages: {r.status_code} {text(r)[:200]} {query}"
        t = sess().post(f"{KC}/realms/matura/protocol/openid-connect/token", data={
            "grant_type": "authorization_code", "client_id": "account-console", "code": query["code"][0],
            "redirect_uri": target, "code_verifier": verifier}).json()
        person = sess()
        person.headers.update({"Authorization": "Bearer " + t.get("access_token", ""), "Accept": "application/json"})
        account = person.get(target)
        if account.status_code != 200:
            return None, f"the account API: {account.status_code} {account.text[:200]}"
        account = account.json()
        account["attributes"] = {**(account.get("attributes") or {}), **attributes}
        r = person.post(target, json=account)
        return r.status_code, r.text[:200]

    def groups_in_sign_ins(name, sign_in, settings, newcomer):
        r = M.put(SSO, json={**settings, "groups_claim": "groups"})
        check(r.status_code == 200, f"{name}: take groups from sign-in: {r.status_code} {r.text[:300]}")
        r = M.request("PATCH", SSO, json={"sso_only": False})
        check(r.status_code == 409, f"{name}: single sign-on then stays required: {r.status_code} {r.text[:200]}")
        for sent, kept, role in ((("e2e-eng", "e2e-all"), "e2e-all,e2e-eng", True), (("e2e-all",), "e2e-all", False),
                                 (("E2E-Eng",), "E2E-Eng", True), ((), "", False)):
            send_groups(sara, *sent)
            s, r = sign_in(sara)
            got = groups_and_role(sara) if done(r) else text(r)[:300]
            check(got == (kept, role), f"{name}: a sign-in with the groups {sent}: {got}")
        s, r = sign_in(newcomer)
        got = groups_and_role(newcomer) if done(r) else text(r)[:300]
        check(got == ("e2e-eng", True), f"{name}: a first sign-in with a group: {got}")
        if done(r):
            token = claims(s, r)
            check("matura_sso_groups" not in json.dumps(token) and "e2e-eng" not in json.dumps(token),
                  f"{name}: no token holds the groups: {sorted(token)}")
            # the person's own request to be in another group; without the mapper, a sign-in would pass on what it left
            code, detail = account_api(s, {"matura_sso_groups": ["e2e-forged"]})
            check(code is not None, f"{name}: the account API answers the person: {code} {detail}")
            mappers = f"{KC}/admin/realms/matura/identity-provider/instances/{alias}/mappers"
            for m in A.get(mappers).json():
                if m["name"] == "matura groups":
                    A.delete(f"{mappers}/{m['id']}")
            s, r = sign_in(newcomer)
            got = groups_and_role(newcomer)[0] if done(r) else text(r)[:300]
            check(done(r) and "e2e-forged" not in got, f"{name}: a person cannot write their groups: {got}")
        send_groups(sara, "e2e-eng")
        M.put(SSO, json=settings).raise_for_status()  # keeps the claim, and makes the mapper again
        s, r = sign_in(sara)
        check(done(r) and groups_and_role(sara) == ("e2e-eng", True), f"{name}: the claim stays when left out")
        r = M.put(SSO, json={**settings, "groups_claim": ""})
        got = groups_and_role(sara), groups_and_role(newcomer)
        check(r.status_code == 200 and got == (("", False), ("", False)),
              f"{name}: without the claim the roles go at once: {r.status_code} {got}")

    groups_in_sign_ins("SAML", by_saml, {"protocol": "saml", "metadata_url": metadata}, nora)

    r = M.delete(SSO)
    check(r.status_code == 204, f"disconnect the SAML IdP: {r.status_code} {r.text[:200]}")

    M.headers["Authorization"] = "Bearer " + console_token(owner_email)
    oidc = {"protocol": "oidc", "discovery_url": metadata.removesuffix("/saml/metadata"), "client_id": "matura",
            "client_secret": "matura-secret"}
    r = M.post(SSO, json=oidc)
    check(r.status_code == 201, f"connect the mock by OIDC: {r.status_code} {r.text[:300]}")
    r = M.request("PATCH", SSO, json={"sso_only": True})
    check(r.status_code == 200, f"require it: {r.status_code} {r.text[:200]}")
    groups_in_sign_ins("OIDC", by_oidc, oidc, olga)
    r = M.delete(SSO)
    check(r.status_code == 204, f"disconnect it: {r.status_code} {r.text[:200]}")
A.delete(f"{KC}/admin/realms/matura/identity-provider/instances/{social}")
for a in (as_google, as_github):
    A.delete(f"{KC}/admin/realms/matura/identity-provider/instances/{a}")
A.delete(f"{KC}/admin/realms/{social_realm}")
A.delete(f"{KC}/admin/realms/{idp_realm}")
print("ALL PASS" if ok else "SOME FAILED")
sys.exit(0 if ok else 1)
