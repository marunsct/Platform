# Isolation levels

What Matura tells customers about how each app keeps organisations apart, how the level is worked out, and how it falls
back. For operators who read it and for developers who want their app to hold a higher level. The design is the
[isolation audit](../review/2026-12-02-isolation-audit.md) (section 5.4) and [ADR 0012](../adr/0012-app-data-map.md)
(sections 8 and 17); the checks behind it are the [conformance kit](conformance.md) and the isolation check of the
[data map](data-map.md#13-isolation-checks).

## What Matura does and does not do

Matura decides who may open each app, in which organisation and with which permissions. Inside an app that keeps all
organisations in one database, keeping them apart is the app's work. Matura cannot switch that on for an app that has no
code for it; it can **test** it, **check** it and **say what it found, with the date**. The level is that statement.

An app may also **declare how it joins Matura** (`integration.profile`, [integration profiles](integration-profiles.md)).
That statement is shown beside the level and never raises it: the level rests on dated evidence only.

## The five levels

| Level | What the customer is told | Needs |
|---|---|---|
| **Not declared** | Admins: "This app has not told Matura how it keeps organisations apart. Ask its maker if you need to know." Members are told nothing | Nothing declared: no data map, no `conformance` section, no kit run |
| **Door only** | "Matura controls who gets in. Separation inside the app is the app maker's statement. Do not put several organisations' confidential data in it." | The app declares a data map or a `conformance` section, or a kit run was recorded, and no evidence below counts |
| **Verified by probes (reported)** | "The operator of this service reported a test from outside with Matura's test kit on *date*: in *n* kinds of record, one organisation could not list another's records or read them by id, and could not change or delete them where the app declared that to the test. Matura did not run this test itself." | A current kit run, see the rule below |
| **Database-enforced** | "The database itself refuses another organisation's rows to the database login the app says it uses, for signed-in requests. Checked regularly; last on *date*." When the map leaves some tables to the app's code, the line says "in *n* of the *m* tables of its data map". | A current, passing database check on every database service that may be shared, with at least one table the database protects |
| **Separate storage** | "This organisation's data is kept in a schema or database that Matura made for it, reached with credentials of its own." | Storage that Matura makes for each organisation |

The level shown is the highest one the evidence supports. **Verified by probes** and **Database-enforced** are two
separate marks: an app can hold one or both, and the page says which. An app that holds both is shown as
Database-enforced, with the operator's test from outside named in its line.

**A reported problem caps the level.** When the latest kit run recorded for the manifest Matura holds found one
organisation reaching another's records (a failed `isolation/` or `probe/` check), the level is **Door only**, whatever
else holds, and the line says so: "A test from outside, reported by the operator of this service on *date*, found that
one organisation could reach another's records. Until a later test passes, Matura controls only who gets in: do not put
several organisations' confidential data in this app." A later passing run for the same manifest lifts it.

For example, an app whose data map is checked in its database and whose kit run counts holds both marks: it is shown as
*Database-enforced*, and the page says that it was also tested from outside. What a given app holds is on its page, with
the dates; it differs between installations.

## The rule, exactly

The level is worked out each time it is read, from what Matura holds. Nothing is stored, so nothing can go stale
unnoticed. Evidence **counts** only when all of these hold; otherwise it is shown as not counted, with the reason, and the
level falls back to the highest one the rest supports.

**A kit run counts for "Verified by probes" when**

1. it is the **latest** run recorded for the app (a newer failing run lowers the level even if an older one passed);
2. Matura **recorded it at most 30 days ago**. The date is Matura's own, the time of the record; a run is recorded
   when it ends, and one that says it ran more than 6 hours before it is posted is refused;
3. when Matura recorded it, it named **the manifest Matura held** (below), and that is still the manifest Matura holds;
4. it had **no failed check** (a failed `isolation/` or `probe/` check is a reported problem, above); and
5. **another organisation asked for a record of every kind by id**: for every resource of the manifest's
   `conformance.resources`, the checks `isolation/<kind>/list-other` and `isolation/<kind>/read-other` passed, and so did
   every other `isolation/` check of an endpoint the manifest declares. A resource with only `create` and `list` never
   lets the kit ask by id, so the run is **incomplete** and does not count; and
6. it was made with **version 1.3.0 or later** of the kit, which lists what it did not test.

A resource with no `update` or no `delete` endpoint does not stop the run from counting, because some records cannot be
changed or deleted. The kit cannot tell that from a route left undeclared, so the level then lists it under *Not covered*
by the kind's name. A skipped `probe/…` check does not lower the level; a failed one is a reported problem.

**The database check counts for "Database-enforced" when**, for every database service that may be shared between
organisations (its modes include `shared`):

1. the app's data map covers the service, says the **database** protects it (`protection: rls`), and names **at least
   one table** the database protects;
2. the latest isolation check **passed**. A check passes only when **every** table the map says the database protects
   was shown to hide other organisations' rows (two sampled organisations held rows there, and a session set to one saw
   only its own), and the policies that govern reading for the app's **runtime role** are ones the check login meets
   too (below). A table where that could not be shown makes the check **unproven**, never passed;
