# SPDX-License-Identifier: Apache-2.0
"""What the proxy of the single server publishes (deploy/compose/Caddyfile), against the running stack.

    test_caddy.py <authority's certificate> <host> <login host>                    everybody may reach the operator API
    test_caddy.py <authority's certificate> <host> <login host> --operators-fenced nobody here may

Requests go to this machine with the path sent exactly as written. The list of disguised paths is that of
deploy/test_ingress.py: each starts like a published path and tries to end in the administrator's realm.
"""
import http.client
import re
import socket
import ssl
import sys

authority, host, login = sys.argv[1:4]
fenced = "--operators-fenced" in sys.argv
trust = ssl.create_default_context(cafile=authority)
failures, asked = [], 0


def get(name, path, method="GET", headers=None):
    global asked
    asked += 1
    c = http.client.HTTPSConnection(name, timeout=30)
    c.sock = trust.wrap_socket(socket.create_connection(("127.0.0.1", 443), timeout=30), server_hostname=name)
    c.request(method, path, headers=headers or {})
    res = c.getresponse()
    return res.status, res.getheader("Location") or "", res.read().decode(errors="replace")


def expect(ok, what):
    if not ok:
        failures.append(what)


r, well_known = "/realms/matura", "master/.well-known/openid-configuration"
status, _, body = get(login, f"{r}/.well-known/openid-configuration", headers={"X-Forwarded-Host": "elsewhere.test"})
expect(status == 200 and f'"issuer":"https://{login}{r}"' in body.replace(" ", ""), f"discovery: {status} {body[:200]}")
expect("elsewhere.test" not in body, "discovery repeats a forwarded host that a visitor made up")
expect(get(login, r)[0] == 200, "the realm's own address is not published")
status, _, page = get(login, f"{r}/protocol/openid-connect/auth?client_id=matura-console&response_type=code&scope=openid"
                      "&code_challenge_method=S256&code_challenge=47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU"
                      f"&redirect_uri=https%3A%2F%2F{host}%2Fportal%2Fcallback")
styles = re.findall(r'(/resources/[^"]+\.css)"', page)
expect(status == 200 and styles, f"the sign-in page: {status}")
for path in styles[:2]:
    expect(get(login, path)[0] == 200, f"not published: {path}")

closed = ["/", "/realms", "/realms/", "/realms/master", "/realms/master/", f"/realms/{well_known}",
          "/realms/master/protocol/openid-connect/token", "/realms/master/account/", f"{r}2", f"{r}x", f"{r}-other/account",
          "/realms/MATURA", "/realms/MATURA/account", "/admin", "/admin/", "/admin/master/console/", "/admin/realms/matura",
          "/resourcesx", "/metrics", "/health", "/health/ready", "/js/keycloak.js", "/.well-known/openid-configuration"]
disguised = [f"{r}/{up}{well_known}" for up in (
    "../", "%2e%2e/", "%2E%2E/", ".%2e/", "./../", "..;/", "..;x=1/", ".;/../", "..//", "/../../", "protocol/../../",
    "%2e/%2e%2e/", "..%2f", "%2e%2e%2f", "..%5c", "..\\", "%252e%252e/", "%c0%ae%c0%ae/", "..%00/")]
disguised += [f"/resources/{up}realms/{well_known}" for up in ("../", "%2e%2e/", "..;/", "/../", "..%2f")]
disguised += [f"//realms/{well_known}", f"/realms//{well_known}", f"/%72ealms/{well_known}", "/resources/../admin/master/console/"]
for path in closed + disguised:
    status, location, body = get(login, path)
    expect(status in (400, 404) and "realms/master" not in body + location, f"{login}{path}: {status} {location} {body[:100]!r}")

expect(get(host, "/healthz/ready")[0] == 204, "Matura is not ready")
expect(get(host, "/portal/")[0] == 200, "the portal is not published")
for path in ("/internal/v1/token-context", "/internal/v1/../v1/token-context", "/metrics"):
    for method in ("GET", "POST"):
        status = get(host, path, method)[0]
        expect(status in (301, 307, 308, 400, 404, 405) and not (path.endswith("v1/token-context") and ".." not in path and status != 404),
               f"{method} {host}{path}: {status}")
operators = ["/admin/v1/tenants", "/portal/operator", "/portal/operator/tenants"]
if fenced:
    for path in operators + ["/admin", "/%61dmin/v1/tenants", "/ADMIN/v1/tenants", "/portal/%6fperator"]:
        status = get(host, path, headers={"X-Forwarded-For": "203.0.113.7", "X-Real-IP": "203.0.113.7"})[0]
        expect(status == 403, f"{host}{path} from an address that is not an operator's: {status}")
    for path in ("//admin/v1/tenants", "/portal/../admin/v1/tenants", "/portal/%2e%2e/admin/v1/tenants", "/admin%2fv1/tenants", "/;/admin/v1/tenants"):
        status = get(host, path)[0]
        expect(status in (400, 403, 404) or 300 <= status < 400, f"{host}{path} from an address that is not an operator's: {status}")
else:
    expect(get(host, operators[0])[0] == 401, "the operator API without a token does not answer 401")
    expect(get(host, operators[1])[0] == 200, "the operator pages are not published")

plain = http.client.HTTPConnection("127.0.0.1", 80, timeout=30)
plain.request("GET", "/portal/", headers={"Host": host})
res = plain.getresponse()
expect(res.status in (301, 308) and (res.getheader("Location") or "").startswith(f"https://{host}/"), f"port 80: {res.status}")

for f in failures:
    print("FAIL ", f)
print(f"{asked} requests, {len(failures)} failures")
sys.exit(1 if failures else 0)
