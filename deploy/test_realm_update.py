# SPDX-License-Identifier: Apache-2.0
"""deploy/test.sh --live: keycloak/update_realm.py brings a realm imported from the previous release's file up to date.

    python3 -I deploy/test_realm_update.py <Keycloak URL> <old realm> <fresh realm> <keycloak/update_realm.py>

KC_ADMIN_USER and KC_ADMIN_PASSWORD sign in to the master realm. It runs the script without --apply (exit 3, nothing
changed), stops its change of the operators' condition twice, in the middle, runs it with --apply (each change
printed), and twice more (exit 0, nothing to do); then it compares the flows the script made, and the one it changed, with the same flows of the fresh realm, execution by execution (order, kind,
requirement, settings), and the sign-in theme and the portal client's redirect URIs (the agent consent page among
them) and home address with the fresh realm's. The old realm is first given the list of event types an earlier version's realm file kept
(the realm file beside the script, without the linking events and CODE_TO_TOKEN_ERROR) and Keycloak's own event
listener only; afterwards it must keep the realm file's list and listeners, Matura's "matura-events" among them, and
its client admin-cli must take no passwords and its client matura-cli (of `matura login`) must be a fresh import's.
With --languages it must offer them, and keep what was set by hand. Exit status 0 when all of that holds.
"""
import json
import os
import subprocess
import sys
import urllib.parse
import urllib.request

url, old, fresh, script = sys.argv[1:5]
with open(os.path.join(os.path.dirname(os.path.abspath(script)), "realm", "matura-realm.json"), encoding="utf-8") as f:
    REALM = json.load(f)
EVENTS = sorted(REALM["enabledEventTypes"])
LISTENERS = sorted(REALM["eventsListeners"])
LINKING = [e for e in EVENTS if "FEDERATED_IDENTITY" in e]
ADDED = LINKING + ["CODE_TO_TOKEN_ERROR"]  # the kinds an earlier realm file did not keep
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


def put(realm, body):
    req = urllib.request.Request(f"{url}/admin/realms/{realm}", data=json.dumps(body).encode(), method="PUT",
                                 headers={"Authorization": "Bearer " + token(),
                                          "Content-Type": "application/json"})
    urllib.request.urlopen(req, timeout=30).close()


def events(realm):
    return sorted(get(realm, "").get("enabledEventTypes") or [])


def listeners(realm):
    return sorted(get(realm, "").get("eventsListeners") or [])  # Keycloak keeps them as a set


def cli(realm):
    return next(c for c in get(realm, "/clients?clientId=admin-cli"))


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


check(len(LINKING) == 4 and "CODE_TO_TOKEN_ERROR" in EVENTS,
      f"the realm file keeps the four events of linking and unlinking, and refused tokens: {EVENTS}")
check("matura-events" in LISTENERS, f"the realm file lists Matura's event listener: {LISTENERS}")
put(old, {"realm": old, "enabledEventTypes": [e for e in EVENTS if e not in ADDED], "eventsListeners": ["jboss-logging"]})
code, out = run()
check(code == 3, f"without --apply, the old realm has changes pending (exit {code})")
check("Nothing was changed" in out and "matura social first login" in out and "matura sso operator" in out
      and "sign-in theme" in out and "/agents/consent" in out and "FEDERATED_IDENTITY_LINK" in out
      and "CODE_TO_TOKEN_ERROR" in out and "/portal/account" in out and "matura-events" in out
      and "admin-cli" in out and "matura-cli" in out,
      "and it says which: " + out.strip().replace("\n", " | ")[:300])
check(all(f["alias"] != "matura social first login" for f in get(old, "/authentication/flows"))
      and not get(old, "").get("loginTheme") and not set(ADDED) & set(events(old))
      and listeners(old) == ["jboss-logging"] and cli(old)["directAccessGrantsEnabled"]
      and not get(old, "/clients?clientId=matura-cli"), "and changes nothing")

# a run that stopped after its first settings were made, and one that stopped before the last change: both are finished
sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(script)))
import update_realm  # noqa: E402


class Stopped(Exception):
    pass


def stop(before):
    """Replaces the operators' condition as the script does, up to the first change `before` says yes to."""
    kc = update_realm.Keycloak(url, old, token())
    call = kc.call

    def until(method, path, body=None, missing_ok=False):
        if method != "GET" and before(method, path, body):
            raise Stopped
        return call(method, path, body, missing_ok)
    kc.call = until
    try:
        update_realm.swap_operator_condition(kc, update_realm.operator_condition(kc, "matura-operator")[1],
                                             "matura-operator")
    except Stopped:
        return update_realm.operator_condition(kc, "matura-operator")[0]
    return "it did not stop"


state = stop(lambda method, path, body: method == "PUT" and (body or {}).get("requirement") == "REQUIRED")
check(state == "stock", f"stopped before the new condition is on, the stock one still counts ({state})")
state = stop(lambda method, path, body: method == "PUT" and (body or {}).get("alias") == update_realm.OPERATOR_CONFIG)
check(state == "half", f"stopped before the last change, the work counts as not done ({state})")

