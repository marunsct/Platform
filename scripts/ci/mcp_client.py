# SPDX-License-Identifier: Apache-2.0
"""An outside MCP client, scripted: it finds the authorisation server's metadata, registers itself or names the address
of its own metadata document as its client id, sends a person through the browser sign-in with PKCE, and gets tokens for
a resource. scripts/ci/mcp_probe.py uses it. Python's standard library only.
"""
import base64
import hashlib
import html.parser
import http.cookiejar
import json
import secrets
import urllib.error
import urllib.parse
import urllib.request


class Forms(html.parser.HTMLParser):
    """A page's forms, as (action, fields, buttons), and its text."""

    def __init__(self, page):
        super().__init__()
        self.forms, self.words, self.quiet = [], [], 0
        self.feed(page)

    def handle_starttag(self, tag, attrs):
        a = dict(attrs)
        if tag == "form":
            self.forms.append((a.get("action") or "", {}, []))
        elif tag in ("input", "button") and a.get("name") and self.forms:
            _, fields, buttons = self.forms[-1]
            if a.get("type") == "submit" or tag == "button":
                buttons.append((a["name"], a.get("value") or ""))
            elif a.get("type") not in ("checkbox", "radio") or "checked" in a:
                fields[a["name"]] = a.get("value") or ""
        self.quiet += tag in ("script", "style")

    def handle_endtag(self, tag):
        self.quiet -= tag in ("script", "style")

    def handle_data(self, data):
        if not self.quiet and data.strip():
            self.words.append(" ".join(data.split()))

    def text(self):
        return " ".join(self.words)


class Answer:
    """What a request ended with: the status, the address (of a redirect away: where to), the headers and the body."""

    def __init__(self, status, url, headers, body):
        self.status, self.url, self.headers, self.body = status, url, headers, body

    def json(self):
        try:
            return json.loads(self.body)
        except ValueError:
            return {}

    def said(self, limit=240):
        """The error in the body, or the start of the page's text."""
        got = self.json()
        if isinstance(got, dict) and got:
            said = ": ".join(str(got[k]) for k in ("error", "error_description", "errorMessage") if got.get(k))
            return (said or json.dumps(got))[:limit]
        return (Forms(self.body).text() if "<" in self.body else self.body)[:limit]


class Http:
    """Requests with cookies of their own that follow redirects only within one host."""

    def __init__(self, base):
        host = urllib.parse.urlsplit(base).netloc

        class Stay(urllib.request.HTTPRedirectHandler):
            def redirect_request(self, req, fp, code, msg, headers, newurl):
                if urllib.parse.urlsplit(newurl).netloc != host:
                    return None
                return super().redirect_request(req, fp, code, msg, headers, newurl)

            def http_error_302(self, req, fp, code, msg, headers):
                # urllib refuses to go to a private scheme by raising; here that is an answer like any other
                to = headers.get("Location") or ""
                if urllib.parse.urlsplit(to).scheme not in ("http", "https", ""):
                    return None
                return super().http_error_302(req, fp, code, msg, headers)

            http_error_301 = http_error_303 = http_error_307 = http_error_308 = http_error_302

        # Keycloak without TLS marks no cookie as secure; should it do so, this browser still sends it back
        policy = http.cookiejar.DefaultCookiePolicy(secure_protocols=("https", "http"))
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), Stay, urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar(policy)))

    def ask(self, url, form=None, body=None, method=None, token=None, headers=None):
        headers = dict(headers or {})
        data = None
        if form is not None:
            data = urllib.parse.urlencode(form).encode()
        elif body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if token:
            headers["Authorization"] = "Bearer " + token
        req = urllib.request.Request(url, data, headers, method=method)
        try:
            with self.opener.open(req, timeout=60) as res:
                return Answer(res.status, res.geturl(), res.headers, res.read().decode(errors="replace"))
        except urllib.error.HTTPError as err:
            to = err.headers.get("Location") if err.code // 100 == 3 else None
            return Answer(err.code, to or url, err.headers, err.read().decode(errors="replace"))


