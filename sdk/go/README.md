# Matura SDK for Go

`github.com/marunsct/Platform/sdk/go` (package `matura`) verifies Matura access tokens, checks permissions, receives
signed webhooks, and keeps the `matura_*` contract tables current in PostgreSQL (contract:
`docs/spec/03-app-integration-contract.md`). It uses the standard library and pgx v5 only.

The Python and TypeScript SDKs also verify tokens, check permissions, receive webhooks, keep the contract tables and
route tenants, but the three are not equal. Only this one has plan entitlements, usage and quotas
(`Client.Entitlements`, `RecordUsage`, `ConsumeQuota`, `EntitlementCache`) and field encryption under tenant keys
(`FieldCipher`). Only the Python one has FastAPI and Celery integration and a migration runner.

No version of the module is released yet. To build against your copy of the Matura repository:

```sh
go mod edit -replace github.com/marunsct/Platform/sdk/go=/path/to/matura/sdk/go
go mod tidy                 # after your code imports it
```

`go get github.com/marunsct/Platform/sdk/go` fetches it from GitHub if you can reach the repository.

## Verify tokens (net/http)

```go
verifier, err := matura.NewVerifier(matura.VerifierOptions{
	Issuer: "https://id.example.com/realms/matura", Audience: "notes",
})

mux := http.NewServeMux()
auth := matura.Middleware(verifier)
mux.Handle("GET /notes", auth(matura.RequirePermission("note.read")(http.HandlerFunc(listNotes))))
mux.Handle("POST /notes", auth(matura.RequireTenant()(matura.RequirePermission("note.write")(http.HandlerFunc(addNote)))))

func listNotes(w http.ResponseWriter, r *http.Request) {
	p, _ := matura.PrincipalFrom(r.Context()) // UserID, TenantID, WorkspaceID, Roles, Permissions, PlacementMode, …
	…
}
```

Keys come from `<issuer>/protocol/openid-connect/certs` and are cached for 5 minutes; a token signed with an unknown
key fetches them again (at most every 10 seconds). A token signed with a key already held never waits for a fetch (an
expired cache is refreshed beside it), so a slow or unreachable endpoint does not hold up the app, and the known keys
keep working. A token with an unknown key waits at most 2 seconds (`UnknownKeyWait`) while other keys are held. While
no key could be loaded at all, errors wrap `ErrKeysUnavailable` instead of `ErrInvalidToken`, and `Middleware` answers
503 with `Retry-After`: answer the same outside it, so that an outage signs nobody out.
RS256/384/512, PS256 and ES256/384 are accepted; `none` and `HS*` never are. Clock leeway is 30 seconds.
Only access tokens pass: ID, refresh and logout tokens are refused, although they carry the same audience
([contract §2.1](../../docs/spec/03-app-integration-contract.md)).

To refuse revoked tokens before they expire, give the verifier a set and keep it current in every process (the set is
per process and fail-open: contract §2.2):

```go
revs := matura.NewRevocations()                  // VerifierOptions{…, Revocations: revs}
client := matura.NewClient(maturaURL, "notes", secret)
go revs.Poll(ctx, client, "notes", 0, onError)   // loads now, then every 5 s until ctx ends
```

`Middleware` answers 401 problem+json for a missing or bad token; `RequirePermission`, `RequireRole`,
`RequireTenantRole` and `RequireTenant` answer 403. Check permissions (`p.Has("note.write")`, `*` grants all), not
role names. Outside a middleware chain: `matura.Authenticate(ctx, verifier, r)` and `p.RequirePermission(...)`, which
return errors wrapping `ErrInvalidToken` and `ErrForbidden`. When a token carries `perms_ref` instead of `perms`, call
`p.Expand(rolePermissions)` with the permissions per role from `matura_app_role`. The raw claims are in `p.Claims`.

