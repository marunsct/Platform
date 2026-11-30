#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Requires a second factor of the installation's operators in a realm that already exists (docs/guide/kubernetes.md,
"A second factor for operators"). A realm imported from the current realm file has this already.

    KC_ADMIN_USER=admin KC_ADMIN_PASSWORD=... python3 keycloak/require_operator_second_factor.py \\
        --url https://login.example.com                 # says what is missing and who would be affected
        --url https://login.example.com --apply         # makes the changes

It sets "Second factor for role" on every "Matura sign-in policy" step, and adds to the flow "matura sso post login" a
sub-flow that asks operators for a second factor after a sign-in through an organisation's identity provider. Run it
again at any time: what is in place is left alone. The Keycloak image must be the one released with this file. Needs
Python 3 only. KC_ADMIN_TOKEN (an access token of a realm administrator) can be given instead of a user and password.
"""
import argparse
import getpass
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request

POLICY = "matura-sign-in-policy"
SSO_FLOW = "matura sso post login"
SSO_SUBFLOW = "matura sso operator"
FACTOR_SUBFLOW = "matura sso operator second factor"
FACTORS = ["auth-otp-form", "webauthn-authenticator", "webauthn-authenticator-passwordless",
           "auth-recovery-authn-code-form"]
SECOND_FACTOR_TYPES = {"otp", "webauthn", "webauthn-passwordless"}


class Keycloak:
    def __init__(self, url, realm, token):
        self.realm = url.rstrip("/") + "/admin/realms/" + urllib.parse.quote(realm, safe="")
        self.token = token

    def call(self, method, path, body=None, missing_ok=False):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.realm + path, data=data, method=method,
                                     headers={"Authorization": "Bearer " + self.token,
                                              "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=30) as res:
                raw = res.read()
        except urllib.error.HTTPError as err:
            if missing_ok and err.code == 404:
                return None
            sys.exit(f"Keycloak answered {err.code} to {method} {path}: {err.read().decode(errors='replace')[:500]}")
        return json.loads(raw) if raw else None

    def executions(self, flow):
        return self.call("GET", f"/authentication/flows/{urllib.parse.quote(flow, safe='')}/executions")


def admin_token(url):
    token = os.environ.get("KC_ADMIN_TOKEN")
    if token:
        return token
    user = os.environ.get("KC_ADMIN_USER") or input("Keycloak administrator: ")
    password = os.environ.get("KC_ADMIN_PASSWORD") or getpass.getpass("Password: ")
    form = urllib.parse.urlencode({"grant_type": "password", "client_id": "admin-cli", "username": user,
                                   "password": password}).encode()
    try:
        with urllib.request.urlopen(url.rstrip("/") + "/realms/master/protocol/openid-connect/token", form,
                                    timeout=30) as res:
            return json.load(res)["access_token"]
    except urllib.error.HTTPError as err:
        sys.exit(f"could not sign in as the administrator: {err.code} {err.read().decode(errors='replace')[:300]}")


def policy_steps(kc):
    """Every sign-in policy step of the realm's flows: (flow, execution, its config or None)."""
    steps, seen = [], set()
    for flow in kc.call("GET", "/authentication/flows"):
        for e in kc.executions(flow["alias"]):
            if e.get("providerId") != POLICY or e["id"] in seen:
                continue
            seen.add(e["id"])
            config = e.get("authenticationConfig")
            config = kc.call("GET", f"/authentication/config/{config}") if config else None
            steps.append((flow["alias"], e, config))
    return steps


def has_role(config, role):
    return bool(config) and config.get("config", {}).get("second_factor_role") == role


def set_role(kc, execution, config, role):
    if config:
        config.setdefault("config", {})["second_factor_role"] = role
        kc.call("PUT", f"/authentication/config/{config['id']}", config)
    else:
        kc.call("POST", f"/authentication/executions/{execution['id']}/config",
                {"alias": f"matura sign-in policy {execution['id']}",
                 "config": {"method": "password", "second_factor_role": role}})


def set_requirement(kc, flow, match, requirement):
    execution = next(e for e in kc.executions(flow) if match(e))
    execution["requirement"] = requirement
    kc.call("PUT", f"/authentication/flows/{urllib.parse.quote(flow, safe='')}/executions", execution)
    return execution


def add_execution(kc, flow, provider, requirement):
    kc.call("POST", f"/authentication/flows/{urllib.parse.quote(flow, safe='')}/executions/execution",
            {"provider": provider})
    return set_requirement(kc, flow, lambda e: e.get("providerId") == provider and e["level"] == 0, requirement)


def add_subflow(kc, parent, alias, description):
    kc.call("POST", f"/authentication/flows/{urllib.parse.quote(parent, safe='')}/executions/flow",
            {"alias": alias, "type": "basic-flow", "provider": "registration-page-form", "description": description})


def sso_step(kc):
    """The operators' sub-flow of the single sign-on post-login flow, if it is there."""
    return next((e for e in kc.executions(SSO_FLOW)
                 if e.get("authenticationFlow") and e.get("displayName") == SSO_SUBFLOW), None)


