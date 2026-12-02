# SPDX-License-Identifier: Apache-2.0
"""End-to-end check of how a token gets its organisation, the chooser and switching (technical specification §6) against Keycloak with the Matura
extension and the realm from keycloak/realm, and a maturad that uses it (MATURA_AUTH=oidc).

    MATURA_E2E_KEYCLOAK=http://localhost:6002 MATURA_E2E_MATURAD=http://localhost:6001 \
    MATURA_E2E_PSQL="docker compose -f deploy/compose/compose.yaml exec -T postgres psql -U postgres -d matura" \
    python3 scripts/e2e_organisations.py

Without MATURA_E2E_PSQL, psql is run on MATURA_E2E_DATABASE (a superuser, so the script can seed rows).
Needs requests and beautifulsoup4. It turns on direct grants for matura-console (to get tokens for maturad) and
creates two public app clients with Matura's mapper, and a throwaway realm as an organisation's identity provider,
which it deletes (maturad needs Keycloak's admin API: MATURA_KEYCLOAK_CLIENT_SECRET). Do not run it against a shared
realm.
"""
import base64, hashlib, hmac, json, os, secrets, shlex, struct, subprocess, sys, time, urllib.parse, uuid

import requests
from bs4 import BeautifulSoup

KC = os.environ.get("MATURA_E2E_KEYCLOAK", "http://localhost:6002")
MD = os.environ.get("MATURA_E2E_MATURAD", "http://localhost:6001")
PSQL = shlex.split(os.environ.get("MATURA_E2E_PSQL", "")) or ["psql", os.environ["MATURA_E2E_DATABASE"]]
PASSWORD = "correct-horse-battery"
RUN = uuid.uuid4().hex[:6]
APP, OTHER = f"orgs-{RUN}", f"orgs-b-{RUN}"
CALLBACK = "http://localhost:9999/callback"  # never fetched: the script stops at the redirect
OPENID = f"{KC}/realms/matura/protocol/openid-connect"


def sql(q):
    return subprocess.run([*PSQL, "-v", "ON_ERROR_STOP=1", "-tAc", q], check=True, capture_output=True,
                          text=True).stdout.strip()


ok = True


def check(cond, msg):
    global ok
    print(("PASS " if cond else "FAIL ") + msg, flush=True)
    ok = ok and bool(cond)


class Browser:
    """Just enough of a browser: cookies by name and path (Keycloak's are Secure on plain-HTTP localhost, which
    http.cookiejar will not send back). Redirects are followed up to the app's callback."""

    def __init__(self):
        self.s = requests.Session()
        self.s.trust_env = False
        self.jar = {}
        self.verifier = None

    def request(self, method, url, **kw):
        path = urllib.parse.urlparse(url).path
        cookie = "; ".join(f"{n}={v}" for (n, p), v in self.jar.items() if path.startswith(p.rstrip("/")))
        r = self.s.request(method, url, headers={"Cookie": cookie} if cookie else {}, allow_redirects=False, **kw)
        for raw in r.raw.headers.get_all("Set-Cookie") or []:
            nv, *attrs = raw.split(";")
            n, _, v = nv.partition("=")
            attr = dict((a.strip().split("=", 1) + [""])[:2] for a in attrs)
            attr = {k.lower(): val for k, val in attr.items()}
            key = (n.strip(), attr.get("path", "/").strip())
            if attr.get("max-age") == "0" or v == "":
                self.jar.pop(key, None)
            else:
                self.jar[key] = v.strip()
        return r

    def follow(self, r):
        while r.status_code in (302, 303) and not r.headers["Location"].startswith(CALLBACK):
            r = self.request("GET", urllib.parse.urljoin(r.url, r.headers["Location"]))
        return r

    def authorize(self, client=APP, **params):
        """An authorisation request; stops at the redirect back to the app or at the first page."""
        self.verifier = secrets.token_urlsafe(48)
        challenge = base64.urlsafe_b64encode(hashlib.sha256(self.verifier.encode()).digest()).rstrip(b"=").decode()
        self.client = client
        query = {"client_id": client, "redirect_uri": CALLBACK, "response_type": "code", "scope": "openid",
                 "code_challenge": challenge, "code_challenge_method": "S256", "state": "x", **params}
        return self.follow(self.request("GET", f"{OPENID}/auth?" + urllib.parse.urlencode(query)))

    def submit(self, page, data, form_id=None):
        soup = BeautifulSoup(page.text, "html.parser")
        form = soup.find("form", id=form_id) if form_id else soup.find("form")
        assert form is not None, page.text[:2000]
        fields = {i.get("name"): i.get("value", "") for i in form.find_all("input")
                  if i.get("name") and i.get("type") != "submit"}
        fields.update(data)
        return self.follow(self.request("POST", urllib.parse.urljoin(page.url, form.get("action")), data=fields))

    def password(self, page, email):
        return self.submit(page, {"username": email, "password": PASSWORD})

    def sign_in(self, email, client=APP, **params):
        return self.password(self.authorize(client, **params), email)

    def tokens(self, r, **more):
        """Exchanges the code a sign-in ended with."""
        query = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers["Location"]).query)
        assert "code" in query, r.headers["Location"]
        return token({"grant_type": "authorization_code", "client_id": self.client, "code": query["code"][0],
                      "redirect_uri": CALLBACK, "code_verifier": self.verifier, **more})


