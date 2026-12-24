# Moving from Auth0, Clerk or Keycloak

`matura import` brings people, their organisations and their roles from another identity system into Matura.
It converts the other system's export and sends it to `POST /admin/v1/users:import`. Passwords are not moved:
hashes differ between systems, and Keycloak keeps its own. People set a new password with the link
`--send-password-email` sends them, or sign in through their company's SSO once it is connected.

```sh
go build -o matura ./cmd/matura          # needs Go 1.27
export MATURA_URL=https://id.example.com
./matura login                           # as an operator; an operator token (mop_...) is refused for imports
./matura import auth0 --users users.ndjson --tenant acme --tenant-name "Acme" --owners ana@acme.com --dry-run
./matura import auth0 --users users.ndjson --tenant acme --tenant-name "Acme" --owners ana@acme.com --send-password-email
```

Always run with `--dry-run` first: it prints what would be imported. Imports can be run again safely, because
accounts are found by email and existing memberships are kept. The command exits with status 1 when any person,
membership or role could not be imported, and lists each problem.

| From | Export to give `--users` | Organisations |
|---|---|---|
| Auth0 | the bulk user export job's file (JSON or JSON lines) | `app_metadata.tenant` (slug) and `app_metadata.tenant_role` when your app kept them there, otherwise `--tenant` |
| Clerk | `GET /v1/users` of the Backend API (JSON), or the dashboard's CSV export: an address is verified only when `verified_email_addresses` lists it | `--memberships` with `GET /v1/organization_memberships` (JSON); `org:admin` becomes admin |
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
same import, listing the new owner (with your own access token, not an operator token):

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

## Long imports

An access token lasts five minutes, and a large import takes longer. After `matura login` the command renews your
sign-in as it goes: `--state` is all you need, to record how far it got. Without a browser, give it a command that gets
a new token:

```sh
export MATURA_TOKEN_COMMAND=./operator-token.sh   # a command that prints a token, and nothing else
./matura import auth0 --users users.ndjson --state acme-import.state
```

`MATURA_TOKEN_COMMAND` is run by the shell (`sh -c`; `cmd /C` on Windows) at the start, again before a request when
the token's `exp` is less than a minute away, and when maturad answers 401, after which that request is sent once
more. While it is set, `MATURA_TOKEN` is not used. The command may ask for something on the terminal; what it writes to
standard error is shown. It is one command an operator trusts with their sign-in: keep the script and its secrets
readable by you alone.

For `operator-token.sh`, wrap the `curl` of [Scripts and CI](kubernetes.md#scripts-and-ci) so that it prints the
token instead of exporting it. A one-time code works once, so the script must wait for the next 30-second step if it
has just used the current one. Without such an account, make the script ask you for the code, or run the import again
with a new `MATURA_TOKEN` each time it stops: with `--state` it goes on where it stopped.

`--state FILE` records the number of batches sent (and the totals; no names or addresses), after each one. Run the
same command again and it sends only what is left. It refuses to skip anything when the batches already sent are not
the first ones of the new run: another export, `--url`, `--batch`, `--send-password-email`, or a flag that changes who
the people are. People not yet sent may be corrected in the export. A batch that maturad answered counts as sent even
when some people in it failed (the run still exits with status 1): to try them again, run without `--state`, or delete
the file. Delete it too before an unrelated import.

Each batch runs as a job in maturad (`POST /admin/v1/users:import` with `Prefer: respond-async`; see
`GET /admin/v1/jobs/{id}` in `api/openapi.yaml`): the command sends it, then asks every two seconds how it is doing until
it has ended, so a slow identity provider or a cut connection no longer loses the batch's results, and a replica that
restarts meanwhile has another replica start the batch again (an import may be repeated). A maturad from before jobs
answers each batch at once, and the command takes that answer as before. `--timeout` (default 30 minutes) is how long
one batch may take, its wait included, not the whole run; a batch that is still running then goes on in maturad, and
running the command again finds what it made.

| Exit status | Meaning |
|---|---|
| 0 | everyone was imported |
| 1 | the import ran to the end; some people, memberships or roles could not be imported (listed) |
| 2 | bad flags, export or state file, or a request failed other than with 401 |
| 3 | signed out: maturad answered 401, or the token command failed at the start or after a 401 |

When a run stops early, it prints how many batches were sent and the command that resumes it.
