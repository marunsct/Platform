# SPDX-License-Identifier: Apache-2.0
"""deploy/test.sh --live: keycloak/update_realm.py brings a realm imported from the previous release's file up to date.

    python3 -I deploy/test_realm_update.py <Keycloak URL> <old realm> <fresh realm> <keycloak/update_realm.py>

KC_ADMIN_USER and KC_ADMIN_PASSWORD sign in to the master realm. It runs the script without --apply (exit 3, nothing
changed), with it (each change printed), and twice more (exit 0, nothing to do); then it compares the flows the script
made, and the one it changed, with the same flows of the fresh realm, execution by execution (order, kind,
requirement, settings), and the sign-in theme and the portal client's redirect URIs (the agent consent page among
them) with the fresh realm's. Exit status 0 when all of that holds.
"""
import json
import os
import subprocess
import sys
import urllib.parse
import urllib.request

url, old, fresh, script = sys.argv[1:5]
FLOWS = ["matura social first login", "matura sso operator"]
failed = []


def check(cond, what):
    print(("ok    " if cond else "FAIL  ") + what)
    if not cond:
        failed.append(what)


def run(*args):
    p = subprocess.run([sys.executable, "-I", "-B", script, "--url", url, "--realm", old, *args], capture_output=True,
                       text=True, timeout=300)
    return p.returncode, p.stdout + p.stderr


def token():
    form = urllib.parse.urlencode({"grant_type": "password", "client_id": "admin-cli",
                                   "username": os.environ["KC_ADMIN_USER"],
                                   "password": os.environ["KC_ADMIN_PASSWORD"]}).encode()
    with urllib.request.urlopen(url + "/realms/master/protocol/openid-connect/token", form, timeout=30) as res:
        return json.load(res)["access_token"]


def get(realm, path):
    req = urllib.request.Request(f"{url}/admin/realms/{realm}{path}", headers={"Authorization": "Bearer " + token()})
    with urllib.request.urlopen(req, timeout=30) as res:
        return json.load(res)


def shape(realm, flow):
    """The flow as a list of what decides a sign-in: depth, order, kind, requirement and the settings of each step."""
    out = []
    for e in get(realm, f"/authentication/flows/{urllib.parse.quote(flow, safe='')}/executions"):
        cfg = None
        if e.get("authenticationConfig"):
            c = get(realm, f"/authentication/config/{e['authenticationConfig']}")
            cfg = (c.get("alias"), c.get("config"))
        out.append((e["level"], e["index"], e.get("providerId") if not e.get("authenticationFlow")
                    else "flow:" + e["displayName"], e["requirement"], cfg))
    return out


code, out = run()
check(code == 3, f"without --apply, the old realm has changes pending (exit {code})")
check("Nothing was changed" in out and "matura social first login" in out and "matura sso operator" in out
      and "sign-in theme" in out and "/agents/consent" in out,
      "and it says which: " + out.strip().replace("\n", " | ")[:300])
check(all(f["alias"] != "matura social first login" for f in get(old, "/authentication/flows"))
      and not get(old, "").get("loginTheme"), "and changes nothing")

code, out = run("--apply")
check(code == 0 and out.count("done:") == 4, f"--apply makes all four changes (exit {code}): " + out.strip()[-400:])

for args in ([], ["--apply"]):
    code, out = run(*args)
    check(code == 0 and "up to date" in out and "changing:" not in out,
          f"run again{' with --apply' if args else ''}: nothing to do (exit {code}): {out.strip()[-200:]}")

for flow in FLOWS:
    a, b = shape(old, flow), shape(fresh, flow)
    check(a == b, f'"{flow}" is the same as in a fresh import' + ("" if a == b else f":\n  updated {a}\n  fresh   {b}"))
def console(realm):
    return next(c for c in get(realm, "/clients?clientId=matura-console"))


theme_old, theme_fresh = get(old, "").get("loginTheme"), get(fresh, "").get("loginTheme")
check(theme_old == theme_fresh == "matura", f"the sign-in theme is Matura's, as in a fresh import ({theme_old})")
uris_old, uris_fresh = sorted(console(old)["redirectUris"]), sorted(console(fresh)["redirectUris"])
check(uris_old == uris_fresh and any(u.endswith("/agents/consent") for u in uris_old),
      f"the portal client's redirect URIs, the agent consent page among them, are a fresh import's: {uris_old}")
check(all(not f["alias"].endswith(" incomplete") for f in get(old, "/authentication/flows")),
      "no half-made flow is left")
sys.exit(1 if failed else 0)