def token(form):
    return requests.post(f"{OPENID}/token", data=form).json()


def refresh(tokens, client=APP, **more):
    return token({"grant_type": "refresh_token", "client_id": client, "refresh_token": tokens["refresh_token"], **more})


def claims(tokens):
    payload = tokens["access_token"].split(".")[1]
    return json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))


def tenant_of(tokens):
    """The organisation a token response is for, or why there is none."""
    if "access_token" not in tokens:
        return f"{tokens.get('error')}: {tokens.get('error_description')}"
    return claims(tokens).get("tenant")


def signed_in(r):
    return r.status_code in (302, 303) and r.headers["Location"].startswith(CALLBACK) \
        and "code=" in r.headers["Location"]


def chooser(r):
    """The organisations the chooser page offers, as {tenant id: button text}, or None when r is not that page."""
    if r.status_code != 200:
        return None
    form = BeautifulSoup(r.text, "html.parser").find("form", id="matura-organisations")
    if form is None:
        return None
    return {b["value"]: " ".join(b.get_text(" ").split()) for b in form.find_all("button", {"name": "tenant"})
            if not b.has_attr("disabled")}


def choose(browser, page, tenant_id):
    return browser.submit(page, {"tenant": tenant_id}, "matura-organisations")


def preselected(r):
    """The tenant id the chooser focuses, so that Enter continues with it."""
    button = BeautifulSoup(r.text, "html.parser").find("button", {"name": "tenant", "autofocus": True})
    return button["value"] if button else None


def answer(r, name="error"):
    """A parameter of the redirect back to the app, or None when r is not one."""
    if r.status_code not in (302, 303) or not r.headers["Location"].startswith(CALLBACK):
        return None
    values = urllib.parse.parse_qs(urllib.parse.urlparse(r.headers["Location"]).query).get(name)
    return values[0] if values else None


def page_of(r):
    """What a sign-in stopped at, for messages."""
    if signed_in(r):
        return "signed in"
    if r.status_code in (302, 303):
        return r.headers["Location"]
    title = BeautifulSoup(r.text, "html.parser").find(id="kc-page-title")
    return " ".join(title.get_text(" ").split()) if title else f"{r.status_code} {r.text[:200]}"