code, out = run("--apply")
check(code == 0 and out.count("done:") == 9, f"--apply makes all nine changes (exit {code}): " + out.strip()[-400:])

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
home_old, home_fresh = console(old).get("baseUrl"), console(fresh).get("baseUrl")
check(home_old == home_fresh and str(home_old).endswith("/portal/account"),
      f"the portal client's home address is a fresh import's: {home_old}")
check(events(old) == EVENTS, f"the realm keeps the realm file's event types: {events(old)}")
check(listeners(old) == LISTENERS == listeners(fresh),
      f"the realm has the realm file's event listeners, as a fresh import: {listeners(old)}")
check(cli(old)["directAccessGrantsEnabled"] is False and cli(fresh)["directAccessGrantsEnabled"] is False,
      "admin-cli takes no passwords, in the updated realm and in a fresh import")


def login(realm):
    """What decides who signs in through the client of `matura login` and what its tokens are good for."""
    c = next(iter(get(realm, "/clients?clientId=matura-cli")), {})
    keys = ("enabled", "publicClient", "standardFlowEnabled", "implicitFlowEnabled", "directAccessGrantsEnabled",
            "serviceAccountsEnabled", "fullScopeAllowed", "redirectUris", "webOrigins", "optionalClientScopes")
    return {k: c.get(k) for k in keys} | {
        "pkce": (c.get("attributes") or {}).get("pkce.code.challenge.method"),
        "scopes": sorted(c.get("defaultClientScopes") or []),
        "audience": [m["config"].get("included.client.audience") for m in c.get("protocolMappers") or []]}


a, b = login(old), login(fresh)
check(a == b and a["publicClient"] and a["standardFlowEnabled"] and a["redirectUris"] == ["http://127.0.0.1/*"]
      and not (a["implicitFlowEnabled"] or a["directAccessGrantsEnabled"] or a["serviceAccountsEnabled"])
      and a["pkce"] == "S256" and not a["optionalClientScopes"] and a["audience"] == ["matura-api"],
      f"the client of matura login is a fresh import's, for the code flow with PKCE only: {a} {b}")

# languages: off until asked for, then added to what is there; what somebody set by hand stays
def speaks(realm):
    r = get(realm, "")
    return bool(r.get("internationalizationEnabled")), sorted(r.get("supportedLocales") or []), r.get("defaultLocale")


code, out = run("--apply", "--languages", "en")
check(code == 0 and "up to date" in out and not speaks(old)[0], f"with English alone the realm's languages stay off: {speaks(old)}")
code, out = run("--apply", "--languages", "en,ja")
check(code == 0 and out.count("done:") == 1 and speaks(old) == (True, ["en", "ja"], "en"),
      f"--languages en,ja turns them on (exit {code}): {speaks(old)}")
put(old, {"realm": old, "supportedLocales": ["de", "en"], "defaultLocale": "de"})
code, out = run("--apply", "--languages", "ja,en")
check(code == 0 and speaks(old) == (True, ["de", "en", "ja"], "de"),
      f"a list and a default set by hand are kept: {speaks(old)}")
code, out = run("--languages", "ja,en")
check(code == 0 and "up to date" in out, f"and then there is nothing to do (exit {code}): {out.strip()[-200:]}")
check(all(not f["alias"].endswith(" incomplete") for f in get(old, "/authentication/flows")),
      "no half-made flow is left")


def mcp(realm):
    """The names of the realm's own client profiles and client policies."""
    return [[x["name"] for x in get(realm, f"/client-policies/{kind}")[kind]] for kind in ("profiles", "policies")]


# outside MCP clients: opened for the hosts named, changed with them, and closed again
MCP = [["matura-mcp-clients"]] * 2
check(mcp(old) == [[], []], f"no realm accepts client metadata documents by itself: {mcp(old)}")
for hosts, before, after in (("claude.ai", [[], []], MCP), ("claude.ai,*.example.com", MCP, MCP), ("", MCP, [[], []])):
    code, out = run(f"--mcp-hosts={hosts}")
    check(code == 3 and mcp(old) == before, f"--mcp-hosts={hosts} alone says so and changes nothing (exit {code})")
    code, out = run(f"--mcp-hosts={hosts}", "--apply")
    check(code == 0 and out.count("done:") == 1 and mcp(old) == after,
          f"--mcp-hosts={hosts} --apply (exit {code}): {mcp(old)} {out.strip()[-200:]}")
    code, out = run(f"--mcp-hosts={hosts}")
    check(code == 0 and "up to date" in out, f"--mcp-hosts={hosts} again: nothing to do (exit {code}) {out.strip()[-200:]}")
    code, out = run()
    check(code == 0, f"without --mcp-hosts it is left as it is (exit {code})")
for wrong in ("localhost", "127.0.0.1", "*", "https://claude.ai"):
    code, out = run(f"--mcp-hosts={wrong}", "--apply")
    check(code == 1 and mcp(old) == [[], []], f"--mcp-hosts={wrong} is refused (exit {code})")
sys.exit(1 if failed else 0)