def add_sso_step(kc, role):
    half = sso_step(kc)
    if half:  # left disabled by a run that did not finish
        kc.call("DELETE", f"/authentication/executions/{half['id']}")
    named = lambda alias: lambda e: e.get("authenticationFlow") and e.get("displayName") == alias
    add_subflow(kc, SSO_FLOW, SSO_SUBFLOW, "Installation operators give a second factor of Matura's as well")
    set_requirement(kc, SSO_FLOW, named(SSO_SUBFLOW), "DISABLED")  # until it is complete
    # Matura's condition: the role, and maturad's MATURA_OPERATOR_SECOND_FACTOR (keycloak/update_realm.py, R2)
    condition = add_execution(kc, SSO_SUBFLOW, "matura-operator-second-factor", "REQUIRED")
    kc.call("POST", f"/authentication/executions/{condition['id']}/config",
            {"alias": "matura sso operator role", "config": {"condUserRole": role}})
    add_subflow(kc, SSO_SUBFLOW, FACTOR_SUBFLOW, "Challenge an operator who has a second factor")
    set_requirement(kc, SSO_SUBFLOW, named(FACTOR_SUBFLOW), "CONDITIONAL")
    add_execution(kc, FACTOR_SUBFLOW, "conditional-user-configured", "REQUIRED")
    for provider in FACTORS:
        add_execution(kc, FACTOR_SUBFLOW, provider, "ALTERNATIVE")
    add_execution(kc, SSO_SUBFLOW, "matura-second-factor", "REQUIRED")
    set_requirement(kc, SSO_FLOW, named(SSO_SUBFLOW), "CONDITIONAL")


def operators(kc, role):
    """The accounts holding the role, directly or through a group (roles held only through a composite role are not
    listed)."""
    quoted = urllib.parse.quote(role, safe="")
    users = {u["id"]: u for u in kc.call("GET", f"/roles/{quoted}/users?max=1000")}
    groups = kc.call("GET", f"/roles/{quoted}/groups?max=1000")
    while groups:
        group = groups.pop()
        for u in kc.call("GET", f"/groups/{group['id']}/members?max=1000"):
            users[u["id"]] = u
        groups += kc.call("GET", f"/groups/{group['id']}/children?max=1000") or []
    return sorted(users.values(), key=lambda u: u["username"])


def main():
    p = argparse.ArgumentParser(description="Require a second factor of operators in an existing realm.")
    p.add_argument("--url", required=True, help="Keycloak's address, without /realms/…")
    p.add_argument("--realm", default="matura")
    p.add_argument("--role", default="matura-operator", help="the operator role (MATURA_OPERATOR_ROLE)")
    p.add_argument("--apply", action="store_true", help="make the changes (default: only say what is missing)")
    args = p.parse_args()
    kc = Keycloak(args.url, args.realm, admin_token(args.url))
    if kc.call("GET", f"/roles/{urllib.parse.quote(args.role, safe='')}", missing_ok=True) is None:
        sys.exit(f"the realm {args.realm} has no role {args.role}")

    steps = policy_steps(kc)
    if not steps:
        sys.exit('no flow has a "Matura sign-in policy" step: update the realm\'s flows first (docs/guide/sso.md, '
                 '"Updating a realm imported earlier")')
    flows = {f["alias"] for f in kc.call("GET", "/authentication/flows")}
    todo = [s for s in steps if not has_role(s[2], args.role)]
    sso_missing = SSO_FLOW in flows and (sso_step(kc) or {}).get("requirement") != "CONDITIONAL"

    print(f"Accounts with the role {args.role}:")
    for u in operators(kc, args.role):
        # Keycloak names a client's service account service-account-<client id>, and does not say so otherwise
        if u["username"].startswith("service-account-"):
            note = ("service account: signs in with its client's secret, no second factor is asked; maturad refuses "
                    "it operator access unless MATURA_OPERATOR_SERVICE_ACCOUNTS=on")
        else:
            kinds = {c["type"] for c in kc.call("GET", f"/users/{u['id']}/credentials")}
            if "otp" in kinds:
                note = "has a one-time code: browser and password grant (with totp) keep working"
            elif kinds & SECOND_FACTOR_TYPES:
                note = "has a security key or passkey: browser keeps working, the password grant needs a one-time code"
            else:
                note = ("NO SECOND FACTOR: sets one up at the next browser sign-in; the password grant is refused "
                        "until then")
        print(f"  {u['username']}: {note}")

    if not todo and not sso_missing:
        print("The realm already requires a second factor of them.")
        return
    for flow, _, _ in todo:
        print(f'{"setting" if args.apply else "missing"}: the role on the sign-in policy step of "{flow}"')
    if sso_missing:
        print(f'{"adding" if args.apply else "missing"}: the operators\' second factor in "{SSO_FLOW}"')
    if not args.apply:
        print("Nothing was changed. Run again with --apply.")
        return
    for flow, execution, config in todo:
        set_role(kc, execution, config, args.role)
    if sso_missing:
        add_sso_step(kc, args.role)
    print("Done. Sessions already open keep working until they end: sign the operators out (Users, Sessions).")
    print("To have maturad ask for the factor too, set MATURA_OPERATOR_SECOND_FACTOR=required "
          "(docs/guide/kubernetes.md, \"An existing realm\").")


if __name__ == "__main__":
    main()
