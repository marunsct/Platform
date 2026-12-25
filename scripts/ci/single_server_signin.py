# SPDX-License-Identifier: Apache-2.0
"""Signs an operator in at the single server through its proxy, as a browser would, and calls the operator API.

    single_server_signin.py <authority's certificate> <host> <login host> <state file> [<email> <first password>]

With an address and a first password it chooses a new password, sets up a second factor, saves the recovery codes and
keeps both in the state file (mode 600), with the access token. Without them it signs in again with what the state file
holds. Python only. A host may be a whole address (http://localhost:6001) and the certificate "-": a development stack.
SIGNIN_CLIENT and SIGNIN_CALLBACK sign in to an app instead, and check who issued its token.
"""
import base64
import hashlib
import hmac
import html.parser
import http.cookiejar
import json
import os
import re
import secrets
import ssl
import struct
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

authority, host, login, state_file = sys.argv[1:5]
if len(sys.argv) > 5:
    state = {"email": sys.argv[5], "password": sys.argv[6], "next": secrets.token_urlsafe(18)}
else:
    with open(state_file, encoding="utf-8") as f:
        state = json.load(f)
host, login = (name if "://" in name else "https://" + name for name in (host, login))
client = os.environ.get("SIGNIN_CLIENT", "matura-console")
callback = os.environ.get("SIGNIN_CALLBACK", f"{host}/portal/callback")
realm = f"{login}/realms/matura/protocol/openid-connect"


class Forms(html.parser.HTMLParser):
    """The page's forms with their fields, and its text."""

    def __init__(self, page):
        super().__init__()
        self.forms, self.words, self.quiet = [], [], 0
        self.feed(page)

    def handle_starttag(self, tag, attrs):
        a = dict(attrs)
        if tag == "form":
            self.forms.append((a.get("action") or "", {}))
        elif tag == "input" and a.get("name") and self.forms:
            self.forms[-1][1][a["name"]] = a.get("value") or ""
        self.quiet += tag in ("script", "style")

    def handle_endtag(self, tag):
        self.quiet -= tag in ("script", "style")

    def handle_data(self, data):
        if not self.quiet and data.strip():
            self.words.append(data.strip())


class Stop(urllib.request.HTTPRedirectHandler):
    """Follows redirects up to the one back to the portal."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if newurl.startswith(callback):
            return None
        return super().redirect_request(req, fp, code, msg, headers, newurl)


browser = urllib.request.build_opener(
    urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(
        context=ssl.create_default_context(cafile=None if authority == "-" else authority)),
    # Keycloak's cookies are Secure on http://localhost too, where browsers send them all the same
    urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar(http.cookiejar.DefaultCookiePolicy(
        secure_protocols=("https", "http") if login.startswith("http://localhost") else ("https",)))), Stop)


def ask(url, data=None, headers=None):
    """The answer's status, address (of a redirect: where to) and body."""
    body = urllib.parse.urlencode(data).encode() if data is not None else None
    try:
        with browser.open(urllib.request.Request(url, body, headers or {}), timeout=60) as res:
            return res.status, res.geturl(), res.read().decode(errors="replace")
    except urllib.error.HTTPError as err:
        return err.code, err.headers.get("Location") or url, err.read().decode(errors="replace")


def code(secret):
    digest = hmac.new(secret.encode(), struct.pack(">Q", int(time.time() // 30)), hashlib.sha1).digest()
    at = digest[-1] & 15
    return "%06d" % ((struct.unpack(">I", digest[at:at + 4])[0] & 0x7FFFFFFF) % 1000000)


verifier = secrets.token_urlsafe(48)
challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
status, url, page = ask(f"{realm}/auth?" + urllib.parse.urlencode({
    "client_id": client, "redirect_uri": callback, "response_type": "code", "scope": "openid", "state": "x",
    "code_challenge": challenge, "code_challenge_method": "S256"}))
for _ in range(10):
    if url.startswith(callback):
        break
    found = Forms(page)
    named = [(action, fields) for action, fields in found.forms if fields.keys() & {
        "password", "password-new", "totpSecret", "generatedRecoveryAuthnCodes", "otp"}]
    if not named:
        sys.exit(f"an unexpected page ({status}, {urllib.parse.urlsplit(url).path}): {' '.join(found.words)[:600]}")
    action, fields = named[0]
    if "password-new" in fields:
        step, more = "a new password", {"password-new": state["next"], "password-confirm": state["next"]}
        state["password"] = state["next"]
    elif "totpSecret" in fields:
        state["totp"] = fields["totpSecret"]
        step, more = "a second factor", {"totp": code(state["totp"]), "userLabel": "phone"}
    elif "generatedRecoveryAuthnCodes" in fields:
        step, more = "recovery codes", {"userLabel": "codes"}
    elif "otp" in fields:
        time.sleep(31 - time.time() % 30)  # a code is good for one sign-in: wait for a new one
        step, more = "the second factor", {"otp": code(state["totp"])}
    else:
        step, more = "the password", {"username": state["email"], "password": state["password"]}
    print("  asked for", step)
    status, url, page = ask(urllib.parse.urljoin(url, action), {**fields, **more})
else:
    sys.exit("the sign-in does not end: " + " ".join(Forms(page).words)[:600])

answer = urllib.parse.parse_qs(urllib.parse.urlsplit(url).query)
if "code" not in answer:
    sys.exit(f"signed in without a code: {sorted(answer)} {answer.get('error_description')}")
status, _, body = ask(f"{realm}/token", {"grant_type": "authorization_code", "client_id": client,
                                         "code": answer["code"][0], "redirect_uri": callback, "code_verifier": verifier})
if status != 200:
    sys.exit(f"no token: {status} {re.sub(r'ey[A-Za-z0-9_.-]+', '…', body)[:300]}")
token = json.loads(body)["access_token"]
if client != "matura-console":
    claims = json.loads(base64.urlsafe_b64decode(token.split(".")[1] + "=="))
    if claims["iss"] != f"{login}/realms/matura" or claims["aud"] != client or not claims.get("tid"):
        sys.exit(f"a token for {client} from {claims['iss']} for {claims['aud']}, organisation {claims.get('tid')}")
    print(f"  signed in to {client}: its token is from {claims['iss']}")
    sys.exit()
state["token"] = token
with open(os.open(state_file, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "w", encoding="utf-8") as f:
    json.dump(state, f)
status, _, body = ask(f"{host}/admin/v1/tenants", headers={"Authorization": "Bearer " + token})
if status != 200:
    sys.exit(f"GET /admin/v1/tenants: {status} {body[:300]}")
print("  signed in, and GET /admin/v1/tenants answers 200")
