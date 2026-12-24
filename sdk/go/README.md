# Matura SDK for Go

`github.com/marunsct/Platform/sdk/go` (package `matura`) verifies Matura access tokens, checks permissions, receives
signed webhooks, checks plan features and quotas, encrypts fields under tenant keys and calls maturad (contract:
`docs/spec/03-app-integration-contract.md`). It uses the standard library only.

What it does in your PostgreSQL database is the optional package `…/sdk/go/maturapg`, with pgx v5: the `matura_*`
contract tables (`Contract`, `Sync`, `TenantSync`, the webhook receivers) and transactions scoped and routed to a
tenant (`WithTenant`, `TenantPool`). An app that does not import it does not build pgx.

It needs Go 1.26 or later. [What each SDK has](../../docs/guide/designing-apps-for-matura.md#what-each-sdk-has).

```go
import (
	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)
```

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

A revocation covers tokens issued up to 5 seconds after it, and with a set a token without `iat` is refused. The set keeps
revocations for 15 minutes, or longer when the loaded list says so.

`Middleware` answers 401 problem+json for a missing or bad token; `RequirePermission`, `RequireRole`,
`RequireTenantRole` and `RequireTenant` answer 403. Check permissions (`p.Has("note.write")`, `*` grants all), not
role names. Outside a middleware chain: `matura.Authenticate(ctx, verifier, r)` and `p.RequirePermission(...)`, which
return errors wrapping `ErrInvalidToken` and `ErrForbidden`.

A token with over 40 permissions carries `perms_ref` instead of `perms`. Give the verifier a source for them, or
`RequirePermission` answers 500 for such a token (`ErrPermissionsNotExpanded`). `maturapg.RolePermissions` reads
`matura_app_role` and keeps it for 60 seconds; while it cannot be read, `Middleware` answers 503:

```go
matura.VerifierOptions{…, RolePermissions: maturapg.RolePermissions(appPool)} // or your own func(ctx, roles) ([]string, error)
```

The raw claims are in `p.Claims`.

Access to an app is only through roles. Your manifest's `owner_role` is the role an organisation's **owners** hold
without a grant; `default_role` is only the role Matura suggests when an admin gives one, never granted by itself. A
member who was given nothing gets a valid token with empty `p.Roles` and `p.Permissions`: `RequirePermission`
answers 403, so show such a person a "no access" page rather than an error
([contract §2](../../docs/spec/03-app-integration-contract.md#2-the-access-token)).

To create the token's tenant, user and membership rows on first sight (just in time, version 0):

```go
contract := maturapg.NewContract()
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

Shared mode needs **two database roles**: the owner of the tables, and a runtime role that row-level security binds. With one
role for both, every query sees every tenant's rows.

```sql
CREATE ROLE notes_owner LOGIN PASSWORD '…';                    -- migrations, webhooks, Sync
CREATE ROLE notes_app   LOGIN NOBYPASSRLS PASSWORD '…';        -- requests; then GRANT it the tables it uses
```

```go
err := contract.Create(ctx, ownerPool, true)     // true: shared-mode row-level security
err = maturapg.CheckRuntimeRole(ctx, appPool)    // at start-up: an error if the policies do not bind this role
```

`matura.PostgresSQL` and `matura.PostgresSharedRLSSQL` are `docs/contract/sql/postgres.sql` and
`postgres-shared-rls.sql` (the tests check the copies are identical), for your own migration tool. Other databases:
`docs/contract/sql/`.

## Shared mode: scope each transaction to the tenant

```go
err := maturapg.WithTenant(ctx, appPool, p.TenantID, func(tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id, title FROM notes`) // RLS limits rows to the tenant
	…
})
// or, inside a handler behind Middleware:
err := maturapg.WithPrincipalTenant(r.Context(), appPool, func(tx pgx.Tx) error { … })
```

Both run `set_config('matura.tenant_id', $1, true)` at the start of the transaction (`maturapg.SetTenant` does it in a
transaction you already have). The first use of a pool runs `CheckRuntimeRole` and logs an error when it
fails (`maturapg.AllowOwnerRole(pool)` turns that off, for an app that filters by tenant itself). Connect `ownerPool`
as the owner of the tables: the contract tables' policies do not bind it, so the webhook handler and `Sync`, which
write every tenant's rows, use it. `ApplyPrincipal` also works as the runtime role inside the principal's own
tenant transaction.

## Every storage mode: TenantPool

With platform-managed placements (technical specification §7), `TenantPool` routes each transaction to the tenant's
storage and scopes it, in shared, schema and database mode, so the code does not depend on the mode.

```go
tenants := maturapg.NewTenantPool(matura.NewClient(maturaURL, "notes", secret), "notes", nil) // one per process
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
- Credentials are kept in memory and used for `MaxAge` (60 s) at most without maturad confirming them; a tenant in
  steady use never waits for that, since they are renewed beside the requests from 45 s on. A refusal (suspended, not
  ready) is remembered for 5 s. Pass every event you receive to `tenants.HandleEvent` and a change takes effect at once
  in that process. While maturad cannot be reached, a tenant already served is served until its credentials expire, at
  most an hour.
- Matura replaces database passwords in place (`expires_at`). A refused login is not passed on: the password is asked
  for again and the connection retried before your code runs, so a rotation fails no request.
- `TenantPoolOptions` bounds the pools (`MaxPools` 200, one in use is never closed; `IdleTimeout` 60 s, and 10 minutes
  for the shared tenants' pool; `MaxConns` 5 per schema or database tenant, `SharedMaxConns` 10) and `Configure` adjusts
  each pool (TLS, tracing). Set `Replicas` to the number of processes of your app: when a tenant's plan has a
  `connection_limit`, each pool then keeps to its part of it. A transaction that gets no connection within
  `AcquireTimeout` (5 s), or whose database takes no more, fails with `ErrTenantNotReady` (503).
  [Sizing](../../docs/guide/sizing.md#connections-of-your-apps).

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
mux.Handle("POST /matura/events", maturapg.NewWebhookHandler(os.Getenv("MATURA_WEBHOOK_SECRET"), contract, ownerPool))

contract.On("matura.placement.provisioned", func(ctx context.Context, db maturapg.Executor, e *matura.Event) error {
	var p matura.Placement
	if err := e.Decode(&p); err != nil {
		return err
	}
	return migrateTenant(ctx, p) // runs in the event's transaction; an error rolls back and Matura retries
})
```

The handler checks `Matura-Signature` (5 minutes tolerance), refuses a body over 1 MiB (`MaxBytes`), skips event ids
already in `matura_inbox`, applies the change with the version rule and runs your hooks in one transaction. It answers 204, 401 (bad signature), 400 (not a Matura event) or 500 (database or
hook error, so Matura retries; `OnError` sees it). An empty secret panics when the handler is made. Hooks are registered by object (`"membership"`), exact type or
`"*"`.

**Changing the signing secret.** An operator gives the endpoint a new one with
`POST /admin/v1/apps/{app}/webhooks/{id}:rotate-secret`. For the overlap (a day unless asked otherwise) the header
carries one `v1` for each secret, so a receiver holding either accepts the event: give your app the new secret before
the overlap ends. `WebhookHandler.Secrets` also takes several, for example both of them, or while an endpoint is being
replaced by another.

Without `maturapg`, `matura.NewWebhookHandler(secret, apply)` checks and parses the same way and hands each event to
your `apply`; `matura.EventStatements(e)` is the SQL of the version rule for another PostgreSQL driver.

The version rule: a row is kept only when the incoming `version` is newer, so order and duplicates do not matter.
Missing tenants, users and workspaces are created as version-0 stubs, a renamed role renames its grants, and a
placement sets the tenant's `data_mode` under its own version (`placement_version`).

## Apply the change feed

```go
client := matura.NewClient("https://id.example.com", "notes", os.Getenv("MATURA_CLIENT_SECRET"))
sync := &maturapg.Sync{Client: client, App: "notes", Contract: contract, DB: ownerPool}
n, err := sync.CatchUp(ctx, 0) // at start-up and hourly; snapshots first, and again if the cursor expired (HTTP 410)
```

An event of a tenant that cannot be applied (its hook fails) holds back that tenant only; the next run starts with it. An
event that lacks a needed field is skipped. `CatchUp` logs both; `sync.CatchUpReport` returns them (`Applied`, `Skipped`,
`Blocked`). The error is for what concerns every tenant.

`client.Changes` and `client.SnapshotPage` are the raw calls, `client.SnapshotPages` reads a snapshot a page at a time
(1,000 rows a page by default; `Sync.SnapshotLimit`), `client.Index` the whole index, and `matura.SnapshotEvents`
turns a page into events. `client.Snapshot` asks for a snapshot in one answer, which maturad refuses above 5,000 rows
(`APIError.Problem` `too-many-rows`). An answer larger than 64 MiB is an error wrapping `ErrResponseTooLarge`, never a
cut one.

`contract.Apply` records each event id in `matura_inbox`. `Sync.CatchUp` and `TenantSync.CatchUp` delete ids older
than 7 days, at most once an hour per value, in transactions of their own (at most 100,000 ids a time). An app that
runs neither calls `contract.PruneInbox` itself (10,000 ids a call; it returns how many).

A snapshot adds and updates rows. After the whole snapshot, `Sync.Bootstrap` (and `TenantSync` for a storage that
starts afresh) repairs what it cannot carry as rows: roles deleted meanwhile are marked deleted and their grants
revoked, tenants that turned the app off or are being deleted get the events they missed with the app's hooks
(`contract.ApplyLeft`), and tenants that were purged are marked deleted with the hooks of `matura.tenant.deleted`
(`contract.Reconcile`; [contract §7](../../docs/spec/03-app-integration-contract.md#7-change-feed)). Hooks must be
idempotent: a bootstrap repeated within 7 days runs none twice, a later one may.

## Contract tables in every tenant's storage

`Sync` and `maturapg.NewWebhookHandler` write one database. With tenants in `schema` or `database` mode the `matura_*` tables are
in each tenant's storage; `TenantSync` keeps them all (technical specification §7.8):

```go
sync := &maturapg.TenantSync{Client: client, App: "notes", Contract: contract, OnEvent: tenants.HandleEvent}
mux.Handle("POST /matura/events", maturapg.NewTenantWebhookHandler(os.Getenv("MATURA_WEBHOOK_SECRET"), sync))
report, err := sync.CatchUp(ctx, 0) // at start-up and at least hourly
```

It writes as the owner of each storage, after your migrations created the tables. Each storage keeps its own place in
the feed: one that is unreachable, suspended, not migrated or whose hook fails is in `report.Waiting` or
`report.Failed`, holds nobody back, and gets the same changes later; new and moved storage gets a full copy. The handler
answers 204 although a storage could not be written, so **run `CatchUp` periodically** or that event is lost.
A run that ends early, in a long first copy too, is continued by the next. `Timeout` (30 s) bounds each step (a page of
a tenant's copy, a storage's part of a feed page), not a whole copy. A catch-up stays connected to up to `Connections`
(32) storages while it runs. Webhooks go by placements asked for at most a minute ago; the tenant's own events end that.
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

## Calls to maturad: errors and retries

An error answer is an `*matura.APIError`: `Status`, `Problem` (the problem document's `type` without its
`urn:matura:problem:` prefix: `"tenant-suspended"`, `"tenant-not-ready"`, `"rate-limited"`, …; `matura.ProblemName`
also reads the earlier form, `https://matura.dev/problems/<name>`), `Detail`, `RetryAfter` and `Body`.

```go
var api *matura.APIError
if errors.As(err, &api) && api.Problem == "tenant-suspended" { … }
```

Calls that are safe to repeat are made up to 3 more times after 429, 502, 503, 504 and failed connections (not after a
timeout), waiting as `Retry-After` says or a short, growing time; a call gives up, with the last answer, rather than
wait past its context's deadline or over 30 seconds in all. That covers every GET and PUT, the POSTs that only read or
repeat harmlessly (credentials, data keys, permission checks and relation writes, usage and quotas), and the other
POSTs, which carry an `Idempotency-Key` made for each call. `Client.MaxRetries` sets the number (negative: never) and
`matura.WithoutRetry(ctx)` turns it off for one call; the tenant routers do so, as they serve held credentials
instead. Requests are sent with `User-Agent: matura-sdk-go/<version>`.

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

The tests run `docs/contract/test-vectors.json` (signatures, tokens, field encryption, quotas, errors, bindings, and
the apply sequence against PostgreSQL).
Each database test creates and drops its own database; without the variable those tests are skipped.
