# SPDX-License-Identifier: Apache-2.0
"""Fills the development stack of scripts/ci/adopt.sh through its API: an app with a client in Keycloak and a webhook (whose
secret is stored sealed), and an organisation for each of two people.

    adopt_seed.py <maturad> <manifest> <state file> <state file>     prints the webhook's id
"""
import json
import sys
import urllib.error
import urllib.request

maturad, manifest = sys.argv[1:3]
tokens = [json.load(open(path, encoding="utf-8"))["token"] for path in sys.argv[3:5]]


def call(token, method, path, body=None):
    req = urllib.request.Request(maturad + path, json.dumps(body).encode() if body is not None else None, method=method,
                                 headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=60) as res:
            return json.loads(res.read() or b"null")
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path}: {err.code} {err.read().decode(errors='replace')[:500]}")


with open(manifest, encoding="utf-8") as f:
    app = json.load(f)
call(tokens[0], "PUT", f"/admin/v1/apps/{app['slug']}", app)
hook = call(tokens[0], "POST", f"/admin/v1/apps/{app['slug']}/webhooks", {"url": "http://172.17.0.1:7777/hook"})
for token, slug in zip(tokens, ("acme", "beta")):
    tenant = call(token, "POST", "/v1/tenants", {"slug": slug, "name": slug.capitalize()})
    call(token, "PUT", f"/v1/tenants/{tenant['id']}/apps/{app['slug']}")
print(hook["id"])