Access to an app is only through roles. Your manifest's `owner_role` is the role an organisation's **owners** hold
without a grant; `default_role` is only the role Matura suggests when an admin gives one, never granted by itself. A
member who was given nothing gets a valid token with empty `p.Roles` and `p.Permissions`: `RequirePermission`
answers 403, so show such a person a "no access" page rather than an error
([contract §2](../../docs/spec/03-app-integration-contract.md#2-the-access-token)).

To create the token's tenant, user and membership rows on first sight (just in time, version 0):

```go
contract := matura.NewContract()
auth := matura.Middleware(verifier, matura.OnPrincipal(func(r *http.Request, p *matura.Principal) error {
	return contract.ApplyPrincipal(r.Context(), ownerPool, p)
}))
```

## The user's organisations

An app that draws its own switcher lists them from its backend with the user's access token (contract §2.4):

```go
client := matura.NewClient(maturaURL, "notes", secret)
orgs, err := client.MyTenants(r.Context(), userToken) // orgs[i].Slug, .Name, .Selectable, .Reason
```

It answers for the token's app and user only; the app's secret is not sent.

## Create the contract tables

```go
err := contract.Create(ctx, ownerPool, true) // true: shared-mode row-level security
```

`matura.PostgresSQL` and `matura.PostgresSharedRLSSQL` are `docs/contract/sql/postgres.sql` and
`postgres-shared-rls.sql` (the tests check the copies are identical), for your own migration tool. Other databases:
`docs/contract/sql/`.

## Shared mode: scope each transaction to the tenant

```go
err := matura.WithTenant(ctx, appPool, p.TenantID, func(tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id, title FROM notes`) // RLS limits rows to the tenant
	…
})
// or, inside a handler behind Middleware:
err := matura.WithPrincipalTenant(r.Context(), appPool, func(tx pgx.Tx) error { … })
```

Both run `set_config('matura.tenant_id', $1, true)` at the start of the transaction (`matura.SetTenant` does it in a
transaction you already have). Connect `appPool` as a role that owns nothing and has no `BYPASSRLS`, and `ownerPool`
as the owner of the tables: the contract tables' policies do not bind it, so the webhook handler and `Sync`, which
write every tenant's rows, use it. `ApplyPrincipal` also works as the runtime role inside the principal's own
tenant transaction.

## Every storage mode: TenantPool

With platform-managed placements (technical specification §7), `TenantPool` routes each transaction to the tenant's
storage and scopes it, in shared, schema and database mode, so the code does not depend on the mode.

```go
tenants := matura.NewTenantPool(matura.NewClient(maturaURL, "notes", secret), "notes", nil) // one per process
defer tenants.Close()

// behind Middleware: the request's tenant
err := tenants.WithPrincipalTenant(r.Context(), func(tx pgx.Tx) error {
	rows, err := tx.Query(r.Context(), `SELECT id, title FROM notes`) // this tenant's rows only
	…
})
if matura.WriteTenantError(w, err) { // 503 tenant-not-ready with Retry-After, 403 tenant-suspended
	return
}
// a background job: the id from its payload
err = tenants.WithTenant(ctx, job.TenantID, run)
```

- The transaction commits when the function returns nil and rolls back otherwise; the `pgx.Tx` refuses everything
  afterwards (do not keep what its `Conn` returns). It starts with `matura.tenant_id`, `application_name`
  (`<app>:<tenant>`), `search_path` in schema mode (the tenant's schema, then `public`, for extensions) and, from the request's principal, `matura.user_id` and
  `matura.workspace_id`.
- Shared mode relies on your row-level security policies; write them with
  `nullif(current_setting('matura.tenant_id', true), '')::uuid`. A shared connection is reset (settings, temporary
  tables, cursors, listens, advisory locks) before it is used again, and a cancelled one is closed.
- Schema tenants share a database (as shared tenants do): `NOTIFY` and advisory locks cross tenants, and table names
  and sizes can be read. Put the tenant in channel names and lock keys, and use database mode where a tenant needs
  that separation ([guide](../../docs/guide/designing-apps-for-matura.md#73-storage-modes)).
- Errors wrap `ErrTenantNotReady`, `ErrTenantSuspended`, `ErrNoTenant` or `ErrNotRouted` (app-managed storage is not
  routed).
- Credentials are kept in memory and asked for again after `MaxAge` (60 s). Pass every event you receive to
  `tenants.HandleEvent` and a change takes effect at once in that process. While maturad cannot be reached, a tenant
  already served is served until its credentials expire, at most an hour.
- Matura replaces database passwords in place (`expires_at`). A refused login is not passed on: the password is asked
  for again and the connection retried before your code runs, so a rotation fails no request.
- `TenantPoolOptions` bounds the pools (`MaxPools` 200, one in use is never closed; `IdleTimeout` 10 minutes;
  `MaxConns` 5 per schema or database tenant, `SharedMaxConns` 10) and `Configure` adjusts each pool (TLS, tracing).

## A cache per tenant (Valkey or Redis 7+)

For a service of kind `valkey` in the manifest, `TenantKeys` gives each tenant's names and login; bring your own
client library.

```go
keys := matura.NewTenantKeys(client, "notes", "cache", nil) // one per process
space, err := keys.ForPrincipal(ctx)
// log the client in with space.Credentials (go-redis: CredentialsProviderContext = keys.Login(space.TenantID))
rdb.Set(ctx, space.Key("greeting"), "hello", time.Minute)
rdb.Publish(ctx, space.Channel("events"), "changed")
```

Start **every** key and channel with `Key` and `Channel`. In the `shared` mode all shared tenants log in as one user
and this prefix is the only thing that keeps them apart; in the `tenant` mode the server refuses anything outside it.
When the server answers `WRONGPASS`, call `keys.Expire(tenant, password)` and connect again. Pass your events to
`keys.HandleEvent`.

## Receive webhooks

```go
mux.Handle("POST /matura/events", matura.NewWebhookHandler(os.Getenv("MATURA_WEBHOOK_SECRET"), contract, ownerPool))

