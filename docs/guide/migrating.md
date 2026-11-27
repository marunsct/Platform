# Moving from Auth0, Clerk or Keycloak

`matura import` brings people, their organisations and their roles from another identity system into Matura.
It converts the other system's export and sends it to `POST /admin/v1/users:import`. Passwords are not moved:
hashes differ between systems, and Keycloak keeps its own. People set a new password with the link
`--send-password-email` sends them, or sign in through their company's SSO once it is connected.

```sh
go build -o matura ./cmd/matura          # needs Go 1.27
export MATURA_URL=https://id.example.com MATURA_TOKEN=<operator token>
./matura import auth0 --users users.ndjson --tenant acme --tenant-name "Acme" --owners ana@acme.com --dry-run
./matura import auth0 --users users.ndjson --tenant acme --tenant-name "Acme" --owners ana@acme.com --send-password-email
```

Always run with `--dry-run` first: it prints what would be imported. Imports can be run again safely, because
accounts are found by email and existing memberships are kept. The command exits with status 1 when any person,
membership or role could not be imported, and lists each problem.

| From | Export to give `--users` | Organisations |
|---|---|---|
| Auth0 | the bulk user export job's file (JSON or JSON lines) | `app_metadata.tenant` (slug) and `app_metadata.tenant_role` when your app kept them there, otherwise `--tenant` |
| Clerk | `GET /v1/users` of the Backend API (JSON), or the dashboard's CSV export | `--memberships` with `GET /v1/organization_memberships` (JSON); `org:admin` becomes admin |
| Keycloak | the realm export (`realm-export.json`) or a users export | groups under `--group-prefix` become tenants: `/orgs/acme` makes tenant `acme`, and `/orgs/acme/admins` makes admins of it |

Other flags:

- `--role`: the tenant role for people put in `--tenant` (default `member`).
- `--map-role org:lead=admin`: maps a source role to a tenant role. It can be repeated.
- `--app-role devflow:viewer`: gives everyone an app role in every tenant they join. The app is enabled for the
  tenant if it is not already.
- `--batch`: how many people go in each request (default 500).

An organisation is created with the owners the import lists for it, so make sure each new organisation has one:
use `--owners` with `--tenant`, or include an owner in the export. The command sends an organisation's owners in one
request, even when that makes the request larger than `--batch`. If you call the API yourself, do the same.

An import gives no new owner to an organisation that already has one: only its owners make owners (portal, Members).
This applies to a person added to an export after the first run, to someone whose owner role was removed since, and
to an owner whose account failed in the first run while another owner's succeeded. Each is listed with `not made
owner`, and nothing else of that entry is imported; an existing owner can add them. Running the same import again
with unchanged owners reports nothing.

An organisation with no active owner (no active membership with the owner role) is recovered by an operator with the
same import, listing the new owner:

```sh
curl --fail -H "Authorization: Bearer $MATURA_TOKEN" -H 'Content-Type: application/json' \
  -d '{"users": [{"email": "ana@acme.com", "tenants": [{"slug": "acme", "tenant_role": "owner"}]}]}' \
  "$MATURA_URL/admin/v1/users:import"
```

An import adds your own operator account only to organisations that account owns; for any other, ask one of its
owners to add you.

The organisation's audit log records it as `tenant.owner_recovered`. An owner whose account is only deactivated
still counts as the owner: reactivate the account (`PATCH /admin/v1/users/{id}`) instead.

Disabled or blocked accounts are imported
deactivated. Keycloak service accounts are skipped; make them agents instead
([agents guide](agents.md)). Accounts the import creates carry `matura_import_source` and `matura_import_id`
attributes, so you can trace them back to the old system; accounts that already existed are matched by email and not
tagged.