def claims(token):
    """The payload of a JWT, unchecked; None for anything else."""
    parts = (token or "").split(".")
    if len(parts) != 3:
        return None
    return json.loads(base64.urlsafe_b64decode(parts[1] + "=" * (-len(parts[1]) % 4)))


def metadata(issuer):
    """The authorisation server's metadata by well-known address: OpenID Connect's, and RFC 8414's two forms."""
    at = urllib.parse.urlsplit(issuer)
    root = f"{at.scheme}://{at.netloc}"
    return {url: Http(issuer).ask(url) for url in (
        f"{issuer}/.well-known/openid-configuration",
        f"{issuer}/.well-known/oauth-authorization-server",
        f"{root}/.well-known/oauth-authorization-server{at.path}")}


def registration(name, redirect_uris, **more):
    """The body a program registers itself with (RFC 7591), as public MCP clients send it."""
    return {"client_name": name, "redirect_uris": redirect_uris, "grant_types": ["authorization_code", "refresh_token"],
            "response_types": ["code"], "token_endpoint_auth_method": "none", **more}


class SignIn:
    """One browser at one client: the authorisation request, the pages it shows, and the tokens after it."""

    def __init__(self, issuer, client_id, redirect_uri, secret=None):
        self.issuer, self.client_id, self.redirect_uri, self.secret = issuer, client_id, redirect_uri, secret
        self.http, self.verifier, self.pages = Http(issuer), secrets.token_urlsafe(48), []

    def start(self, pkce=True, **more):
        """Sends the authorisation request; more: further parameters. Gives the first page or the redirect back."""
        query = {"client_id": self.client_id, "redirect_uri": self.redirect_uri, "response_type": "code",
                 "scope": "openid", "state": "s", **more}
        if pkce:
            digest = hashlib.sha256(self.verifier.encode()).digest()
            query |= {"code_challenge": base64.urlsafe_b64encode(digest).rstrip(b"=").decode(),
                      "code_challenge_method": "S256"}
        self.at = self.http.ask(f"{self.issuer}/protocol/openid-connect/auth?" + urllib.parse.urlencode(query))
        return self.at

    def back(self):
        """The parameters the client was sent back with; None while the browser is still at the server."""
        if urllib.parse.urlsplit(self.at.url).netloc == urllib.parse.urlsplit(self.issuer).netloc:
            return None
        got = urllib.parse.parse_qs(urllib.parse.urlsplit(self.at.url).query)
        return {k: v[0] for k, v in got.items()}

    def asks_password(self):
        return any("password" in fields for _, fields, _ in Forms(self.at.body).forms)

    def finish(self, user, password, tenant=None):
        """Answers the pages until the client is sent back; self.pages names them. Raises on a page it does not know."""
        for _ in range(8):
            back = self.back()
            if back is not None:
                return back
            page = Forms(self.at.body)
            for action, fields, buttons in page.forms:
                named = dict(buttons)
                if "password" in fields:
                    self.pages.append("password")
                    fields |= {"username": user, "password": password}
                elif "accept" in named:
                    self.pages.append("Keycloak's consent page")
                    fields["accept"] = named["accept"]
                elif "tenant" in named:
                    self.pages.append("Matura's page (a required action)")
                    fields["tenant"] = tenant or named["tenant"]
                else:
                    continue
                self.at = self.http.ask(urllib.parse.urljoin(self.at.url, action), form=fields)
                break
            else:
                raise RuntimeError(f"a page the client does not know ({self.at.status}): {self.at.said()}")
        raise RuntimeError("the sign-in does not end; pages: " + ", ".join(self.pages))

    def token(self, **form):
        """A token request of this client; more: the grant's fields."""
        form = {"client_id": self.client_id, **form}
        if self.secret:
            form["client_secret"] = self.secret
        return self.http.ask(f"{self.issuer}/protocol/openid-connect/token", form=form)

    def exchange(self, code, **more):
        return self.token(grant_type="authorization_code", code=code, redirect_uri=self.redirect_uri,
                          code_verifier=self.verifier, **more)

    def refresh(self, refresh_token, **more):
        return self.token(grant_type="refresh_token", refresh_token=refresh_token, **more)
