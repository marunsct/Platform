# Doing it through the API

A few tasks of an organisation have no portal page yet. This page gives the calls. They need someone comfortable with a
command line.

- [How to get ready](#how-to-get-ready)
- [How to export your organisation's record](#how-to-export-your-organisations-record)
- [How to set how long the audit log is kept](#how-to-set-how-long-the-audit-log-is-kept)
- [How to renew your organisation's encryption key](#how-to-renew-your-organisations-encryption-key)
- [How to run an access review](#how-to-run-an-access-review)

## How to get ready

The calls act as you, so they need an **access token**: the short-lived pass a program gets when you sign in through
it. The portal does not show its own. Ask your installation's operator for a client your program can sign in through
([how operators set one up](../guide/kubernetes.md#scripts-and-ci), "A person's sign-in instead"). An operator token
does not work here: it never acts as a member of an organisation.

```sh
export MATURA=https://id.example.com
export ORG=<organisation id>       # in the address of its pages: /portal/t/<id>
api() { curl -fsS -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' "$@"; }
```

A token works for a few minutes. When a call answers 401, get a new one.

## How to export your organisation's record

Owners. The file holds what Matura keeps about the organisation: members, invitations, roles, settings and the audit
log, without secrets. An app's own data is [another download](organisation-admins.md#how-to-download-an-apps-data).

```sh
api -X POST "$MATURA/v1/tenants/$ORG/exports"                   # note the id
api "$MATURA/v1/tenants/$ORG/exports/<id>"                      # until "state" is "ready"
api "$MATURA/v1/tenants/$ORG/exports/<id>/download" -o organisation.json
```

The file can be downloaded for 24 hours. One export runs at a time.

## How to set how long the audit log is kept

Owners set it; admins can read it. Events are kept for 400 days unless you choose 30 to 3650. A **legal hold** stops
all deletion until you turn it off, and needs a reason.

```sh
api "$MATURA/v1/tenants/$ORG/retention"
api -X PUT "$MATURA/v1/tenants/$ORG/retention" \
  -d '{"retention_days": 730, "legal_hold": true, "legal_hold_reason": "case 2026-14"}'
```

Send all three values each time. Older events are deleted within the hour and cannot be brought back.

## How to renew your organisation's encryption key

Owners. New secrets use the new version of the key. What the earlier versions protect can still be read.

```sh
api -X POST "$MATURA/v1/tenants/$ORG/keys:rotate"
```

## How to run an access review

Owners and admins. [What a review does](organisation-admins.md#how-to-review-who-has-access).

```sh
api -X POST "$MATURA/v1/tenants/$ORG/access-reviews" \
  -d '{"name": "2026 Q4", "due_at": "2026-12-31T17:00:00Z", "on_pending": "keep"}'     # note the id
api "$MATURA/v1/tenants/$ORG/access-reviews/<id>/items"                                # who holds what
api -X PATCH "$MATURA/v1/tenants/$ORG/access-reviews/<id>/items/<item>" -d '{"decision": "revoke"}'
api -X POST "$MATURA/v1/tenants/$ORG/access-reviews/<id>:complete"
```

Without `"on_pending": "keep"`, whatever nobody decided is revoked.