contract.On("matura.placement.provisioned", func(ctx context.Context, db matura.Executor, e *matura.Event) error {
	var p matura.Placement
	if err := e.Decode(&p); err != nil {
		return err
	}
	return migrateTenant(ctx, p) // runs in the event's transaction; an error rolls back and Matura retries
})
```

The handler checks `Matura-Signature` (5 minutes tolerance; Matura sends one `v1`, signed with the endpoint's one
secret, which cannot be rotated yet; `WebhookHandler.Secrets` takes several, for example while an endpoint is being
replaced by another), refuses a body over 1 MiB (`MaxBytes`), skips event ids already in `matura_inbox`, applies the
change with the version rule and
runs your hooks in one transaction. It answers 204, 401 (bad signature), 400 (not a Matura event) or 500 (database or
hook error, so Matura retries; `OnError` sees it). Hooks are registered by object (`"membership"`), exact type or
`"*"`.

The version rule: a row is kept only when the incoming `version` is newer, so order and duplicates do not matter.
Missing tenants, users and workspaces are created as version-0 stubs, a renamed role renames its grants, and a
placement sets the tenant's `data_mode` under its own version (`placement_version`).

## Apply the change feed

```go
client := matura.NewClient("https://id.example.com", "notes", os.Getenv("MATURA_CLIENT_SECRET"))
sync := &matura.Sync{Client: client, App: "notes", Contract: contract, DB: ownerPool}
n, err := sync.CatchUp(ctx, 0) // at start-up and hourly; snapshots first, and again if the cursor expired (HTTP 410)
```

`client.Changes` and `client.Snapshot` are the raw calls; `matura.SnapshotEvents` turns a snapshot into events.

A snapshot adds and updates rows and removes none. After an expired cursor, roles deleted meanwhile (and their grants)
and tenants that disabled the app or were deleted need the app's own reconciliation
([contract §7](../../docs/spec/03-app-integration-contract.md#7-change-feed)).

## Contract tables in every tenant's storage

`Sync` and `NewWebhookHandler` write one database. With tenants in `schema` or `database` mode the `matura_*` tables are
in each tenant's storage; `TenantSync` keeps them all (technical specification §7.8):

```go
sync := &matura.TenantSync{Client: client, App: "notes", Contract: contract, OnEvent: tenants.HandleEvent}
mux.Handle("POST /matura/events", matura.NewTenantWebhookHandler(os.Getenv("MATURA_WEBHOOK_SECRET"), sync))
report, err := sync.CatchUp(ctx, 0) // at start-up and at least hourly
```

It writes as the owner of each storage, after your migrations created the tables. Each storage keeps its own place in
the feed: one that is unreachable, suspended, not migrated or whose hook fails is in `report.Waiting` or
`report.Failed`, holds nobody back, and gets the same changes later; new and moved storage gets a full copy. The handler
answers 204 although a storage could not be written, so **run `CatchUp` periodically** or that event is lost.
`report.Retiring` lists tenants being deleted. `AppManaged` gives the URL of storage the app created itself.

## Data placement

An app with more than one service (technical specification §7.9) uses `Bindings`, `Binding`, `RegisterBinding`,
`BindingReady`, `BindingDeleted` and `BindingCredentials(ctx, app, tenant, service, purpose)`; the placement calls are
those of the service `main`. `AppBindingCredentials` returns the login the app's shared tenants use, which no tenant
narrows.

```go
pl, err := client.Placement(ctx, "notes", tenantID)                            // Mode, Manager, State
cr, err := client.Credentials(ctx, "notes", tenantID, matura.PurposeMigrate)   // platform-managed; keep in memory
pl, err = client.RegisterPlacement(ctx, "notes", tenantID, matura.StorageRegistration{
	LocationLabel: "eu-1", DatabaseName: "notes_acme"})                       // storage the app created