3. it used **the data map as it is now**; and
4. it ended **at most 30 days ago**. A check that could not be made at all (the database was restarting) leaves the
   verdict before it standing for a day, and no longer.

Tables the map says the app's own code protects (`protection: app`) are not looked into: they are listed under *Not
covered*, with the app's reason, and the line says in how many of the map's tables the database protects the rows. A
service whose tables all say the app protects them is never Database-enforced, whatever the service says.

**The runtime role's policies.** The isolation check reads the rows as the check login. That says something about the
app only when the app's own login sees no more: every policy that lets rows be read (permissive) and applies to the
`runtime_role` must apply to the check login too (`rls-role-policies`, which fails), and every restrictive policy that
holds the check login must hold the runtime role (`rls-role-unproven`). A policy whose condition looks at the role
itself (`current_user`, `pg_has_role`, …) cannot be shown from another login: unproven. Policies for `PUBLIC` apply to
both. Policies for writing only are not compared: the check is about reading.

**"Separate storage" holds** for an organisation when each of the app's database services has, for that organisation, a
binding that Matura manages (`manager: platform`), in its own schema or database (`mode: schema` or `database`), and is
ready. For the operator's view of the app (no organisation), it holds when the manifest allows nothing else: every
database service is platform-managed and offers only `schema` and `database`.

