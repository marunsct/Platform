# SPDX-License-Identifier: Apache-2.0
"""Regenerate the token and apply sections of docs/contract/test-vectors.json (contract §10.2, TS7e).

Run from sdk/python:  uv run python ../../scripts/gen_contract_vectors.py

Tokens are signed with a throwaway key; only its public half is kept, so the file holds no private key. The expected
contract rows of the apply section come from the Python SDK applying the events to SQLite.
"""

from __future__ import annotations

import asyncio
import base64
import json
import pathlib
from datetime import UTC, datetime

import jwt
from cryptography.hazmat.primitives.asymmetric import rsa
from jwt.algorithms import RSAAlgorithm

from matura.contract import Contract, ddl

ROOT = pathlib.Path(__file__).resolve().parents[1]
FILE = ROOT / "docs" / "contract" / "test-vectors.json"
ISSUER = "https://matura.test/realms/matura"
AUDIENCE = "notes"
NOW = 1792140360  # 2026-10-17T09:26:00Z
T1, T2 = "0192b7a4-6000-7000-8000-000000000001", "0192b7a4-6000-7000-8000-000000000002"
T3 = "0192b7a4-6000-7000-8000-000000000003"
U1 = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11"
W1 = "0192b7a4-7000-7000-8000-0000000000a1"
G1 = "0192b7a4-8000-7000-8000-0000000000b1"
G2 = "0192b7a4-8000-7000-8000-0000000000b2"
G3 = "0192b7a4-8000-7000-8000-0000000000b3"
G4 = "0192b7a4-8000-7000-8000-0000000000b4"
A1 = "0192b7a4-9000-7000-8000-0000000000c1"  # an AI agent (TS15)
OUTSIDE = {"sub": "2d4d9bb1-6c25-5a11-9a0c-51c5b8a1f0d2", "kind": "client", "client_id": "https://claude.ai/oauth/client.json"}