pl, err = client.PlacementReady(ctx, "notes", tenantID)                        // after migrating
pl, err = client.PlacementDeleted(ctx, "notes", tenantID)                      // after deleting a retiring tenant's data
```

## Entitlements and encrypted fields

```go
features := &matura.EntitlementCache{Client: client, App: "notes"} // one per process
if features.Has(ctx, tenantID, "export") { … }

cipher := &matura.FieldCipher{Client: client, App: "notes"} // one per process
sealed, err := cipher.Encrypt(ctx, tenantID, []byte(email), []byte("users.email:"+id))
plain, err := cipher.Decrypt(ctx, tenantID, sealed, []byte("users.email:"+id))
```

`EntitlementCache` keeps a tenant's entitlements for 30 s (`TTL`). Older ones are returned at once and refreshed in the
background, so only a tenant it does not hold waits for maturad; while maturad cannot be reached, `Get` returns the
stale entry with the error and asks again after 5 s at the earliest. It holds at most 10,000 tenants (`MaxTenants`).
Call `Forget` on `matura.tenant.updated`.

`FieldCipher` keeps plaintext data keys in memory only: a tenant's key for new values for an hour (`MaxAge`), keys that
opened values for 5 minutes, at most 10,000 (`MaxKeys`). Call `Forget(tenant)` on `matura.tenant.deleted`.

## Resource permissions (OpenFGA)

With an authorization model in the manifest (contract §11); maturad answers 501 when it runs without OpenFGA.

```go
err := client.WriteRelations(ctx, "notes", tenantID, []matura.Tuple{
	{User: "user:" + p.UserID, Relation: "owner", Object: "document:" + docID}}, nil)
ok, err := client.Check(ctx, "notes", tenantID, "user:"+p.UserID, "editor", "document:"+docID)
res, err := client.BatchCheck(ctx, "notes", tenantID, checks, matura.CheckOptions{Fresh: true})
ids, err := client.ListObjects(ctx, "notes", tenantID, "user:"+p.UserID, "viewer", "document")
```

## Testing with maturatest

```go
iss, _ := maturatest.NewIssuer("", "notes")
verifier := iss.Verifier() // trusts iss, no network
token, _ := iss.Token(maturatest.TokenOptions{TenantID: tid, Perms: []string{"note.read"}})

body, header, _ := maturatest.SignedEvent([]byte("whsec_test"), event, time.Time{})
```

## Developing

```sh
cd sdk/go
export MATURA_TEST_DATABASE_URL='postgres://postgres@localhost:5432/postgres?sslmode=disable'  # a superuser
go vet ./... && go test -race ./...
```

The tests run `docs/contract/test-vectors.json` (signatures, tokens, and the apply sequence against PostgreSQL).
Each database test creates and drops its own database; without the variable those tests are skipped.
