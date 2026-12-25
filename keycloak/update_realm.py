#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Brings a realm that already exists up to date with keycloak/realm/matura-realm.json, for what Keycloak's realm import
cannot do (it imports a realm only when there is none): access features §6 of docs/review/2026-11-29-access-features.md.

    KC_ADMIN_USER=admin KC_ADMIN_PASSWORD=... python3 keycloak/update_realm.py --url https://login.example.com
        # says what is missing; exit status 3 when something is, 0 when the realm is current, 1 on error
    KC_ADMIN_USER=admin KC_ADMIN_PASSWORD=... python3 keycloak/update_realm.py --url https://login.example.com --apply
        # makes the changes and prints each; run it again at any time: what is in place is left alone

What it does:
  R1  adds the flow "matura social first login" and its sub-flows, which Google and GitHub sign-in use, exactly as
      the realm file has them (read from --realm-file). A flow that exists is never edited. maturad binds the providers
      to it at its next start (MATURA_SOCIAL_*); until then the new flows are unused.
  R2  in the sub-flow "matura sso operator" (operators who sign in through an organisation's identity provider),
      replaces Keycloak's condition "conditional-user-role" by Matura's "matura-operator-second-factor" with the same
      role, so that MATURA_OPERATOR_SECOND_FACTOR=off is obeyed there too. Only when the sub-flow holds exactly the
      stock condition for that role; otherwise it says so and leaves it alone.
  theme  sets the realm's sign-in theme to Matura's ("matura", in Matura's Keycloak image), when the realm still has
      Keycloak's own (none set, or "keycloak"/"keycloak.v2"); a theme chosen by hand is left alone.
  consent  adds the agent consent page (<maturad>/agents/consent) to the redirect URIs of the portal's client
      "matura-console", beside each <maturad>/invitations/accept it already has; without it, signing in on that page
      fails with "Invalid parameter: redirect_uri".
  home     gives the same client the account page (<maturad>/portal/account) as its home address, so that Keycloak's
           error pages offer a way back: such as after connecting a Google account that another account uses, which
           Keycloak does not answer with a return to the portal. An address set by hand is left alone.
  events   adds the events of linking and unlinking Google and GitHub, and of a token refused after a sign-in
           (CODE_TO_TOKEN_ERROR: an organisation's portal refusing a person who is not a member), to the kinds the realm
           keeps, when it keeps a list of kinds (an empty list keeps every kind). Nothing is taken from the list, and
           whether events are kept at all is not changed.
  listener adds Matura's event listener "matura-events", which reports sign-ins, failed sign-ins and sign-outs to
           maturad's audit log, to the realm's event listeners. The listeners already there are kept.
  cli      switches the password grant off for Keycloak's own client "admin-cli" of this realm (not the master realm's,
           which administrators and this script use), so that no client of the realm takes a password at the token
           endpoint unless you made one that does.
  login    adds the client "matura-cli", which `matura login` signs operators in with, exactly as the realm file has it.
           A client of that name that exists is never changed: when it differs from the file, the script says in what.
  languages  with --languages en,ja (MATURA_LANGUAGES of maturad): turns the realm's languages on and adds the missing
           ones to those it supports, so that the sign-in pages are shown in them. The first becomes the default only
           when languages were off before. None is ever taken away, and with "en" alone nothing is changed.
  mcp      with --mcp-hosts only (MATURA_MCP_CLIENT_HOSTS; docs/guide/mcp-clients.md): lets the realm accept the client
           metadata documents of these hosts, by the client profile and the client policy "matura-mcp-clients", or, with
           an empty list, takes both away. Other profiles and policies are kept.

The Keycloak it talks to must run Matura's image of this release (it refuses to change anything otherwise). Needs
Python 3 only. KC_ADMIN_TOKEN (an access token of a realm administrator) can be given instead of a user and password.
"""
import argparse
import json
import os
import re
import sys
import urllib.parse
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from require_operator_second_factor import Keycloak, add_execution, add_subflow, admin_token  # noqa: E402

# the top-level flows this script adds when they are missing, with every sub-flow they hold
NEW_FLOWS = ["matura social first login"]
OPERATOR_SUBFLOW = "matura sso operator"
OPERATOR_CONFIG = "matura sso operator role"
OPERATOR_CONFIG_NEW = OPERATOR_CONFIG + " new"  # its alias until the condition is in place: the last change is its name
STOCK_CONDITION = "conditional-user-role"
OPERATOR_CONDITION = "matura-operator-second-factor"
INCOMPLETE = " incomplete"  # the alias a new top-level flow has until all of it is in place
THEME = "matura"
STOCK_THEMES = ("", "keycloak", "keycloak.v2")
CONSOLE = "matura-console"
ACCEPT, CONSENT = "/invitations/accept", "/agents/consent"
HOME = "/portal/account"
# the kinds of events this release's realm keeps that an earlier one did not
ADDED_EVENTS = ["FEDERATED_IDENTITY_LINK", "FEDERATED_IDENTITY_LINK_ERROR", "REMOVE_FEDERATED_IDENTITY",
                "REMOVE_FEDERATED_IDENTITY_ERROR", "CODE_TO_TOKEN_ERROR"]
LISTENER = "matura-events"
LANGUAGES = ("en", "ja")  # those the sign-in theme has texts for
CLI = "admin-cli"
LOGIN = "matura-cli"
MCP = "matura-mcp-clients"
MCP_EXECUTOR, MCP_CONDITION = "client-id-metadata-document", "client-id-uri"
# where a program on the person's own computer is sent back to: a redirect, never where a document is fetched from
LOOPBACK = ["localhost", "127.0.0.1", "[::1]"]
HOST = re.compile(r"(\*\.)?([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z][a-z0-9-]*")
# what decides who can sign in through a client and what its tokens are good for
LOGIN_SETTINGS = ("enabled", "publicClient", "bearerOnly", "standardFlowEnabled", "implicitFlowEnabled",
                  "directAccessGrantsEnabled", "serviceAccountsEnabled")


def q(alias):
    return urllib.parse.quote(alias, safe="")


class Plan:
    """What is missing, and with --apply what was done."""

    def __init__(self, apply):
        self.apply, self.pending, self.notes = apply, [], []

    def todo(self, what):
        self.pending.append(what)
        print(("changing: " if self.apply else "missing: ") + what, flush=True)

    def note(self, what):
        self.notes.append(what)
        print("note: " + what, flush=True)


def realm_flows(path):
    with open(path, encoding="utf-8") as f:
        realm = json.load(f)
    flows = {f["alias"]: f for f in realm.get("authenticationFlows", [])}
    configs = {c["alias"]: c for c in realm.get("authenticatorConfig", [])}
    return flows, configs


def providers_used(alias, flows, seen=None):
    """Every authenticator the flow and its sub-flows name."""
    seen = set() if seen is None else seen
    out = set()
    for e in flows[alias]["authenticationExecutions"]:
        if e.get("authenticatorFlow"):
            if e["flowAlias"] not in seen:
                seen.add(e["flowAlias"])
                out |= providers_used(e["flowAlias"], flows, seen)
        else:
            out.add(e["authenticator"])
    return out


def subflows(alias, flows):
    out = []
    for e in flows[alias]["authenticationExecutions"]:
        if e.get("authenticatorFlow"):
            out += [e["flowAlias"]] + subflows(e["flowAlias"], flows)
    return out


def available(kc):
    """The authenticators, conditions included, this Keycloak offers."""
    names = set()
    for path in ("/authentication/authenticator-providers", "/authentication/form-action-providers",
                 "/authentication/client-authenticator-providers"):
        names |= {p["id"] for p in kc.call("GET", path) or []}
    return names


def fill(kc, parent, alias, flows, configs):
    """Adds the executions of the realm file's flow `alias` to the realm's flow `parent` (its copy), in order."""
    for e in sorted(flows[alias]["authenticationExecutions"], key=lambda e: e.get("priority", 0)):
        if e.get("authenticatorFlow"):
            sub = flows[e["flowAlias"]]
            add_subflow(kc, parent, sub["alias"], sub.get("description", ""))
            named = next(x for x in kc.executions(parent)
                         if x.get("authenticationFlow") and x.get("displayName") == sub["alias"] and x["level"] == 0)
            named["requirement"] = e["requirement"]
            kc.call("PUT", f"/authentication/flows/{q(parent)}/executions", named)
            fill(kc, sub["alias"], sub["alias"], flows, configs)
        else:
            added = add_execution(kc, parent, e["authenticator"], e["requirement"])
            if e.get("authenticatorConfig"):
                c = configs[e["authenticatorConfig"]]
                kc.call("POST", f"/authentication/executions/{added['id']}/config",
                        {"alias": c["alias"], "config": c.get("config", {})})


def by_alias(kc):
    return {f["alias"]: f for f in kc.call("GET", "/authentication/flows")}


def add_flow(kc, alias, flows, configs):
    """Makes the top-level flow under a temporary alias and renames it once complete, so that nothing (maturad looks
    for the alias) sees half of it. A copy left by a run that failed is removed first."""
    flow = flows[alias]
    existing = by_alias(kc)
    half = existing.get(alias + INCOMPLETE)
    if half:
        kc.call("DELETE", f"/authentication/flows/{half['id']}")
        existing = by_alias(kc)
    # sub-flows are not listed with the top-level flows: ask for each
    taken = [s for s in subflows(alias, flows) if s in existing
             or kc.call("GET", f"/authentication/flows/{q(s)}/executions", missing_ok=True) is not None]
    if taken:
        sys.exit(f'cannot add "{alias}": the realm already has flows named {taken}; rename or delete them in Keycloak')
    temp = alias + INCOMPLETE
    kc.call("POST", "/authentication/flows", {"alias": temp, "description": flow.get("description", ""),
                                              "providerId": flow.get("providerId", "basic-flow"),
                                              "topLevel": True, "builtIn": False})
    fill(kc, temp, alias, flows, configs)
    made = by_alias(kc)[temp]
    made.update({"alias": alias, "description": flow.get("description", "")})
    kc.call("PUT", f"/authentication/flows/{made['id']}", made)


def login_theme(kc):
    """The state of the sign-in theme: 'current', 'stock' (Keycloak's own, to be replaced) or the theme set by hand."""
    theme = (kc.call("GET", "") or {}).get("loginTheme") or ""
    if theme == THEME:
        return "current"
    return "stock" if theme in STOCK_THEMES else theme


def themes_offered(kc, url):
    """The sign-in themes this Keycloak offers (its server info, outside the realm's admin path)."""
    req = urllib.request.Request(url.rstrip("/") + "/admin/serverinfo", headers={"Authorization": "Bearer " + kc.token})
    with urllib.request.urlopen(req, timeout=30) as res:
        info = json.load(res)
    return {t["name"] for t in info.get("themes", {}).get("login", [])}


def client(kc, client_id):
    found = kc.call("GET", "/clients?clientId=" + q(client_id)) or []
    return found[0] if found else None


def console_client(kc):
    return client(kc, CONSOLE)


def cli_takes_passwords(kc):
    """Whether the realm's admin-cli allows the password grant."""
    return bool((client(kc, CLI) or {}).get("directAccessGrantsEnabled"))


def login_client(path):
    """The realm file's client of `matura login`; None in a file that has none."""
    with open(path, encoding="utf-8") as f:
        return next((c for c in json.load(f).get("clients", []) if c["clientId"] == LOGIN), None)


def login_differences(have, want):
    """The settings in which the realm's client is not the realm file's."""
    out = [s for s in LOGIN_SETTINGS if bool(have.get(s)) != bool(want.get(s))]
    out += [s for s in ("redirectUris", "webOrigins") if sorted(have.get(s) or []) != sorted(want.get(s) or [])]
    attributes = have.get("attributes") or {}
    # Keycloak may leave out an attribute that is not set, which for these switches is "false"
    out += [a for a, v in want["attributes"].items() if attributes.get(a, "false") != v]

    def mappers(c):
        return sorted((m["protocolMapper"], m.get("config", {}).get("included.client.audience", ""))
                      for m in c.get("protocolMappers") or [])
    return out + (["protocolMappers"] if mappers(have) != mappers(want) else [])


def consent_uris_missing(client):
    """The consent page's addresses the portal's client lacks: one beside each invitation-accept address."""
    uris = client.get("redirectUris") or []
    wanted = [u[: -len(ACCEPT)] + CONSENT for u in uris if u.endswith(ACCEPT)]
    return [u for u in wanted if u not in uris]


def home_missing(client):
    """The home address the portal's client should get, when it has none: beside its one invitation-accept address.
    None when it has one, or when there is no telling which maturad it is (none, or several)."""
    if client.get("baseUrl"):
        return None
    found = [u[: -len(ACCEPT)] + HOME for u in client.get("redirectUris") or [] if u.endswith(ACCEPT)]
    return found[0] if len(found) == 1 else None


def events_missing(kc):
    """The event types the realm's list of kept types lacks. An empty list keeps every type: nothing lacks."""
    kept = (kc.call("GET", "") or {}).get("enabledEventTypes") or []
    return [e for e in ADDED_EVENTS if e not in kept] if kept else []


def listener_missing(kc):
    """Whether the realm's event listeners lack Matura's."""
    return LISTENER not in ((kc.call("GET", "") or {}).get("eventsListeners") or [])


def listeners_offered(kc, url):
    """The event listeners this Keycloak offers (its server info, outside the realm's admin path)."""
    req = urllib.request.Request(url.rstrip("/") + "/admin/serverinfo", headers={"Authorization": "Bearer " + kc.token})
    with urllib.request.urlopen(req, timeout=30) as res:
        info = json.load(res)
    return set((info.get("providers", {}).get("eventsListener", {}).get("providers") or {}).keys())


def languages(text):
    """The languages asked for, in order, each once; none when it is English alone, which needs no setting."""
    out = list(dict.fromkeys(part.strip() for part in text.split(",") if part.strip()))
    unknown = [lang for lang in out if lang not in LANGUAGES]
    if unknown:
        raise argparse.ArgumentTypeError(f"may hold {' and '.join(LANGUAGES)}, not {', '.join(unknown)}")
    return [] if out == ["en"] else out


def language_settings(realm, wanted):
    """What the realm's settings must become for the languages wanted; {} when they are offered already."""
    if not wanted:
        return {}
    on = bool(realm.get("internationalizationEnabled"))
    offered = realm.get("supportedLocales") or []
    if on and not set(wanted) - set(offered):
        return {}
    out = {"internationalizationEnabled": True,
           "supportedLocales": offered + [lang for lang in wanted if lang not in offered]}
    if not on or not realm.get("defaultLocale"):
        out["defaultLocale"] = wanted[0]
    return out

def mcp_hosts(raw):
    hosts = [h.strip().lower() for h in raw.split(",") if h.strip()]
    for h in hosts:
        if not HOST.fullmatch(h) or h.endswith(".localhost"):
            sys.exit(f"--mcp-hosts: {h!r} is not a host name such as claude.ai or *.example.com")
    return hosts


def mcp_wanted(hosts):
    """The client profile and the client policy that accept the documents of these hosts, and of no others."""
    return ({"name": MCP, "description": "Outside MCP clients (Matura, MATURA_MCP_CLIENT_HOSTS)", "executors": [
                {"executor": MCP_EXECUTOR, "configuration": {
                    "cimd-allow-http-scheme": False, "cimd-allow-permitted-domains": hosts + LOOPBACK,
                    "cimd-restrict-same-domain": False, "cimd-required-properties": ["client_name"],
                    "only-allow-confidential-client": False,
                    # Claude's document lists a grant that Keycloak gives no public client: it is left out
                    "accept-public-client-with-confidential-client-only-grant": True}}]},
            {"name": MCP, "description": "Outside MCP clients (Matura, MATURA_MCP_CLIENT_HOSTS)", "enabled": True,
             "conditions": [{"condition": MCP_CONDITION, "configuration": {
                 "client-id-uri-scheme": ["https"], "client-id-uri-allow-permitted-domains": hosts}}],
             "profiles": [MCP]})


def holds(have, want):
    """Whether what Keycloak has says all of what is wanted; it may say more (defaults), lists in any order."""
    if isinstance(want, dict):
        return isinstance(have, dict) and all(holds(have.get(k), v) for k, v in want.items())
    if isinstance(want, list) and want and isinstance(want[0], dict):
        return isinstance(have, list) and len(have) == len(want) and all(map(holds, have, want))
    if isinstance(want, list):
        return isinstance(have, list) and sorted(map(str, have)) == sorted(map(str, want))
    return have == want


def mcp_state(kc):
    """The realm's own client profiles and client policies, without Keycloak's global ones."""
    return ((kc.call("GET", "/client-policies/profiles") or {}).get("profiles") or [],
            (kc.call("GET", "/client-policies/policies") or {}).get("policies") or [])


def mcp_missing(kc, hosts):
    profiles, policies = mcp_state(kc)
    mine = [x for x in profiles + policies if x.get("name") == MCP]
    if not hosts:
        return bool(mine)
    return len(mine) != 2 or not all(holds(have, want) for have, want in zip(mine, mcp_wanted(hosts)))


def set_mcp(kc, hosts):
    """A profile exists before the policy that names it, and goes after it."""
    profiles, policies = mcp_state(kc)
    profiles, policies = ([x for x in found if x.get("name") != MCP] for found in (profiles, policies))
    if hosts:
        profile, policy = mcp_wanted(hosts)
        kc.call("PUT", "/client-policies/profiles", {"profiles": profiles + [profile]})
        kc.call("PUT", "/client-policies/policies", {"policies": policies + [policy]})
    else:
        kc.call("PUT", "/client-policies/policies", {"policies": policies})
        kc.call("PUT", "/client-policies/profiles", {"profiles": profiles})


def mcp_offered(kc, url):
    """Whether this Keycloak can read client metadata documents (its server info, outside the realm's admin path)."""
    req = urllib.request.Request(url.rstrip("/") + "/admin/serverinfo", headers={"Authorization": "Bearer " + kc.token})
    with urllib.request.urlopen(req, timeout=30) as res:
        info = json.load(res)
    return MCP_EXECUTOR in (info.get("providers", {}).get("client-policy-executor", {}).get("providers") or {})


def operator_condition(kc, role):
    """The state of R2: 'current', 'stock' (with the stock execution and its config), 'half' (a run that stopped after
    it had removed the stock condition), 'other' or 'absent'."""
    steps = kc.call("GET", f"/authentication/flows/{q(OPERATOR_SUBFLOW)}/executions", missing_ok=True)
    if steps is None:
        return "absent", None
    steps = [e for e in steps if e["level"] == 0]
    kinds = [e.get("providerId") for e in steps]
    if OPERATOR_CONDITION in kinds and STOCK_CONDITION not in kinds:
        aliases = [kc.call("GET", f"/authentication/config/{e['authenticationConfig']}").get("alias") for e in steps
                   if e.get("providerId") == OPERATOR_CONDITION and e.get("authenticationConfig")]
        return ("half" if OPERATOR_CONFIG_NEW in aliases else "current"), None
    stock = [e for e in steps if e.get("providerId") == STOCK_CONDITION]
    if len(stock) == 1 and stock[0].get("requirement") == "REQUIRED" and stock[0].get("authenticationConfig"):
        config = kc.call("GET", f"/authentication/config/{stock[0]['authenticationConfig']}")
        values = config.get("config", {})
        if values.get("condUserRole") == role and values.get("condNot", "false") in ("false", ""):
            return "stock", (stock[0], config)
    return "other", None


def swap_operator_condition(kc, found, role):
    """R2 in an order that never leaves operators unasked: Matura's condition is added next to the stock one (both
    must hold, which is the stock rule while maturad says required) and moved to the first place, then the stock one is
    removed, then the new condition takes the config's alias (MaturaSsoAuthenticator reads the role by it).

    A run may stop anywhere: the next one goes on with the condition it finds. Until the last change the config has a
    name of its own, by which operator_condition knows that the work is not done. `found` is the stock execution and
    its config, or None when they are gone already."""
    def ours():
        """Matura's conditions in the sub-flow, one with a config first."""
        mine = [e for e in kc.executions(OPERATOR_SUBFLOW)
                if e["level"] == 0 and e.get("providerId") == OPERATOR_CONDITION]
        return sorted(mine, key=lambda e: not e.get("authenticationConfig"))

    alias = OPERATOR_CONFIG
    if found:
        stock, stock_config = found
        alias = stock_config.get("alias", OPERATOR_CONFIG)
        if not ours():
            add_execution(kc, OPERATOR_SUBFLOW, OPERATOR_CONDITION, "DISABLED")
        new = ours()[0]
        if not new.get("authenticationConfig"):
            kc.call("POST", f"/authentication/executions/{new['id']}/config",
                    {"alias": OPERATOR_CONFIG_NEW, "config": {"condUserRole": role}})
        else:
            config = kc.call("GET", f"/authentication/config/{new['authenticationConfig']}")
            if config.get("alias") != OPERATOR_CONFIG_NEW or config.get("config") != {"condUserRole": role}:
                config.update({"alias": OPERATOR_CONFIG_NEW, "config": {"condUserRole": role}})
                kc.call("PUT", f"/authentication/config/{config['id']}", config)
        new = ours()[0]
        if new["requirement"] != "REQUIRED":
            new["requirement"] = "REQUIRED"
            kc.call("PUT", f"/authentication/flows/{q(OPERATOR_SUBFLOW)}/executions", new)
    new, *more = ours()
    for extra in more:  # earlier versions of this script added one at each try
        kc.call("DELETE", f"/authentication/executions/{extra['id']}")
    for _ in range(10):
        if next(e for e in kc.executions(OPERATOR_SUBFLOW) if e["level"] == 0)["id"] == new["id"]:
            break
        kc.call("POST", f"/authentication/executions/{new['id']}/raise-priority")
    if found:
        kc.call("DELETE", f"/authentication/executions/{stock['id']}")
    config = kc.call("GET", f"/authentication/config/{new['authenticationConfig']}")
    config["alias"] = alias
    kc.call("PUT", f"/authentication/config/{config['id']}", config)


def main():
    p = argparse.ArgumentParser(description="Bring an existing Matura realm up to date (access features §6).")
    p.add_argument("--url", required=True, help="Keycloak's address, without /realms/…")
    p.add_argument("--realm", default="matura")
    p.add_argument("--role", default="matura-operator", help="the operator role (MATURA_OPERATOR_ROLE)")
    p.add_argument("--realm-file", default=os.path.join(os.path.dirname(os.path.abspath(__file__)), "realm",
                                                        "matura-realm.json"))
    p.add_argument("--mcp-hosts", help="the hosts outside MCP clients may come from, separated by commas "
                                       "(MATURA_MCP_CLIENT_HOSTS); empty: none; not given: left as it is")
    p.add_argument("--apply", action="store_true", help="make the changes (default: only say what is missing)")
    p.add_argument("--languages", type=languages, default=[], metavar="en,ja",
                   help="what the sign-in pages are offered in, the default first (MATURA_LANGUAGES; default: en)")
    args = p.parse_args()

    hosts = None if args.mcp_hosts is None else mcp_hosts(args.mcp_hosts)
    flows, configs = realm_flows(args.realm_file)
    kc = Keycloak(args.url, args.realm, admin_token(args.url))
    if kc.call("GET", "", missing_ok=True) is None:
        sys.exit(f"Keycloak at {args.url} has no realm {args.realm}")
    plan = Plan(args.apply)
    existing = by_alias(kc)
    missing = [a for a in NEW_FLOWS if a not in existing]
    for alias in missing:
        plan.todo(f'the flow "{alias}" ({len(subflows(alias, flows))} sub-flows), for Google and GitHub sign-in')
    r2, found = operator_condition(kc, args.role)
    if r2 in ("stock", "half"):
        plan.todo(f'the condition of "{OPERATOR_SUBFLOW}" becomes {OPERATOR_CONDITION} (role {args.role}), so that '
                  f'MATURA_OPERATOR_SECOND_FACTOR=off is obeyed after an organisation\'s identity provider too')
    elif r2 == "other":
        plan.note(f'"{OPERATOR_SUBFLOW}" was changed by hand: left as it is. Its condition should be '
                  f'{OPERATOR_CONDITION} with the role {args.role}')
    elif r2 == "absent":
        plan.note(f'the realm has no "{OPERATOR_SUBFLOW}": run keycloak/require_operator_second_factor.py first if '
                  "operators should give a second factor after an organisation's identity provider")

    theme = login_theme(kc)
    if theme == "stock":
        plan.todo(f'the realm\'s sign-in theme becomes "{THEME}" (Matura\'s sign-in and sign-up pages)')
    elif theme != "current":
        plan.note(f'the realm\'s sign-in theme is "{theme}", set by hand: left as it is')
    console = console_client(kc)
    consent = consent_uris_missing(console) if console else []
    if console is None:
        plan.note(f'the realm has no client "{CONSOLE}": the portal\'s redirect URIs were not checked')
    elif consent:
        plan.todo(f'the redirect URIs of "{CONSOLE}" gain {consent}, so that signing in on the agent consent page '
                  "works")

    home = home_missing(console) if console else None
    if home:
        plan.todo(f'"{CONSOLE}" gets the home address {home}, which Keycloak\'s error pages link back to')
    elif console and not console.get("baseUrl"):
        plan.note(f'"{CONSOLE}" has no home address, and its redirect URIs do not name one maturad: set the client\'s '
                  f"Home URL to <maturad>{HOME} so that Keycloak's error pages offer a way back")
    events = events_missing(kc)
    if events:
        plan.todo(f"the kinds of events the realm keeps gain {events}, so that linking and unlinking Google and GitHub, "
                  "and tokens refused after a sign-in, are recorded")
    listener = listener_missing(kc)
    if listener:
        plan.todo(f'the realm\'s event listeners gain "{LISTENER}", which records sign-ins in maturad\'s audit log')
    cli = cli_takes_passwords(kc)
    if cli:
        plan.todo(f'switching off the password grant of "{CLI}" in this realm (not in the master realm)')

    login_wanted = login_client(args.realm_file)
    login_found = client(kc, LOGIN) if login_wanted else None
    login = bool(login_wanted) and login_found is None
    if login:
        plan.todo(f'the client "{LOGIN}", which `matura login` signs operators in with')
    elif login_found:
        different = login_differences(login_found, login_wanted)
        if different:
            plan.note(f'the client "{LOGIN}" is not as the realm file has it ({", ".join(different)}): left as it is. '
                      "Delete it and run this again, or `matura login` may not work")

    speak = language_settings(kc.call("GET", ""), args.languages)
    if speak:
        plan.todo(f"the sign-in pages are offered in {', '.join(speak['supportedLocales'])}")
    mcp = hosts is not None and mcp_missing(kc, hosts)
    if mcp:
        plan.todo("the realm accepts the client metadata documents of outside MCP clients from " +
                  (", ".join(hosts) + " only" if hosts else "nowhere any more"))

    if not plan.pending:
        print(f"The realm {args.realm} is up to date.")
        return 0
    if not args.apply:
        print("Nothing was changed. Run again with --apply.")
        return 3
    needed = set().union(*(providers_used(a, flows) for a in missing)) if missing else set()
    if r2 in ("stock", "half"):
        needed.add(OPERATOR_CONDITION)
    lacking = sorted(needed - available(kc))
    if theme == "stock" and THEME not in themes_offered(kc, args.url):
        lacking.append(f"the sign-in theme {THEME}")
    if listener and LISTENER not in listeners_offered(kc, args.url):
        lacking.append(f"the event listener {LISTENER}")
    if mcp and hosts and not mcp_offered(kc, args.url):
        lacking.append("client metadata documents (the feature cimd)")
    if lacking:
        sys.exit(f"this Keycloak does not offer {lacking}: run Matura's Keycloak image of this release first; "
                 "nothing was changed")
    for alias in missing:
        add_flow(kc, alias, flows, configs)
        print(f'done: the flow "{alias}"', flush=True)
    if r2 in ("stock", "half"):
        swap_operator_condition(kc, found, args.role)
        print(f'done: the condition of "{OPERATOR_SUBFLOW}"', flush=True)
    if theme == "stock":
        kc.call("PUT", "", {"realm": args.realm, "loginTheme": THEME})
        print(f'done: the sign-in theme "{THEME}"', flush=True)
    if consent:
        console = console_client(kc)  # read again just before writing: the whole client is sent back
        console["redirectUris"] = (console.get("redirectUris") or []) + consent_uris_missing(console)
        kc.call("PUT", f"/clients/{console['id']}", console)
        print(f'done: the redirect URIs of "{CONSOLE}"', flush=True)
    if home:
        console = console_client(kc)  # read again just before writing: the whole client is sent back
        console["baseUrl"] = home
        kc.call("PUT", f"/clients/{console['id']}", console)
        print(f'done: the home address of "{CONSOLE}"', flush=True)
    if events:
        kept = kc.call("GET", "").get("enabledEventTypes") or []  # read again just before writing
        kc.call("PUT", "", {"realm": args.realm, "enabledEventTypes": kept + events_missing(kc)})
        print("done: the kinds of events the realm keeps", flush=True)
    if listener:
        listeners = kc.call("GET", "").get("eventsListeners") or []  # read again just before writing
        if LISTENER not in listeners:
            kc.call("PUT", "", {"realm": args.realm, "eventsListeners": listeners + [LISTENER]})
        print(f'done: the event listener "{LISTENER}"', flush=True)
    if cli:
        found = client(kc, CLI)  # read again just before writing: the whole client is sent back
        found["directAccessGrantsEnabled"] = False
        kc.call("PUT", f"/clients/{found['id']}", found)
        print(f'done: the password grant of "{CLI}"', flush=True)
    if login:
        kc.call("POST", "/clients", login_wanted)
        print(f'done: the client "{LOGIN}"', flush=True)
    if speak:
        # read again just before writing
        kc.call("PUT", "", {"realm": args.realm, **language_settings(kc.call("GET", ""), args.languages)})
        print("done: the languages of the sign-in pages", flush=True)
    if mcp:
        set_mcp(kc, hosts)
        print("done: the hosts of outside MCP clients", flush=True)
    print("The realm is up to date. maturad makes the social sign-in providers you configured within two minutes, "
          "or at its next start.")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except SystemExit:
        raise
    except Exception as err:  # noqa: BLE001 - one line, and exit status 1, for CI and the Compose service
        print(f"error: {err}", file=sys.stderr)
        sys.exit(1)