def tokens() -> tuple[dict, list[dict], dict]:
    """The tokens section, the cases of the revocation section and the perms_ref section: signed with one key."""
    key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    other = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    pub = json.loads(RSAAlgorithm.to_jwk(key.public_key()))
    pub.update({"kid": "test-key-1", "use": "sig", "alg": "RS256"})
    # "typ" is the claim Keycloak sets: "Bearer" on access tokens, "ID", "Refresh" or "Logout" on the others
    base = {"typ": "Bearer", "iss": ISSUER, "aud": AUDIENCE, "sub": U1, "iat": NOW - 60, "exp": NOW + 240, "azp": AUDIENCE,
            "email": "ada@example.test", "email_verified": True, "name": "Ada Lovelace", "tid": T1, "tenant": "acme",
            "wid": W1, "troles": ["admin"], "roles": ["editor"], "perms": ["note.read", "note.write"],
            "ver": {"u": 12, "m": 15, "t": 10}, "pmode": "shared", "sid": "sess-1"}

    def sign(claims: dict, k=key, kid="test-key-1", alg="RS256", **header: str) -> str:
        return jwt.encode(claims, k, algorithm=alg, headers={"kid": kid, **header})

    def without(claims: dict, *names: str) -> dict:
        return {k: v for k, v in claims.items() if k not in names}

    good = sign(base)
    h, p, s = good.split(".")
    payload = json.loads(base64.urlsafe_b64decode(p + "=="))
    payload["perms"] = ["*"]
    tampered = h + "." + base64.urlsafe_b64encode(json.dumps(payload).encode()).decode().rstrip("=") + "." + s
    none = (base64.urlsafe_b64encode(b'{"alg":"none","typ":"JWT","kid":"test-key-1"}').decode().rstrip("=") + "." + p + ".")
    head = {"alg": "ES256", "typ": "JWT", "kid": "test-key-1"}
    other_alg = ".".join(base64.urlsafe_b64encode(x).decode().rstrip("=") for x in (
        json.dumps(head).encode(), json.dumps(base).encode(), bytes(range(1, 65))))
    principal = {"user_id": U1, "tenant_id": T1, "tenant_slug": "acme", "workspace_id": W1, "tenant_roles": ["admin"],
                 "roles": ["editor"], "permissions": ["note.read", "note.write"], "email": "ada@example.test",
                 "placement_mode": "shared", "kind": "human", "actor": None,
                 "has": {"note.read": True, "note.write": True, "note.delete": False}}
    # an agent's own token (client credentials) and a person's token exchanged by the agent (RFC 8693)
    agent = {"typ": "Bearer", "iss": ISSUER, "aud": AUDIENCE, "sub": A1, "iat": NOW - 60, "exp": NOW + 240, "azp": "agent-3f9c2a1b7d4e",
             "client_id": "agent-3f9c2a1b7d4e", "kind": "agent", "tid": T1, "tenant": "acme", "wid": W1,
             "troles": ["member"], "roles": ["writer"], "perms": ["note.read", "note.write"],
             "ver": {"u": 3, "m": 4, "t": 10}, "pmode": "shared"}
    act = {"sub": A1, "kind": "agent", "client_id": "agent-3f9c2a1b7d4e"}
    delegated = {**base, "azp": "agent-3f9c2a1b7d4e", "kind": "human", "act": act, "troles": [], "roles": ["editor"],
                 "perms": ["note.read"]}
    delegated.pop("sid")
    many = ["note.read"] + [f"note.p{i:02d}" for i in range(44)]
    cases = [
        {"name": "valid", "token": good, "valid": True, "principal": principal},
        {"name": "wildcard permission", "token": sign({**base, "roles": ["admin"], "perms": ["*"]}), "valid": True,
         "principal": {**principal, "roles": ["admin"], "permissions": ["*"],
                       "has": {"note.read": True, "note.write": True, "note.delete": True}}},
        {"name": "no tenant (signed in, no tenant chosen)", "valid": True,
         "token": sign({k: v for k, v in base.items() if k not in ("tid", "tenant", "wid", "pmode")} | {"perms": []}),
         "principal": {**principal, "tenant_id": None, "tenant_slug": None, "workspace_id": None,
                       "placement_mode": None, "permissions": [],
                       "has": {"note.read": False, "note.write": False, "note.delete": False}}},
        {"name": "agent (client credentials)", "token": sign(agent), "valid": True,
         "principal": {**principal, "user_id": A1, "tenant_roles": ["member"], "roles": ["writer"], "email": "",
                       "kind": "agent"}},
        {"name": "delegated (an agent acting for a person)", "token": sign(delegated), "valid": True,
         "principal": {**principal, "tenant_roles": [], "permissions": ["note.read"],
                       "actor": {"sub": A1, "kind": "agent", "client_id": "agent-3f9c2a1b7d4e"},
                       "has": {"note.read": True, "note.write": False, "note.delete": False}}},
        # an outside MCP client a person connected: no roles at all, and the permissions they ticked
        {"name": "delegated (an outside program acting for a person)", "valid": True,
         "token": sign({**delegated, "azp": OUTSIDE["client_id"], "act": OUTSIDE, "roles": []}),
         "principal": {**principal, "tenant_roles": [], "roles": [], "permissions": ["note.read"], "actor": OUTSIDE,
                       "has": {"note.read": True, "note.write": False, "note.delete": False}}},
        # auth.claims (P5): the same roles and permissions also under the names the app reads; the SDK reads Matura's own
        {"name": "claims also under the app's own names", "valid": True,
         "token": sign({**base, "groups": ["editor"], "permissions": ["note.read", "note.write"]}),
         "principal": principal},
        # an app that asked for its permissions inline gets them all, past 40, and never perms_ref
        {"name": "more than 40 permissions, inline (auth.claims.permissions)", "valid": True,
         "token": sign({**base, "perms": many, "permissions": many}),
         "principal": {**principal, "permissions": many, "has": {"note.read": True, "note.write": False,
                                                                 "note.delete": False}}},
        # auth.delegation: a person's token also names the agents that may exchange it
        {"name": "aud is an array (auth.delegation)", "valid": True,
         "token": sign({**base, "aud": [AUDIENCE, "agent-3f9c2a1b7d4e"]}), "principal": principal},
        {"name": "aud is an array without the app", "valid": False,
         "token": sign({**base, "aud": ["billing", "agent-3f9c2a1b7d4e"], "azp": "billing"})},
        {"name": "no typ claim (an issuer that does not set one)", "token": sign(without(base, "typ")), "valid": True,
         "principal": principal},
        {"name": "at+jwt header type (RFC 9068)", "token": sign(base, typ="at+jwt"), "valid": True,
         "principal": principal},
        # an ID token is signed by the same key and names the app as its audience
        {"name": "ID token", "valid": False,
         "token": sign({**base, "typ": "ID", "nonce": "n-1", "at_hash": "x4Xf0v9AqEwM1c3bRr2k5A"})},
        {"name": "ID token with nothing but its typ", "token": sign({**base, "typ": "ID"}), "valid": False},
        {"name": "ID token without a typ claim (nonce)", "token": sign({**without(base, "typ"), "nonce": "n-1"}),
         "valid": False},
        {"name": "ID token without a typ claim (at_hash)", "valid": False,
         "token": sign({**without(base, "typ"), "at_hash": "x4Xf0v9AqEwM1c3bRr2k5A"})},
        {"name": "ID token with an at+jwt header", "token": sign({**base, "typ": "ID"}, typ="at+jwt"), "valid": False},
        {"name": "refresh token", "token": sign({**base, "typ": "Refresh"}), "valid": False},
        {"name": "DPoP-bound token sent as a bearer token", "token": sign({**base, "typ": "DPoP"}), "valid": False},
        {"name": "logout token", "valid": False,
         "token": sign({**base, "typ": "Logout"}, typ="logout+jwt")},
        {"name": "logout+jwt header type", "token": sign(base, typ="logout+jwt"), "valid": False},
        {"name": "logout token without a typ claim (events)", "valid": False,
         "token": sign({**without(base, "typ"),
                        "events": {"http://schemas.openid.net/event/backchannel-logout": {}}})},
        {"name": "expired", "token": sign({**base, "iat": NOW - 900, "exp": NOW - 300}), "valid": False},
        {"name": "other audience", "token": sign({**base, "aud": "billing", "azp": "billing"}), "valid": False},
        {"name": "other issuer", "token": sign({**base, "iss": "https://evil.test/realms/matura"}), "valid": False},
        {"name": "payload changed after signing", "token": tampered, "valid": False},
        {"name": "signed by an unknown key", "token": sign(base, k=other), "valid": False},
        {"name": "alg none", "token": none, "valid": False},
        {"name": "missing sub", "token": sign({k: v for k, v in base.items() if k != "sub"}), "valid": False},
        {"name": "alg of another key type", "token": other_alg, "valid": False},
        {"name": "no iat", "token": sign(without(base, "iat")), "valid": True, "principal": principal},
        {"name": "issued 20 s ahead (within the leeway)", "token": sign({**base, "iat": NOW + 20}), "valid": True,
         "principal": principal},
        {"name": "issued 60 s ahead", "token": sign({**base, "iat": NOW + 60}), "valid": False},
        {"name": "iat that is not a number", "token": sign({**base, "iat": str(NOW - 60)}), "valid": False},
    ]
    section = {"description": "Access tokens to verify with 'now', 'issuer', 'audience' and 'jwks' (contract §2). Accept "
                           "only access tokens (§2.1: refuse ID, refresh and logout tokens). Accept "
                           "exactly the 'valid' ones (allow at most 30 s clock leeway); for those, the principal must "
                           "match and 'has' lists permission checks. 'kind' is the subject's kind (human when the "
                           "token has no kind claim); 'actor' is the act claim of a delegated token, else null.",
            "issuer": ISSUER, "audience": AUDIENCE, "now": NOW, "jwks": {"keys": [pub]}, "cases": cases}

    def revocation(age: int, **more: str) -> dict:
        at = datetime.fromtimestamp(NOW - age, UTC).strftime("%Y-%m-%dT%H:%M:%SZ")
        return {"id": "0192b7a4-a000-7000-8000-0000000000d2", "tenant_id": None, "user_id": U1, "actor_id": None,
                "session_id": None, "not_before": at, "reason": "requested", "created_at": at, **more}

    def revoked(name: str, claims: dict, item: dict, valid: bool, **answer: int) -> dict:
        return {"name": name, "token": sign(claims), "list": {"items": [item], **answer}, "valid": valid}

    long_lived = {**base, "iat": NOW - 1260, "exp": NOW + 540}
    revocations = [
        revoked("issued before the revocation", base, revocation(10), False),
        revoked("issued 3 s after it (clock skew)", {**base, "iat": NOW - 7}, revocation(10), False),
        revoked("issued 5 s after it (clock skew)", {**base, "iat": NOW - 5}, revocation(10), False),
        revoked("issued 6 s after it", {**base, "iat": NOW - 4}, revocation(10), True),
        revoked("another user's revocation", base, revocation(10, user_id=A1), True),
        revoked("another tenant's revocation", base, revocation(10, tenant_id=T2), True),
        revoked("no iat, revoked user", without(base, "iat"), revocation(10), False),
        revoked("no iat, another user's revocation", without(base, "iat"), revocation(10, user_id=A1), False),
        revoked("20 minutes old, kept for the list's window_seconds", long_lived, revocation(1200), False,
                window_seconds=2100),
        revoked("20 minutes old, the list names no window (15 minutes)", long_lived, revocation(1200), True),
        revoked("10 minutes old, a shorter window_seconds counts as 15 minutes", long_lived, revocation(600), False,
                window_seconds=60),
    ]
    large = without(base, "perms") | {"perms_ref": "matura_app_role"}
    perms_ref = {
        "description": "Tokens with perms_ref instead of perms (contract §2). A verifier given the permissions of each "
                       "role ('role_permissions') returns a principal with 'permissions' (sorted, or only '*') and no "
                       "perms_ref. Without them a permission check answers 'unconfigured', not 403.",
        "role_permissions": {"editor": ["note.write", "note.read"], "reader": ["note.read", "note.list"],
                             "owner": ["note.read", "*"]},
        "unconfigured": {"status": 500, "detail": "this token carries perms_ref: configure RolePermissions"},
        "cases": [
            {"name": "two roles", "token": sign({**large, "roles": ["reader", "editor"]}),
             "permissions": ["note.list", "note.read", "note.write"]},
            {"name": "a role with every permission", "token": sign({**large, "roles": ["reader", "owner"]}),
             "permissions": ["*"]},
            {"name": "a role the table does not have", "token": sign({**large, "roles": ["unknown"]}),
             "permissions": []},
        ]}
    return section, revocations, perms_ref