def totp(secret):
    counter = int(time.time() // 30)
    digest = hmac.new(secret.encode(), struct.pack(">Q", counter), hashlib.sha1).digest()
    at = digest[-1] & 0x0F
    return "%06d" % ((struct.unpack(">I", digest[at:at + 4])[0] & 0x7FFFFFFF) % 1000000)


def field(r, name):
    found = BeautifulSoup(r.text, "html.parser").find("input", {"name": name}) if r.status_code == 200 else None
    return found.get("value", "") if found else None


def enrol(browser, page):
    """Enrols the second factor a step-up asks a person without one for, saving the recovery codes; returns the
    one-time code secret and where the sign-in ended."""
    secret = field(page, "totpSecret")
    r = browser.submit(page, {"totp": totp(secret), "userLabel": "phone"})
    if field(r, "generatedRecoveryAuthnCodes") is not None:
        r = browser.submit(r, {"userLabel": "codes"}, "kc-recovery-codes-settings-form")
    return secret, r


# --- seed: an operator, two apps, three organisations and people in them ----------------------------------------------
def admin():
    s = requests.Session()
    t = requests.post(f"{KC}/realms/master/protocol/openid-connect/token", data={
        "client_id": "admin-cli", "username": "admin", "password": "admin", "grant_type": "password"}).json()
    s.headers["Authorization"] = "Bearer " + t["access_token"]
    return s


KCA = f"{KC}/admin/realms/matura"


def kc_user(email):
    a = admin()
    r = a.post(f"{KCA}/users", json={"username": email, "email": email, "emailVerified": True, "enabled": True,
               "firstName": "Test", "lastName": "User",
               "credentials": [{"type": "password", "value": PASSWORD, "temporary": False}]})
    assert r.status_code in (201, 409), r.text
    return a.get(f"{KCA}/users", params={"email": email, "exact": "true"}).json()[0]["id"]


def api(email, **more):
    """maturad's API as this person (password grant of the portal's client)."""
    s = requests.Session()
    t = token({"client_id": "matura-console", "grant_type": "password", "username": email, "password": PASSWORD,
               "scope": "openid", **more})
    s.headers["Authorization"] = "Bearer " + t["access_token"]
    return s


def must(r):
    assert r.ok, f"{r.request.method} {r.url}: {r.status_code} {r.text}"
    return r.json() if r.content else None


a = admin()
console = a.get(f"{KCA}/clients", params={"clientId": "matura-console"}).json()[0]["id"]
a.put(f"{KCA}/clients/{console}", json={"clientId": "matura-console", "directAccessGrantsEnabled": True}).raise_for_status()
for client in (APP, OTHER):
    a.post(f"{KCA}/clients", json={
        "clientId": client, "enabled": True, "publicClient": True, "standardFlowEnabled": True,
        "redirectUris": [CALLBACK], "attributes": {"pkce.code.challenge.method": "S256"},
        "protocolMappers": [{"name": "matura", "protocol": "openid-connect", "protocolMapper": "matura-token-mapper",
                             "config": {}}]}).raise_for_status()

operator = f"orgs-op-{RUN}@orgs.e2e.test"
# an operator needs a second factor: this one is created with its one-time code already set up, as a script's account
# would be, and sends the code with the password grant
op_secret = uuid.uuid4().hex
r = a.post(f"{KCA}/users", json={
    "username": operator, "email": operator, "emailVerified": True, "enabled": True, "firstName": "Test",
    "lastName": "Operator", "credentials": [
        {"type": "password", "value": PASSWORD, "temporary": False},
        {"type": "otp", "userLabel": "e2e", "secretData": json.dumps({"value": op_secret}),
         "credentialData": json.dumps({"subType": "totp", "digits": 6, "counter": 0, "period": 30,
                                       "algorithm": "HmacSHA1"})}]})
assert r.status_code == 201, r.text
oid = a.get(f"{KCA}/users", params={"email": operator, "exact": "true"}).json()[0]["id"]
role = a.get(f"{KCA}/roles/matura-operator").json()
a.post(f"{KCA}/users/{oid}/role-mappings/realm", json=[role]).raise_for_status()
OP = api(operator, totp=totp(op_secret))
for client in (APP, OTHER):
    must(OP.put(f"{MD}/admin/v1/apps/{client}", json={
        "slug": client, "name": client, "auth": {"redirect_uris": [CALLBACK], "public_client": True},
        "permissions": [{"name": "note.read"}], "roles": [{"name": "reader", "permissions": ["note.read"]}],
        "default_role": "reader", "owner_role": "reader",
        "tenancy": {"modes": ["shared"], "managers": ["app"]}}))

owner = f"orgs-owner-{RUN}@orgs.e2e.test"
kc_user(owner)
OWNER = api(owner)


def organisation(prefix, name, apps=(APP, OTHER)):
    t = must(OWNER.post(f"{MD}/v1/tenants", json={"slug": f"{prefix}-{RUN}", "name": name},
                        headers={"Idempotency-Key": str(uuid.uuid4())}))
    for client in apps:
        must(OWNER.put(f"{MD}/v1/tenants/{t['id']}/apps/{client}"))
    return t


def person(prefix, *orgs):
    """A Keycloak account that maturad knows, a member of these organisations."""
    email = f"{prefix}-{RUN}@orgs.e2e.test"
    uid = kc_user(email)
    sql(f"""INSERT INTO app_user (id, email, email_verified, status, version)
        VALUES ('{uid}', '{email}', true, 'active', nextval('matura_version_seq')) ON CONFLICT (id) DO NOTHING""")
    for org in orgs:
        join(uid, org)
    return email, uid


def join(uid, org):
    sql(f"""INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
        VALUES ('{org['id']}', '{uid}', 'member', 'active', nextval('matura_version_seq'))""")


acme = organisation("acme", "Acme")
globex = organisation("globex", "Globex")
initech = organisation("initech", "Initech")  # nobody below is a member of it
ACME, GLOBEX, INITECH = acme["slug"], globex["slug"], initech["slug"]

# --- two organisations in one sign-in session, and switching with a token request (T0, T2) ----------------------------
sam, sam_id = person("sam", acme, globex)
b = Browser()
first = b.tokens(b.sign_in(sam, matura_tenant=ACME))
check(tenant_of(first) == ACME, f"the authorisation request names the organisation: {tenant_of(first)}")
again = b.authorize(matura_tenant=GLOBEX)  # a second tab, in the same Keycloak session
check(signed_in(again), "a second request in the session is silent")
second = b.tokens(again)
check(tenant_of(second) == GLOBEX, f"and its token is for the organisation it names: {tenant_of(second)}")
check(claims(first)["sid"] == claims(second)["sid"], "both belong to one Keycloak session")
first = refresh(first)
# The organisation is one note on the client session: a tab that does not name its organisation when it refreshes
# gets the one the last authorisation request asked for.
check(tenant_of(first) == GLOBEX, f"a refresh without matura_tenant is crossed over to: {tenant_of(first)}")

first = refresh(first, matura_tenant=ACME)
check(tenant_of(first) == ACME and claims(first)["tid"] == acme["id"],
      f"a refresh with matura_tenant switches: {tenant_of(first)}")
for round in (1, 2, 3):
    second = refresh(second, matura_tenant=GLOBEX)
    first = refresh(first, matura_tenant=ACME)
    check((tenant_of(first), tenant_of(second)) == (ACME, GLOBEX),
          f"round {round}: two tabs that name their organisation never cross: {tenant_of(first)}, {tenant_of(second)}")
second = refresh(second, matura_tenant=globex["id"])
check(tenant_of(second) == GLOBEX, f"by id as by slug: {tenant_of(second)}")
stayed = refresh(second)
check(tenant_of(stayed) == GLOBEX, f"a switch stays for refreshes without the parameter: {tenant_of(stayed)}")

for wanted, why in ((INITECH, "not_a_member"), (initech["id"], "not_a_member"), ("no-such-org", "not_a_member")):
    refused = refresh(stayed, matura_tenant=wanted)
    check(refused.get("error") == "access_denied" and refused.get("error_description") == why,
          f"switching to an organisation the person is not in is refused: {refused}")
kept = refresh(stayed)
check(tenant_of(kept) == GLOBEX, f"after a refusal the old refresh token still works, same organisation: {tenant_of(kept)}")
none = refresh(kept, matura_tenant="@last")
check(tenant_of(none) == GLOBEX, f"@last names none: the one used last: {tenant_of(none)}")

# an organisation that cannot be had refuses the switch too
nobill = organisation("nobill", "No Billing", apps=(OTHER,))
join(sam_id, nobill)
refused = refresh(none, matura_tenant=nobill["slug"])
check(refused.get("error_description") == "app_not_enabled", f"app not enabled: {refused}")
must(OP.post(f"{MD}/admin/v1/tenants/{nobill['id']}:suspend", json={"reason": "test"}))
time.sleep(6)  # the extension caches an answer for five seconds
refused = refresh(none, matura_tenant=nobill["slug"])
check(refused.get("error_description") == "tenant_suspended", f"suspended: {refused}")

# the code exchange may name it as well
b = Browser()
t = b.tokens(b.sign_in(sam, matura_tenant=ACME), matura_tenant=GLOBEX)
check(tenant_of(t) == GLOBEX, f"matura_tenant on the code exchange wins over the authorisation request: {tenant_of(t)}")

# a workspace belongs to its organisation: it does not follow a switch, and comes back with its organisation
lab = must(OWNER.post(f"{MD}/v1/tenants/{acme['id']}/workspaces", json={"name": "Lab"},
                      headers={"Idempotency-Key": str(uuid.uuid4())}))
b = Browser()
t = b.tokens(b.sign_in(sam, matura_tenant=ACME, matura_workspace=lab["id"]))
check(claims(t).get("wid") == lab["id"], f"the workspace asked for: {tenant_of(t)}")
t = refresh(t, matura_tenant=GLOBEX)
check(tenant_of(t) == GLOBEX and claims(t).get("wid") != lab["id"], f"switching leaves the workspace: {tenant_of(t)}")
t = refresh(t, matura_tenant=ACME)
check(tenant_of(t) == ACME and claims(t).get("wid") == lab["id"], f"switching back finds it again: {tenant_of(t)}")
t = refresh(t, matura_tenant=GLOBEX)
t = refresh(t)
check(tenant_of(t) == GLOBEX, f"and no stale workspace breaks a plain refresh: {tenant_of(t)}")

# --- the chooser after a password sign-in (K1) --------------------------------------------------------------------------
kim, _ = person("kim", acme, globex)
b = Browser()
page = b.sign_in(kim)
offered = chooser(page)
check(offered is not None and set(offered) == {acme["id"], globex["id"]},
      f"a person in two organisations who signs in to an app is asked which: {page_of(page)} {offered}")
if offered:
    check("Signed in as " + kim in " ".join(BeautifulSoup(page.text, "html.parser").get_text(" ").split()),
          "the page says who is signed in")
    check(offered[acme["id"]].startswith("Acme") and "Member" in offered[acme["id"]],
          f"each entry has name and role: {offered}")
    r = choose(b, page, initech["id"])  # forged: not theirs
    check(chooser(r) is not None, f"posting an organisation the person is not in asks again: {page_of(r)}")
    r = choose(b, r, globex["id"])
    check(signed_in(r), f"choosing finishes the sign-in: {page_of(r)}")
    t = b.tokens(r)
    check(tenant_of(t) == GLOBEX and claims(t)["tid"] == globex["id"], f"the token is for the choice: {tenant_of(t)}")
    t = refresh(t)
    check(tenant_of(t) == GLOBEX, f"and stays so on refresh: {tenant_of(t)}")

solo, _ = person("solo", acme)
b = Browser()
r = b.sign_in(solo)
check(signed_in(r), f"a person in one organisation sees no page: {page_of(r)}")
check(tenant_of(b.tokens(r)) == ACME, "and gets its token")
b = Browser()
r = b.sign_in(kim, matura_tenant=ACME)
check(signed_in(r) and tenant_of(b.tokens(r)) == ACME, f"an organisation named by the app is not asked about: {page_of(r)}")
grant = token({"client_id": "matura-console", "grant_type": "password", "username": kim, "password": PASSWORD})
check("access_token" in grant, f"the password grant is not held up by the chooser: {grant.get('error_description')}")

# --- every way in (K2) --------------------------------------------------------------------------------------------------
# silent sign-in by cookie into a second app: the choice made in this session, not the one used last
lee, lee_id = person("lee", acme, globex)
b = Browser()
page = b.sign_in(lee)
first = b.tokens(choose(b, page, globex["id"]))
check(tenant_of(refresh(first, matura_tenant=ACME)) == ACME, "switch away, so that the one used last is another")
r = b.authorize(OTHER)
check(signed_in(r), f"a second app in the session is not asked again: {page_of(r)}")
t = b.tokens(r)
check(tenant_of(t) == GLOBEX and claims(t)["sid"] == claims(first)["sid"],
      f"and gets the organisation chosen in this session: {tenant_of(t)}")
r = b.authorize()
check(signed_in(r) and tenant_of(b.tokens(r)) == GLOBEX, f"the same app again: {page_of(r)}")

# @choose asks again, and the answer becomes the session's
r = b.authorize(matura_tenant="@choose")
check(chooser(r) is not None, f"@choose shows the page: {page_of(r)}")
if chooser(r):
    t = b.tokens(choose(b, r, acme["id"]))
    check(tenant_of(t) == ACME, f"@choose switches: {tenant_of(t)}")
    r = b.authorize(OTHER)
    check(signed_in(r) and tenant_of(b.tokens(r)) == ACME, "and later apps follow the new choice")

# an app the chosen organisation lacks: one other can be chosen (no page), or several (page)
only_b = organisation("only-b", "Only B", apps=(OTHER,))
pat, pat_id = person("pat", acme, only_b)
b = Browser()
page = b.sign_in(pat, OTHER)
offered = chooser(page)
check(offered is not None and len(offered) == 2, f"two organisations have the second app: {page_of(page)}")
if offered:
    b.tokens(choose(b, page, only_b["id"]))
    r = b.authorize()
    check(signed_in(r) and tenant_of(b.tokens(r)) == ACME,
          f"the first app, which the choice lacks, takes the only one that has it: {page_of(r)}")
    join(pat_id, globex)
    r = b.authorize()
    check(chooser(r) is not None and set(chooser(r)) == {acme["id"], globex["id"]},
          f"with two that have it, the app asks: {page_of(r)} {chooser(r)}")

# a session in which nobody chose: the second app asks, on the cookie path
mia, _ = person("mia", acme, globex)
b = Browser()
first = b.tokens(b.sign_in(mia, matura_tenant=GLOBEX))
r = b.authorize(OTHER)
check(chooser(r) is not None and preselected(r) == globex["id"],
      f"signed in already, a second app still asks, preselecting the one used last: {page_of(r)} {preselected(r)}")
if chooser(r):
    r = choose(b, r, acme["id"])
    check(signed_in(r), f"choosing on the cookie path finishes: {page_of(r)}")
    t = b.tokens(r)
    check(tenant_of(t) == ACME and claims(t)["sid"] == claims(first)["sid"],
          f"in the same Keycloak session: {tenant_of(t)}")
    first = refresh(first)
    check(tenant_of(first) == GLOBEX, f"the first app keeps its organisation: {tenant_of(first)}")

# prompt=none never shows a page
noa, _ = person("noa", acme, globex)
b = Browser()
r = b.authorize(prompt="none")
check(answer(r) == "login_required", f"prompt=none without a session: {page_of(r)}")
b.tokens(b.sign_in(noa, matura_tenant=GLOBEX))
r = b.authorize(OTHER, prompt="none")
check(signed_in(r) and tenant_of(b.tokens(r)) == GLOBEX,
      f"prompt=none, nobody chose: no page, the one used last: {page_of(r)}")
r = b.authorize(prompt="none", matura_tenant="@choose")
check(answer(r) == "interaction_required", f"prompt=none with @choose: {page_of(r)}")
r = b.authorize(prompt="none", matura_tenant="@last")
check(signed_in(r) and tenant_of(b.tokens(r)) == GLOBEX, f"prompt=none with @last: {page_of(r)}")
r = b.authorize(prompt="none", matura_tenant=ACME)
check(signed_in(r) and tenant_of(b.tokens(r)) == ACME, f"prompt=none with a name: {page_of(r)}")
b.tokens(choose(b, b.authorize(matura_tenant="@choose"), globex["id"]))
b.tokens(b.authorize(matura_tenant=ACME))
r = b.authorize(OTHER, prompt="none")
check(signed_in(r) and tenant_of(b.tokens(r)) == GLOBEX,
      f"prompt=none after a choice: that choice: {page_of(r)}")

# @last: no page, today's rule
b = Browser()
r = b.sign_in(noa, matura_tenant="@last")
check(signed_in(r), f"@last shows no page: {page_of(r)}")
t = b.tokens(r)
check(tenant_of(t) == GLOBEX and tenant_of(refresh(t)) == GLOBEX, f"@last gives the one used last: {tenant_of(t)}")

# nobody to be: a person in no organisation gets a token without one
zed, _ = person("zed")
b = Browser()
r = b.sign_in(zed)
check(signed_in(r), f"a person in no organisation sees no page: {page_of(r)}")
t = b.tokens(r)
check("access_token" in t and "tid" not in claims(t), f"and gets a token without tid: {tenant_of(t)}")
r = b.authorize(matura_tenant="@choose")
check(signed_in(r), f"@choose with nothing to choose: {page_of(r)}")

# an agent's organisation is the agent's
agent = must(OWNER.post(f"{MD}/v1/tenants/{acme['id']}/agents", headers={"Idempotency-Key": str(uuid.uuid4())},
                        json={"kind": "agent", "name": f"bot-{RUN}", "grants": [{"app": APP, "role": "reader"}]}))
for wanted in (None, "@choose", GLOBEX):
    got = token({"grant_type": "client_credentials", "client_id": agent["client_id"],
                 "client_secret": agent["client_secret"], **({"matura_tenant": wanted} if wanted else {})})
    check(tenant_of(got) == ACME, f"an agent's token is its organisation's (matura_tenant {wanted}): {tenant_of(got)}")

# through an organisation's own identity provider: the page, with that organisation preselected
idp_realm, domain = f"orgs-idp-{RUN}", f"sso-{RUN}.orgs.e2e.test"
a = admin()
a.post(f"{KC}/admin/realms", json={"realm": idp_realm, "enabled": True, "clients": [{
    "clientId": "matura", "enabled": True, "publicClient": False, "secret": "idp-secret",
    "standardFlowEnabled": True, "redirectUris": [f"{KC}/realms/matura/broker/*"]}]}).raise_for_status()
sue = f"sue@{domain}"
r = a.post(f"{KC}/admin/realms/{idp_realm}/users", json={"username": sue, "email": sue, "emailVerified": True,
           "enabled": True, "firstName": "Sue", "lastName": "Sso",
           "credentials": [{"type": "password", "value": PASSWORD, "temporary": False}]})
r.raise_for_status()
sue_id = kc_user(sue)  # the account the first sign-in through the provider is linked to
sql(f"""INSERT INTO app_user (id, email, email_verified, status, version)
    VALUES ('{sue_id}', '{sue}', true, 'active', nextval('matura_version_seq'));
    UPDATE app_user SET last_tenant_id = '{globex['id']}' WHERE id = '{sue_id}'""")
join(sue_id, globex)
sql(f"""INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version)
    VALUES ('{acme['id']}', '{domain}', 'c', now(), nextval('matura_version_seq'))""")
must(OWNER.post(f"{MD}/v1/tenants/{acme['id']}/sso", headers={"Idempotency-Key": str(uuid.uuid4())}, json={
    "protocol": "oidc", "discovery_url": f"{KC}/realms/{idp_realm}", "client_id": "matura",
    "client_secret": "idp-secret"}))
alias = f"t-{ACME}"
for time_ in ("first", "repeat"):
    b = Browser()
    r = b.password(b.authorize(kc_idp_hint=alias), sue)
    check(chooser(r) is not None and set(chooser(r)) == {acme["id"], globex["id"]},
          f"{time_} sign-in through Acme's provider asks: {page_of(r)}")
    check(preselected(r) == acme["id"], f"{time_}: Acme preselected, whatever was used last: {preselected(r)}")
    if chooser(r):
        r = choose(b, r, globex["id"])
        check(signed_in(r) and tenant_of(b.tokens(r)) == GLOBEX, f"{time_}: and the person may pick the other: {page_of(r)}")
b = Browser()
r = b.password(b.authorize(kc_idp_hint=alias, matura_tenant=ACME), sue)
check(signed_in(r) and tenant_of(b.tokens(r)) == ACME, f"discovery that names the organisation asks nothing: {page_of(r)}")

# an organisation that requires a second factor trusts the sessions its own identity provider opened, and no other
OWNER = api(owner)  # the portal's tokens live five minutes
strict = organisation("strict", "Strict")
join(sue_id, strict)
for org in (strict, acme):
    must(OWNER.put(f"{MD}/v1/tenants/{org['id']}/security-policy", json={"require_mfa": True}))
b = Browser()
r = b.password(b.authorize(kc_idp_hint=alias, matura_tenant=ACME), sue)
t = b.tokens(r)
check(tenant_of(t) == ACME and claims(t).get("acr") == "1",
      f"through Acme's own provider, Acme's second-factor rule is the provider's to keep: {tenant_of(t)}")
refused = refresh(t, matura_tenant=strict["slug"])
check(refused.get("error_description") == "mfa_required",
      f"switching from there into another organisation that requires one is refused: {refused}")
check(tenant_of(refresh(t, matura_tenant=GLOBEX)) == GLOBEX, "and into one that does not, allowed")
must(OWNER.put(f"{MD}/v1/tenants/{acme['id']}/security-policy", json={"require_mfa": False}))
must(OWNER.delete(f"{MD}/v1/tenants/{acme['id']}/sso"))
admin().delete(f"{KC}/admin/realms/{idp_realm}")

# --- the second factor at every token issue (T3) ------------------------------------------------------------------------
val, val_id = person("val", acme)
b = Browser()
t = b.tokens(b.sign_in(val))
check(tenant_of(t) == ACME and claims(t)["acr"] == "1", f"a password session: {tenant_of(t)}")
join(val_id, strict)  # joined during the session, which never gave a second factor
refused = refresh(t, matura_tenant=strict["slug"])
check(refused.get("error") == "access_denied" and refused.get("error_description") == "mfa_required",
      f"switching into an organisation that requires a second factor is refused: {refused}")
t = refresh(t)
check(tenant_of(t) == ACME, f"the old refresh token still works: {tenant_of(t)}")
r = b.authorize(matura_tenant=strict["slug"])
check(signed_in(r) and b.tokens(r).get("error_description") == "mfa_required",
      f"a redirect that names it without acr_values gets no token either: {page_of(r)}")
r = b.authorize(OTHER)
check(chooser(r) is not None, f"a second app asks: {page_of(r)}")
if chooser(r):
    got = b.tokens(choose(b, r, strict["id"]))
    check(got.get("error_description") == "mfa_required", f"choosing it on the page gets no token either: {got}")
# a step-up that is started and left gives nothing
r = b.authorize(acr_values="2", matura_tenant=strict["slug"])
check(field(r, "totpSecret") is not None, f"acr_values=2 asks for a second factor: {page_of(r)}")
refused = refresh(t, matura_tenant=strict["slug"])
check(refused.get("error_description") == "mfa_required", f"abandoning the enrolment changes nothing: {refused}")
r = b.authorize(acr_values="2", matura_tenant=strict["slug"])
secret, r = enrol(b, r)
check(signed_in(r), f"the step-up finishes: {page_of(r)}")
t2 = b.tokens(r)
check(tenant_of(t2) == strict["slug"] and claims(t2)["acr"] == "2", f"and the token is issued: {tenant_of(t2)}")
t2 = refresh(refresh(t2, matura_tenant=ACME), matura_tenant=strict["slug"])
check(tenant_of(t2) == strict["slug"], f"switching away and back needs nothing more: {tenant_of(t2)}")
r = b.authorize(OTHER, matura_tenant=ACME)
other = b.tokens(r)
other = refresh(other, OTHER, matura_tenant=strict["slug"])
check(tenant_of(other) == strict["slug"], f"another app of the same session may switch into it: {tenant_of(other)}")
# a client whose own sign-in was at level 1, switching after the session stepped up elsewhere
ned, ned_id = person("ned", acme)
b = Browser()
low = b.tokens(b.sign_in(ned))
join(ned_id, strict)
check(refresh(low, matura_tenant=strict["slug"]).get("error_description") == "mfa_required", "refused before")
_, r = enrol(b, b.authorize(OTHER, acr_values="2", matura_tenant=ACME))
b.client = OTHER
check(signed_in(r), f"the second app steps up: {page_of(r)}")
switched = refresh(low, matura_tenant=strict["slug"])
check(tenant_of(switched) == strict["slug"], f"the factor counts for the session: {tenant_of(switched)}")

# the password grant with a one-time code is a sign-in with a second factor
a = admin()
cid = a.get(f"{KCA}/clients", params={"clientId": APP}).json()[0]["id"]
a.put(f"{KCA}/clients/{cid}", json={"clientId": APP, "directAccessGrantsEnabled": True}).raise_for_status()
time.sleep(31 - time.time() % 30)  # a code may be used only once
grant = token({"client_id": APP, "grant_type": "password", "username": val, "password": PASSWORD, "totp": totp(secret),
               "scope": "openid"})
check(tenant_of(grant) == strict["slug"], f"password grant with a one-time code: {tenant_of(grant)}")
check(tenant_of(refresh(grant)) == strict["slug"], "and its refresh")
grant = token({"client_id": APP, "grant_type": "password", "username": val, "password": PASSWORD, "scope": "openid"})
check("access_token" not in grant, f"none without the code: {grant.get('error_description')}")
a.put(f"{KCA}/clients/{cid}", json={"clientId": APP, "directAccessGrantsEnabled": False}).raise_for_status()

print("ALL PASS" if ok else "SOME FAILED")
sys.exit(0 if ok else 1)
