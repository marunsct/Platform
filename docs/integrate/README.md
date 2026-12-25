# Add Matura to your app

One file for each stack. Each is complete: the manifest, the settings, the code to add, and the command that proves
sign-in works. Copy it into your app's repository, or give it to a coding agent.

| Your app | File | What it uses |
|---|---|---|
| Python, FastAPI | [fastapi.md](fastapi.md) | [`matura.signin`](../../sdk/python/README.md#sign-people-in) |
| Next.js, App Router | [nextjs.md](nextjs.md) | [`@matura/sdk/signin`](../../sdk/typescript/README.md#nextjs-app-router) |
| Node.js, Express | [express.md](express.md) | [`@matura/sdk/signin`](../../sdk/typescript/README.md#express) |
| Go, net/http | [go.md](go.md) | [`maturasignin`](../../sdk/go/README.md#sign-people-in-nethttp) |

**To see it run**, start an [example](https://github.com/marunsct/Platform/tree/main/examples): FastAPI, Go, an MCP server for AI agents, Next.js and Express. **For React
pages**, [`@matura/react`](https://github.com/marunsct/Platform/tree/main/sdk/react) has a user menu, an organisation switcher and `useUser()`; it works with every kit.

**Another language or framework.** Any OpenID Connect library signs people in: authorisation code with PKCE, then on every
request check the access token's signature, issuer, audience (your client id) and expiry, and that it is an access token
([contract §2.1](../spec/03-app-integration-contract.md)). To build the whole kit, follow
[contract §13](../spec/03-app-integration-contract.md#13-the-sign-in-kit); the same command proves it:

```sh
matura-conformance signin --app http://localhost:8000 --page /notes --forbidden /admin --step-up /admin --api /api/notes
```

**An API without pages** needs no kit: it checks bearer tokens
([Python](../../sdk/python/README.md), [TypeScript](../../sdk/typescript/README.md#verify-tokens-express-nextjs),
[Go](../../sdk/go/README.md)). For AI agents and MCP servers see the [agents guide](../guide/agents.md) and
[`examples/mcp`](https://github.com/marunsct/Platform/tree/main/examples/mcp).

## After sign-in

- **People who are not signed in** (names, members, removals): create the [contract tables](../contract/sql/README.md), name
  `events.webhook_url` in the manifest, verify `Matura-Signature` on the raw body, record the event id, apply by `version`
  and answer 2xx, also to types you do not know. Read the change feed at start-up and hourly, and poll the revocations
  ([level 2](../guide/designing-apps-for-matura.md#8-keeping-the-directory-in-sync-level-2)).
- **Prove that organisations stay apart**, against a development database:

  ```sh
  matura-conformance --app http://localhost:8000 --manifest matura.yaml --webhook-secret "$MATURA_WEBHOOK_SECRET"
  ```

  It prints the issuer, audience and secret to start the app with ([conformance kit](../guide/conformance.md)).
- **Storage for each organisation**: [the developer guide](../user-guide/developers.md#storage-per-organisation).

If something does not work, `matura doctor` checks the address, the clocks, your sign-in and the versions, each with its fix.

## Five mistakes to avoid

1. **One database role in shared mode.** Row-level security does not bind the role that owns the contract tables, nor
   a superuser. Use an owner role and a runtime role, and check at start-up: Python `check_runtime_role`, TypeScript
   `checkRuntimeRole`, Go `maturapg.CheckRuntimeRole`.
2. **An empty webhook secret.** Refuse to start without `MATURA_WEBHOOK_SECRET`; a signature made with an empty key proves
   nothing.
3. **Ignoring `perms_ref`.** A token of a person with more than 40 permissions carries it instead of `perms`. Read them
   from `matura_app_role` (the SDKs' `RolePermissions`); do not read "no `perms`" as "everything" or as "nothing".
4. **Trusting `tid` without membership.** Take the organisation from the token, never from a header or address, and
   remember that a removed member's token lives for minutes: check `matura_membership` or poll the revocations.
5. **Printing secrets in CI.** `matura app apply --secrets-file PATH` writes them to a file only you can read. Give each job
   an operator token of its own (`matura token create`), not a person's.

[`check.sh`](check.sh) follows the four files in an empty folder and runs the proof: run it after a change to one of them or
to a kit.