def ev(n: int, typ: str, obj: str, version: int, payload: dict, tenant: str | None = T1) -> dict:
    e = {"specversion": "1.0", "id": f"evt_{n}", "source": "matura://installation/main", "type": "matura." + typ,
         "time": "2026-10-17T09:00:00Z", "subject": f"test/{n}", "sequence": str(n), "datacontenttype": "application/json",
         "data": {"object": obj, "version": version, obj: payload}}
    if tenant:
        e["tenantid"] = tenant
    return e


def apply_section() -> dict:
    ts = "2026-10-17T09:00:00Z"
    tenant = {"id": T1, "slug": "acme", "name": "Acme", "kind": "company", "status": "active", "plan": None,
              "data_mode_default": "shared", "updated_at": ts}
    events = [
        ev(1, "tenant.created", "tenant", 10, tenant),
        ev(2, "user.updated", "user", 12, {"id": U1, "email": "ada@example.test", "email_verified": True,
                                           "display_name": "Ada", "kind": "human", "status": "active",
                                           "updated_at": ts}, tenant=None),
        ev(3, "membership.updated", "membership", 15, {"tenant_id": T1, "user_id": U1, "tenant_role": "admin",
                                                       "status": "active", "joined_at": ts, "updated_at": ts}),
        ev(4, "membership.added", "membership", 13, {"tenant_id": T1, "user_id": U1, "tenant_role": "member",
                                                     "status": "active", "joined_at": ts, "updated_at": ts}),
        ev(2, "user.updated", "user", 12, {"id": U1, "email": "ada@example.test", "email_verified": True,
                                           "display_name": "Ada", "kind": "human", "status": "active",
                                           "updated_at": ts}, tenant=None),
        ev(5, "tenant.updated", "tenant", 9, {**tenant, "name": "Stale name"}),
        ev(6, "workspace.created", "workspace", 11, {"id": W1, "tenant_id": T1, "name": "Lab", "status": "active",
                                                     "is_default": False, "updated_at": ts}),
        ev(7, "app.role.created", "app_role", 5, {"name": "editor", "description": "Edits notes",
                                                  "permissions": ["note.read", "note.write"], "is_default": False},
           tenant=None),
        ev(8, "grant.added", "grant", 16, {"id": G1, "tenant_id": T1, "workspace_id": W1, "subject_type": "user",
                                           "subject_id": U1, "role": "editor", "status": "active", "updated_at": ts}),
        ev(9, "grant.revoked", "grant", 18, {"id": G1, "tenant_id": T1, "workspace_id": W1, "subject_type": "user",
                                              "subject_id": U1, "role": "editor", "status": "revoked",
                                              "updated_at": ts}),
        ev(10, "app.role.updated", "app_role", 20, {"role": {"name": "author", "description": "Writes notes",
                                                            "permissions": ["note.read", "note.write"],
                                                            "is_default": True}, "previous_name": "editor"},
           tenant=None),
        ev(11, "membership.added", "membership", 31, {"tenant_id": T2, "user_id": U1, "tenant_role": "member",
                                                      "status": "active", "joined_at": ts, "updated_at": ts},
           tenant=T2),
        ev(12, "tenant.created", "tenant", 30, {**tenant, "id": T2, "slug": "globex", "name": "Globex"}, tenant=T2),
        ev(13, "placement.provisioned", "placement", 32, {"tenant_id": T2, "app_id": "x", "mode": "database",
                                                          "state": "provisioned"}, tenant=T2),
        # placements have their own version: an older one arriving late changes nothing, and a newer tenant change
        # keeps the placement's data_mode (its data_mode_default is only the tenant's default)
        ev(14, "placement.requested", "placement", 29, {"tenant_id": T2, "app_id": "x", "mode": "schema",
                                                        "state": "requested"}, tenant=T2),
        ev(15, "tenant.updated", "tenant", 40, {**tenant, "id": T2, "slug": "globex", "name": "Globex Corp"},
           tenant=T2),
        # a placement before its tenant: the tenant stub keeps the mode, and the tenant created later fills the rest
        ev(16, "placement.provisioned", "placement", 52, {"tenant_id": T3, "app_id": "x", "mode": "schema",
                                                          "state": "provisioned"}, tenant=T3),
        ev(17, "tenant.created", "tenant", 50, {**tenant, "id": T3, "slug": "initech", "name": "Initech"},
           tenant=T3),
        ev(18, "placement.requested", "placement", 51, {"tenant_id": T3, "app_id": "x", "mode": "database",
                                                        "state": "requested"}, tenant=T3),
        # a rename delivered late, after the old name was given to a new role: only grants older than the rename
        # follow it
        ev(19, "grant.added", "grant", 61, {"id": G3, "tenant_id": T1, "workspace_id": W1, "subject_type": "user",
                                            "subject_id": U1, "role": "viewer", "status": "active",
                                            "updated_at": ts}),
        ev(20, "app.role.created", "app_role", 64, {"name": "viewer", "description": "A new role",
                                                    "permissions": ["note.read"], "is_default": False}, tenant=None),
        ev(21, "grant.added", "grant", 65, {"id": G2, "tenant_id": T1, "workspace_id": W1, "subject_type": "user",
                                            "subject_id": U1, "role": "viewer", "status": "active",
                                            "updated_at": ts}),
        ev(22, "app.role.updated", "app_role", 62, {"role": {"name": "reader", "description": "Reads notes",
                                                             "permissions": ["note.read"], "is_default": False},
                                                    "previous_name": "viewer"}, tenant=None),
        # after a rename Matura sends every grant of the role again with a newer version (grant.updated), so an older
        # grant event that arrives afterwards cannot bring the old name back
        ev(23, "grant.updated", "grant", 63, {"id": G3, "tenant_id": T1, "workspace_id": W1, "subject_type": "user",
                                              "subject_id": U1, "role": "reader", "status": "active",
                                              "updated_at": ts}),
        ev(24, "grant.updated", "grant", 63, {"id": G4, "tenant_id": T1, "workspace_id": None, "subject_type": "user",
                                              "subject_id": U1, "role": "reader", "status": "revoked",
                                              "updated_at": ts}),
        ev(25, "grant.added", "grant", 55, {"id": G4, "tenant_id": T1, "workspace_id": None, "subject_type": "user",
                                            "subject_id": U1, "role": "viewer", "status": "active",
                                            "updated_at": ts}),
    ]
    queries = {
        "matura_tenant": ("SELECT id, slug, name, kind, status, plan, data_mode, version, placement_version "
                          "FROM matura_tenant ORDER BY id"),
        "matura_user": "SELECT id, email, display_name, status, version FROM matura_user ORDER BY id",
        "matura_membership": "SELECT tenant_id, user_id, tenant_role, status, version FROM matura_membership "
                             "ORDER BY tenant_id, user_id",
        "matura_workspace": "SELECT id, tenant_id, name, status, version FROM matura_workspace ORDER BY id",
        "matura_role_grant": "SELECT id, tenant_id, workspace_id, subject_id, role, status, version "
                             "FROM matura_role_grant ORDER BY id",
        "matura_app_role": "SELECT name, permissions, is_default, status, version FROM matura_app_role ORDER BY name",
    }

    async def run() -> dict:
        from sqlalchemy import create_engine, text

        eng = create_engine("sqlite://")
        c = Contract("sqlite")
        applied = []
        with eng.begin() as conn:
            for stmt in ddl("sqlite"):
                conn.execute(text(stmt))
            for e in events:
                applied.append(await c.apply(conn, e))
            out = {}
            for table, q in queries.items():
                res = conn.execute(text(q))
                cols = list(res.keys())
                rows = []
                for r in res:
                    row = dict(zip(cols, r, strict=True))
                    if "permissions" in row:
                        row["permissions"] = json.loads(row["permissions"])
                    if "is_default" in row:
                        row["is_default"] = bool(row["is_default"])
                    rows.append(row)
                out[table] = rows
        return {"applied": applied, "rows": out}

    result = asyncio.run(run())
    return {"description": "Apply these events in this order (contract §5): skip an event id already applied, keep a "
                           "row only when its version is newer, create missing tenant/user/workspace rows as stubs "
                           "with version 0, rename grants with an app role (only grants with a version older than the "
                           "rename: a late rename must not move the grants of a new role that reuses the name), and set a tenant's data_mode from "
                           "a placement only when the placement's version is newer than placement_version (tenant "
                           "changes then keep it). 'applied' says which events are new; "
                           "'rows' is the final state of the listed columns (stub names are the id).",
            "events": events, "applied": result["applied"], "rows": result["rows"]}


