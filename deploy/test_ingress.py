# SPDX-License-Identifier: Apache-2.0
"""What the chart's ingress publishes of Keycloak (deploy/test.sh).

    test_ingress.py <rendered ingress> <realm>                     which paths the rules let through
    test_ingress.py <rendered ingress> <realm> <Keycloak URL>      the same, and against that Keycloak

Controllers differ in how they read a Prefix path: by whole path elements, as Kubernetes defines it, or as plain
text. What signing in needs must pass both readings and the administrator realm neither. A controller may also forward
a path it never normalised, so against a real Keycloak every disguised path that gets past the text reading must be
refused by Keycloak itself.
"""
import html
import http.client
import json
import re
import sys
import urllib.parse

doc, realm = open(sys.argv[1]).read(), sys.argv[2]
keycloak = doc.split('- host: "login.example.com"', 1)[1]
rules = [(p.strip('"'), kind) for p, kind in re.findall(r"- path: (\S+)\n +pathType: (\w+)", keycloak)]
failures = []


def by_elements(path):
    def under(prefix):
        want = [e for e in prefix.split("/") if e]
        return [e for e in path.split("/") if e][: len(want)] == want
    return any(path == p if kind == "Exact" else under(p) for p, kind in rules)


def as_text(path):
    return any(path == p if kind == "Exact" else path.startswith(p) for p, kind in rules)


def expect(ok, what):
    if not ok:
        failures.append(what)


r = f"/realms/{realm}"
needed = [r, *(r + p for p in (
    "/", "/.well-known/openid-configuration", "/.well-known/uma2-configuration",
    "/protocol/openid-connect/auth", "/protocol/openid-connect/token", "/protocol/openid-connect/certs",
    "/protocol/openid-connect/userinfo", "/protocol/openid-connect/logout", "/protocol/openid-connect/token/introspect",
    "/protocol/openid-connect/revoke", "/protocol/openid-connect/auth/device", "/device",
    "/protocol/openid-connect/login-status-iframe.html", "/protocol/saml", "/protocol/saml/descriptor",
    "/broker/google/endpoint", "/broker/acme-saml/endpoint", "/broker/acme-saml/endpoint/descriptor",
    "/login-actions/action-token", "/login-actions/authenticate", "/login-actions/required-action",
    "/login-actions/registration", "/login-actions/reset-credentials", "/account", "/account/")),
    "/resources/abc12/login/keycloak.v2/css/styles.css"]
for path in needed:
    expect(by_elements(path) and as_text(path), f"not published: {path}")

closed = ["/", "/realms", "/realms/", "/realms/master", "/realms/master/", "/realms/master/.well-known/openid-configuration",
          "/realms/master/protocol/openid-connect/token", "/realms/master/account/", f"{r}x", f"{r}-other/account",
          "/realms/" + realm.swapcase(), "/admin", "/admin/", "/admin/master/console/", f"/admin/realms/{realm}",
          "/resourcesx", "/metrics", "/health", "/js/keycloak.js", "/.well-known/openid-configuration"]
for path in closed:
    expect(not by_elements(path) and not as_text(path), f"published: {path}")

# each starts like a published path and tries to end in the administrator realm
well_known = "master/.well-known/openid-configuration"
disguised = [f"{r}/{up}{well_known}" for up in (
    "../", "%2e%2e/", "%2E%2E/", ".%2e/", "./../", "..;/", "..;x=1/", ".;/../", "..//", "/../../", "protocol/../../",
    "%2e/%2e%2e/", "..%2f", "%2e%2e%2f", "..%5c", "..\\", "%252e%252e/", "%c0%ae%c0%ae/", "..%00/")]
disguised += [f"/resources/{up}realms/{well_known}" for up in ("../", "%2e%2e/", "..;/", "/../", "..%2f")]


def get(base, path, data=None):
    """One request with the path sent exactly as given, redirects not followed."""
    u = urllib.parse.urlsplit(base)
    c = http.client.HTTPConnection(u.hostname, u.port, timeout=20)
    c.request("POST" if data else "GET", path, body=data,
              headers={"Content-Type": "application/x-www-form-urlencoded"} if data else {})
    res = c.getresponse()
    return res.status, dict((k.lower(), v) for k, v in res.getheaders()), res.read().decode(errors="replace")


if len(sys.argv) > 3:
    base = sys.argv[3].rstrip("/")
    status, _, body = get(base, f"/realms/{well_known}")
    expect(status == 200 and "/realms/master" in body, "control: this Keycloak does not serve its master realm")
    for path in disguised:
        expect(as_text(path), f"control: {path} would not get past an ingress at all")
        status, headers, body = get(base, path)
        expect(status in (400, 404) and "realms/master" not in body + headers.get("location", ""),
               f"Keycloak answered {status} to {path}")

    def published(url, source):
        """An address Keycloak hands out, as a path on this host; checked against the rules."""
        u = urllib.parse.urlsplit(urllib.parse.urljoin(base + "/", html.unescape(url)))
        if f"{u.scheme}://{u.netloc}" != base:
            return None
        expect(by_elements(u.path) and as_text(u.path), f"{source} refers to {u.path}, which is not published")
        return u.path + ("?" + u.query if u.query else "")

    status, _, body = get(base, f"{r}/.well-known/openid-configuration")
    expect(status == 200, f"discovery: {status}")
    found = json.loads(body)
    addresses = [v for v in [*found.values(), *found.get("mtls_endpoint_aliases", {}).values()]
                 if isinstance(v, str) and v.startswith("http")]
    expect(len(addresses) > 8, "control: discovery lists too few addresses")
    for address in addresses:
        published(address, "discovery")
    status, _, body = get(base, f"{r}/protocol/saml/descriptor")
    expect(status == 200, f"SAML descriptor: {status}")
    for address in re.findall(r'(?:Location|entityID)="([^"]+)"', body):
        published(address, "the SAML descriptor")

    sign_in = (f"{r}/protocol/openid-connect/auth?client_id=matura-console&response_type=code&scope=openid"
               "&code_challenge_method=S256&code_challenge=47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU"
               "&redirect_uri=https%3A%2F%2Fid.example.com%2Fportal%2Fcallback")
    for page, name in ((sign_in, "the sign-in page"), (f"{r}/account/", "the account console")):
        status, _, body = get(base, page)
        expect(status == 200, f"{name}: {status}")
        links = re.findall(r'(?:href|src|action)="([^"#]+)"', body)
        links += re.findall(r'"((?:%s)?/(?:resources|realms|admin)/[^"]*)"' % re.escape(base), body)
        files = 0
        for link in links:
            path = published(link, name)
            if path and path.startswith("/resources/") and re.search(r"\.(css|js|png|svg|ico)$", path):
                files += 1
                expect(get(base, path)[0] == 200, f"{name}: {path} is not served")
            elif path and not path.startswith("/resources/"):     # not a folder the page builds file names on
                expect(get(base, path)[0] != 404, f"{name}: {path} answers 404")
        expect(files > 0, f"control: {name} refers to no file under /resources")
    # reached, whatever Keycloak then says about the missing session or token
    for path, data in ((f"{r}", None), (f"{r}/protocol/openid-connect/token", "grant_type=password"),
                       (f"{r}/broker/google/endpoint?state=x", None), (f"{r}/login-actions/action-token?key=x", None),
                       (f"{r}/protocol/saml", "SAMLRequest=x")):
        status, _, body = get(base, path, data)
        expect(status != 404 and "Request path" not in body, f"{path}: {status}")

for f in failures:
    print(f, file=sys.stderr)
sys.exit(1 if failures else 0)
