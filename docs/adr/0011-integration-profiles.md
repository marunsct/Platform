# 0011 — Integration profiles: the manifest says how the app joins Matura

Status: accepted · 2026-12-03. The owner approved the recommendations of
[plug-and-play](../review/2026-12-02-plug-and-play.md) (D5, D7, D8), which name this record as package P2. Package P3
(the webhook address in the manifest) is part of it, because both are blocks of the same manifest. Built on branch
`launch-readiness`.

## Context

Contract §10 names four levels at which an app joins Matura: Level 0 behind a gateway, 1 with a standard OIDC login,
2 with the contract tables, 3 with storage made for each organisation. Nothing in the manifest said which one an app is
at. Three things followed:

- Matura could not tell customers what is and is not guaranteed for an app. "Is my data separate?" had no honest
  answer except from the isolation level, which says nothing of how the app signs people in.
- Matura waited for calls an app never makes (P0 fixed the main case with `tenancy.ready`).
- The webhook endpoint of an app was registered by hand after every installation
  (`POST /admin/v1/apps/{slug}/webhooks`), with its secret copied from one response.

## Decision

1. **The manifest gains an optional `integration` block** with one field, `profile`: `gateway`, `oidc`, `directory`
   or `placement`. They are Levels 0 to 3 of contract §10 under names that say what the app does. Absent means "not
   declared": Matura then guesses nothing and shows nothing. A stored manifest without the block loads and applies as
   before.

   | Profile | The app must | Matura guarantees |
   |---|---|---|
   | `gateway` | be reachable only through the gateway | only signed-in members who hold a role in the app reach it; the organisation and permissions are in headers |
   | `oidc` | have a generic OIDC login and check the token | the token names one organisation and the person's permissions there |
   | `directory` | also keep the contract tables (itself, or through `matura-sync`) | people and removals arrive within seconds; the change feed repairs gaps |
   | `placement` | also route to per-organisation storage | storage that only that organisation's credentials reach |

2. **The profile is the app's statement, not a measurement.** It does not change `tenancy` or `services`, which keep
   their meaning. It does not change the computed isolation level
   ([isolation levels](../guide/isolation-levels.md)): that rests on dated evidence and stays so. The profile is shown
   beside the level.
3. **Honest words.** For `gateway`, `oidc` and `directory` the guarantee ends at who gets in. The portal says
   "Protected at the door only: keeping organisations' records apart inside the app is the app's own work", and
   leaves it to the isolation level to show when more is proven. `placement` carries no such sentence, but it is held
   to the same rule: only the level can say "separate storage".
4. **Validation (422).** `integration.profile` must be one of the four. `placement` needs a postgres service that can
   run in the `schema` or `database` mode, because the profile claims storage made for each organisation. Unknown
   fields are refused as everywhere in the manifest (400).
5. **Where it is shown.** The preview of "Update from manifest" marks a change of the profile (`effect:
   "integration"`) and says what people will be told. The app's page in the operator area shows the profile and what
   it guarantees. An organisation's admins see it on the app's data page, from `integration` in
   `GET /v1/tenants/{tid}/apps/{app}/data`, beside the isolation level.
6. **The conformance kit reads it.** `matura-conformance` prints the declared profile at the top of its report (and
   as `profile` in the JSON report) with one sentence on what a pass means for it. It tests nothing differently:
   the kit tests what the app does through its API, not whether a gateway stands in front.
7. **The manifest names the webhook address (P3).** `events.webhook_url` follows the rules of the endpoint API: `https`
   (plain `http` only in a development installation), no credentials, no fragment, at most 2000 characters. Applying
   the manifest:
   - makes the app's webhook endpoint when none has that address, and answers its signing secret **once**, in the
     `webhook` member of the apply answer, as it does for a confidential client's secret. The answer is sent with
     `Cache-Control: no-store`, so an `Idempotency-Key` never stores it;
   - leaves the endpoint alone when one has the address already (applying again changes nothing and shows no secret);
   - changes the address of the endpoint made for the old address when the manifest names a new one, keeping its
     secret and position;
   - never deletes an endpoint. When the address is taken out, the preview and the apply say that the endpoint stays
     (`state: kept`) and a person deletes it under Webhooks;
   - writes `app.webhook.created` or `app.webhook.updated` to the installation's log, with `source: manifest` and
     never the secret.

   A dry run shows the same states and makes nothing. Which endpoint belongs to the manifest is found by address: no
   column marks it, so no migration was needed. An endpoint added by hand at the same address is the same endpoint.
   The secret is replaced as before, with `POST /admin/v1/apps/{slug}/webhooks/{id}:rotate-secret`, which the portal
   now offers as **Rotate secret** on each endpoint (a day of overlap).

   The endpoint model has no list of events, so the manifest has none either: an endpoint receives every event of
   the app's change feed, as before.

## Alternatives

- **Derive the profile** from `tenancy`, `services` and `conformance`. Rejected: nothing in them says whether a
  gateway stands in front or the app has a directory; a guess shown to customers would be worse than "not declared".
- **A profile that raises the isolation level.** Rejected (D5): labelling instead of a ban, and evidence for any
  claim of more.
- **A field on each of `tenancy` and `services`.** Rejected: the profile is a property of the app, not of one service.
- **A stored marker of which endpoint the manifest owns**, so that a changed address survives an endpoint moved by
  hand. Rejected for now: it needs a migration, and the address is what a person recognises. The cost: if a person
  changed the endpoint's address in the portal, the next apply with a different address makes a second endpoint.
- **Deleting the endpoint when the address is removed.** Rejected: a line left out by mistake would stop an app's
  events, and the secret could not be recovered.
- **Showing the secret in the portal only.** Rejected: `matura app apply` is how apps are registered; it prints the
  secret once as it prints a client's.

## Consequences

- Apps can say what they are; customers see it, with the honest limit.
- A manifest that names the webhook address registers the endpoint by itself; AgentCanvas needs one line.
- The manifest hash (`store.ManifestHash`) now covers both blocks. Changing the profile or the address makes recorded
  kit runs read as made for another version of the manifest, as for any change of the manifest. Re-run the kit.
- An older maturad refuses a manifest with the new blocks (unknown field, 400), so apply them after upgrading.
- The gateway (ADR 0013) and the claims and logout settings (P5) read `integration.profile` as the first thing that
  says what an app expects.