def revocation_section(cases: list[dict]) -> dict:
    nb = "2026-10-17T09:26:00Z"  # NOW
    event = ev(90, "revocation.created", "revocation", 60,
               {"id": "0192b7a4-a000-7000-8000-0000000000d1", "tenant_id": T1, "user_id": U1, "actor_id": None,
                "session_id": None, "not_before": nb, "reason": "membership_removed", "created_at": nb})
    return {"description": "A revocation that arrives only in the change feed (contract §6, §7). With the clocks of the "
                           "verifier and the revocation set at tokens.now: the token case named 'token' verifies; then a "
                           "Sync that has the revocation set catches up from a stored cursor and reads 'changes'; then "
                           "the same token is refused. 'cases', at the same time: a revocation set loads 'list' (the "
                           "answer of GET /v1/apps/{app}/revocations), and a verifier with that set accepts exactly "
                           "the 'valid' tokens. A revocation covers tokens issued up to 5 s after its not_before, is "
                           "kept for window_seconds (never less than 900) and a token without iat is refused.",
            "token": "valid", "changes": [event], "cases": cases}


def invalid_events_section() -> dict:
    """Events a receiver refuses before it writes anything."""
    tenant = {"id": T1, "slug": "acme", "name": "Acme", "status": "active"}
    member = {"tenant_id": T1, "user_id": U1, "tenant_role": "member", "status": "active"}

    def case(name: str, e: dict) -> dict:
        return {"name": name, "event": e}

    def less(payload: dict, key: str) -> dict:
        return {k: v for k, v in payload.items() if k != key}

    return {"description": "Events that lack what the contract tables need (contract §5), for PostgreSQL. Applying one "
                           "is an 'invalid event' error before anything is written: a webhook answers 400, and the "
                           "change feed skips it.",
            "cases": [
                case("no slug", ev(101, "tenant.updated", "tenant", 70, less(tenant, "slug"))),
                case("slug null", ev(102, "tenant.updated", "tenant", 70, {**tenant, "slug": None})),
                case("tenant id not a UUID", ev(103, "tenant.updated", "tenant", 70, {**tenant, "id": "acme"})),
                case("no tenant_role", ev(104, "membership.updated", "membership", 70, less(member, "tenant_role"))),
                case("user_id not a UUID", ev(105, "membership.updated", "membership", 70, {**member, "user_id": "ada"})),
                case("updated_at not a time", ev(106, "user.updated", "user", 70, {
                    "id": U1, "status": "active", "updated_at": "yesterday"}, tenant=None)),
                case("role without a name", ev(107, "app.role.updated", "app_role", 70, {
                    "role": {"permissions": ["note.read"]}}, tenant=None)),
                case("placement without a mode", ev(108, "placement.ready", "placement", 70, {"tenant_id": T1})),
            ]}