**Never claimed.** Where evidence is missing, old, for another version, or failing, the page says so in words ("The test of
the app from outside is not counted: it was made on 1 Oct 2026, more than 30 days ago") and never shows the higher level
with a footnote. A customer sees the date of the evidence the level rests on, and what it does **not** cover.

## Who vouches for a kit run, and what that leaves

Matura does **not** run the conformance kit: the installation's operator (or their CI) runs it against a copy of the
app and posts the result. Matura checks what it can when it records a run:

- **who records it.** A token records a run only for the app its scope names (`app-conformance:<app slug>`); the
  backup script's `evidence:write` token records no kit run. An operator's own sign-in may record one too. The record
  says who: `operator token "<name>"` or `an operator's own sign-in`, shown to operators;
- **for which manifest.** The kit's `registered_hash` must equal Matura's own hash of the manifest it holds at that
  moment (409 otherwise); Matura writes its own hash into the record, and the level compares that one;
- **when.** The record's time is Matura's; a run older than 6 hours is refused.

What it cannot check, said plainly: that the kit really ran, against which build, and that the app it ran against is
the one customers use. A holder of the app's `app-conformance:` token, or an operator, can post a passing result that
no run produced, or test a copy that differs from production. That is why the level says **(reported)** and the line
says "the operator of this service reported … Matura did not run this test itself", never that Matura tested the app.
A record of who posted each run stays in the installation's audit chain, which is tamper-evident. Treat "Verified by
probes (reported)" as the operator's signed statement, as you would a written assurance, and "Database-enforced" as the
stronger evidence: there Matura itself connects and counts.

What the database check leaves, in the same plain words: `runtime_role` is the map's statement of the login the app
uses; Matura cannot see which login the app's servers actually connect as, so the line says "the database login the app
says it uses". The check shows what the policies do for the organisations it samples, at the moment it runs.

## Which manifest a kit run is for

The kit hashes the manifest **file** it was given: `sha256:` and the digest of its JSON with the keys sorted and no white
space. Matura keeps the manifest in its own **stored form** (read, defaults filled, unknown fields dropped), so the two
hashes differ for most files. Both are recorded (ADR 0012 section 17):

- `manifest_hash`: the kit's hash of the file, as before;
- `registered_hash`: the kit's hash of the file **after Matura's own reading of it**, the form maturad stores. The kit
  needs nothing for this: it reads the file as maturad does. A file that maturad would refuse (a part of a manifest,
  say) sends none.

Matura compares `registered_hash` with its own hash of the stored manifest (`GET /admin/v1/apps/{slug}/isolation` shows
it as `manifest_hash` of the level) when it records the run, and refuses a run whose hash differs, or that sends none
(409). A changed manifest therefore makes the earlier kit run count for nothing until the kit has run again. A run
recorded before Matura checked this (an earlier build of this release) is shown as "recorded unchecked" and counts for
nothing.

## What the level never covers

Always listed on the page, whatever the level:

| Level | Not covered |
|---|---|
| Not declared, Door only | Everything inside the app |
| Verified by probes (reported) | Routes the app did not declare to the test, with the kinds of record that have no `update` or `delete` declared named (also under Database-enforced when both marks are held); background work; files and search indexes; public routes that need no sign-in; the rows in the app's database, which nobody has checked |
| Database-enforced | Public routes; background work, which may use a database login of its own; files and search indexes outside the data map; whether the app tells the database which organisation a request is for (only the test from outside shows that, and the line is added while that mark is missing); the tables the map says the app protects, with the reason; whatever the map lists as `outside` |
| Separate storage | Files, caches and search indexes outside the database; what the app keeps in memory or sends to other services |

A pass of either check is about the instance and the moment tested. The kit's result is **the operator's statement** that
the instance tested was the build they named: Matura cannot see which build the live app runs.

What an app maker can still do, by design: declare only some kinds of record in `conformance.resources` ("in *n* kinds
of record" is then true of those only, and *Not covered* says "routes the app did not declare"), or keep an
organisation's rows in a schema the data map does not name (the map's coverage looks only at the schemas the map names,
so such a table is seen by neither the deletion check nor the isolation check).

## Where it is shown

| Where | What |
|---|---|
| Operator: an app's page, **Separation between organisations** | The level, each kind of evidence with its date, state and reason, kit version and the build named, what fell back, what is not covered, Matura's hash of the manifest |
| Organisation admins: **App access**, under an app's services | The level, its line, what did not count, what is not covered (no such list for *Not declared*) |
| Members: the app's tile in the organisation's portal, and the Portal API (`GET /v1/portal/{org}/apps`, field `isolation`) | The short form: `Separation between organisations: Database-enforced, checked 2 Dec 2026`, or `… Verified by probes (reported), 2 Dec 2026`. Every declared level is shown; for *Not declared* the line and the field are left out |
| API | `GET /admin/v1/apps/{slug}/isolation` (operators; field `level`), `GET /v1/tenants/{tid}/apps/{app}/data` (organisation admins; field `isolation`) |

An organisation is never shown the build, the kit's version, a hash or a host.

The operator's page is worked out on each read. What organisations are shown is held for up to a minute by each `maturad`
replica; the replica that records a kit run forgets it at once.

## Getting a higher level

- **Door only to Verified by probes (reported)**: run [the kit](conformance.md#recording-the-result-in-matura) with
  `--report-to` and a token of the scope `app-conformance:<app slug>`, against a copy of the build you run, with the
  manifest Matura holds, for every kind of record the app holds; repeat at least every 30 days and after each change of
  the manifest. The manifest must let the kit ask by id: see the next section.
- **To Database-enforced**: declare the [data map](data-map.md), put row-level security on the mapped tables (forced,
  with a policy for `PUBLIC` or for a role both the app's login and the check login have), run the app as a login that
  is not the owner and cannot bypass it, name it as `runtime_role`, register and test the check login, and keep at least
  two organisations with rows in every protected table (the check needs two to tell apart). Matura then checks
  regularly. Approving the map is not needed for this level; it is needed for a deletion to finish on Matura's count.
- **To Separate storage**: offer only `schema` and `database` modes with `manager: platform`
  ([placement modes](designing-apps-for-matura.md)); the organisation's own binding decides what it is shown.

## When a kit run is "incomplete"

The app's page then says why the run does not count and, after **To make it count**, what to do (`probes.reason` and
`probes.fix` of `GET /admin/v1/apps/{slug}/isolation`). The app falls back to *Door only*, or keeps *Database-enforced*
or *Separate storage* where that evidence holds. Organisations are shown the reason, not the instructions.

| The page says | Do this |
|---|---|
| "never asked for another organisation's records by id (*kinds*)" | Declare `read` for each kind named, steps 1 to 4 below |
| "was made with an earlier version of the test kit" | Steps 3 and 4 with kit 1.3.0 or later; the manifest is complete |
| "did not test every kind of record across organisations (*kinds*)" | The manifest declares an endpoint the kit could not try. The block `Not tested` at the end of its report says which and why; correct that, then steps 3 and 4 |

1. In the app's manifest, give **every** entry of `conformance.resources` a `read` endpoint: the route that answers one
   record, with `{id}` in its path. Add `update` and `delete` where the app has such routes:

   ```json
   {
     "name": "notes",
     "create": {"path": "/api/notes", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
     "list":   {"path": "/api/notes", "permission": "note.read"},
     "read":   {"path": "/api/notes/{id}", "permission": "note.read"},
     "update": {"path": "/api/notes/{id}", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
     "delete": {"path": "/api/notes/{id}", "permission": "note.write"}
   }
   ```

   The create answer must carry the record's `id` (or `data.id`), and another organisation's request must be answered
   403 or 404. A resource with a `parent` may use `{parent_id}` in these paths too
   ([all fields](conformance.md#the-manifests-conformance-section)).
2. Apply the manifest (**Update from manifest** on the app's page, or `PUT /admin/v1/apps/{slug}`). This makes every
   earlier kit run one for another manifest, so go on to step 3.
3. Run the kit with that same file: `MATURA_TOKEN=mop_... ./matura-conformance --app <url> --manifest <file>
   --report-to <maturad URL>`, the token with the scope `app-conformance:<app slug>`.
4. Look at the app's page: **Tested from outside** says *Counts*.

An app that has a kind of record with no route that answers one record by id cannot hold *Verified by probes* while that
kind is in the manifest: the kit has no way to show what the level says. The [database check](data-map.md#13-isolation-checks)
does not need such a route.

## What a declared integration profile adds

The manifest can declare *how* an app joins Matura: `integration.profile` is `oidc`, `directory` or
`placement` ([integration profiles](integration-profiles.md), [ADR 0011](../adr/0011-integration-profiles.md)). Matura
shows it beside the level, with what it guarantees: for the first two, "Protected at the door only". It does **not**
change the level: "Not declared" and "Door only" are still told apart by what the app has declared (above), and the
levels above them still need dated evidence. A profile is a statement, so it never counts as evidence.