def bindings_section() -> dict:
    tenant, app = T1, AUDIENCE
    base = f"/v1/apps/{app}/bindings"
    binding = {"id": "0192b7a4-b000-7000-8000-0000000000e1", "tenant_id": tenant,
               "app_id": "0192b7a4-b000-7000-8000-0000000000e2", "service": "reports", "kind": "postgres",
               "mode": "schema", "manager": "platform", "instance_id": "0192b7a4-b000-7000-8000-0000000000e3",
               "database_name": "notes$reports_bridge", "schema_name": "t_acme",
               "location_label": "notes$reports_bridge/t_acme", "state": "provisioned", "version": 41}
    own = {**binding, "id": "0192b7a4-b000-7000-8000-0000000000e4", "service": "main", "mode": "database",
           "manager": "app", "instance_id": None, "database_name": "notes_acme", "schema_name": None,
           "location_label": "eu-1 / prod", "state": "ready"}
    credentials = {"type": "postgresql", "provider": "postgresql", "host": "db.internal", "port": 5432,
                   "username": "notes$reports_t_4b1e2a9c0d11", "password": "s3cret/+=",
                   "uri": "postgresql://notes$reports_t_4b1e2a9c0d11:s3cret%2F+=@db.internal:5432/"
                          "notes$reports_bridge?sslmode=require",
                   "database": "notes$reports_bridge", "sslmode": "require", "search_path": "t_acme",
                   "service": "reports", "mode": "schema", "expires_at": "2027-01-01T00:00:00Z"}
    shared = {k: v for k, v in credentials.items() if k != "search_path"}
    shared.update({"service": "main", "mode": "shared", "username": "notes_app", "database": "notes_shared",
                   "uri": "postgresql://notes_app:s3cret%2F+=@db.internal:5432/notes_shared?sslmode=require"})

    def call(operation: str, args: dict, method: str, path: str, response: dict, *, query: dict | None = None,
             body: dict | None = None, status: int = 200) -> dict:
        return {"operation": operation, "args": args, "request": {"method": method, "path": path,
                "query": query or {}, "body": body}, "status": status, "response": response}

    at = {"tenant": tenant, "service": "reports"}
    calls = [
        call("bindings", {"tenant": tenant}, "GET", base, {"items": [own, binding]}, query={"tenant": tenant}),
        call("binding", at, "GET", base + "/reports", binding, query={"tenant": tenant}),
        call("register_binding", {"tenant": tenant, "service": "main", "location_label": "eu-1 / prod",
             "database_name": "notes_acme"}, "PUT", base + "/main", own,
             body={"tenant": tenant, "location_label": "eu-1 / prod", "database_name": "notes_acme"}),
        call("binding_ready", at, "POST", base + "/reports:ready", {**binding, "state": "ready"},
             body={"tenant": tenant}),
        call("binding_deleted", at, "POST", base + "/reports:deleted", {**binding, "state": "retiring"},
             body={"tenant": tenant}),
        call("binding_credentials", {**at, "purpose": "runtime"}, "POST", base + "/reports/credentials", credentials,
             body={"tenant": tenant, "purpose": "runtime"}),
        call("binding_credentials", {**at, "purpose": "migrate"}, "POST", base + "/reports/credentials", credentials,
             body={"tenant": tenant, "purpose": "migrate"}),
        call("app_binding_credentials", {"service": "main", "purpose": "runtime"}, "POST", base + "/main/credentials",
             shared, body={"purpose": "runtime"}),
        call("binding_credentials", {**at, "purpose": "runtime"}, "POST", base + "/reports/credentials",
             {"type": "urn:matura:problem:tenant-suspended", "title": "Conflict", "status": 409,
              "detail": "the tenant is suspended"}, body={"tenant": tenant, "purpose": "runtime"}, status=409),
    ]
    return {"description": "The bindings calls (technical specification §7.9). For each: make the call named by "
                           "'operation' with 'args' against a server that checks 'request' (method, path, query, JSON "
                           "body) and answers 'status' and 'response'; the result must hold the response's values, and "
                           "a status of 400 or more must fail with it. A client must refuse binding_credentials "
                           "without a tenant rather than ask for the app binding's login.",
            "app": app, "calls": calls}


def main() -> None:
    vectors = json.loads(FILE.read_text())
    vectors["description"] = ("Test vectors for any Matura integration (contract §10): webhook signatures, access "
                              "tokens and applying events to the contract tables. Every SDK runs them.")
    vectors["tokens"], revocations, vectors["perms_ref"] = tokens()
    vectors["apply"] = apply_section()
    vectors["invalid_events"] = invalid_events_section()
    vectors["revocation"] = revocation_section(revocations)
    vectors["bindings"] = bindings_section()
    FILE.write_text(json.dumps(vectors, indent=2) + "\n")


if __name__ == "__main__":
    main()
