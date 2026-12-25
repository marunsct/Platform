# Deleting with the agent: `matura data agent`

For developers and operators of an app whose map says `delete.by: agent` ([data map guide](data-map.md)). The agent is
one small program that runs beside the app, with the app's own credentials and the app's own database login. When an
organisation is deleted it removes the organisation's folders, deletes its rows by the approved map, and tells Matura.
Matura never connects to the app's database, and never reaches its disk.

Use it when the app keeps folders or files on disk (Matura cannot reach those), or when the operator of the app will not
give Matura a login. If the app has code that deletes an organisation (`delete.by: app`), keep that: it knows more than
a map does. What Matura does with its reports is in
[technical specification §7.9.9](../spec/02-technical-specification.md).

## 1. What it does

1. Follows the app's change feed with the app's client id and secret. On `matura.tenant.deleting`, or
   `matura.binding.retiring`, it queues the organisation. At start, and every hour after, it also lists the app's bindings
   that are already `retiring`, so that nothing is missed while it was not running. A restart reads the feed from the
   cursor it kept in `--state-dir`.
2. For each queued organisation, one at a time, it asks maturad again (an event is only a hint, never an order):
   the app's data maps (`GET /v1/apps/{app}/data`) and the organisation's binding. It goes on only when
   - the binding of the service is `retiring`;
   - the map is the service's, says `delete.by: agent`, and is **approved**;
   - the hash of the map it received, worked out again by the agent, is the hash maturad declares for it (and the hash of
     `--manifest`, if you gave one). Otherwise it touches nothing and says `hash-mismatch` in its log.
3. Removes the organisation's folders and files (section 4), then deletes its rows with the same engine as
   `matura data delete` ([data map guide](data-map.md), section 14), with the organisation's id from the event as the
   engine's confirmation, never from a flag.
4. Confirms with `POST …/bindings/{service}:deleted`, with a report: how many rows it deleted per table and how many
   folders and files it removed per root (`counts`), the hash of the map it followed (`map_hash`) and `runner: agent`.
   If a check login is registered for the service, Matura then counts the organisation's rows itself and keeps the binding
   `retiring` until the count is zero ([data map guide](data-map.md), section 10); the agent's report is shown as the app's
   words, never as Matura's count.

5. At every pass it also lists the erasures of people that are due (`GET /v1/apps/{app}/data/erasures`: a person was
   deleted in Matura, and the map marks person columns), runs each with the same map checks, one direct connection and
   the engine's erasure (`Plan.ErasePerson`, or `Plan.ErasePersonShared` for a run listed with `"shared": true`,
   which clears only the person's row of the shared tables of people; [data map guide](data-map.md), section 18), and
   sends the engine's report
   (`POST /v1/apps/{app}/data/erasures/{run}:report`). An erasure that did not finish is held by maturad and listed again
   after its back-off; so is one whose report was made by another map than the approved one, and one whose stored map
   this release refuses (`map-invalid`, which the agent reports without changing anything). The log names the erasure's run and organisation, never the person. A maturad without the route
   answers 404 and the agent goes on. With `--dry-run` it counts and prints, and reports nothing.

It is safe to repeat: a second event for the same organisation finds nothing left and confirms again; a restart in the
middle of a deletion goes on where it stopped (the next run counts again and deletes what is left). It keeps no state
that matters, apart from the feed's cursor and the counts of a deletion that takes several runs (`--state-dir`, optional).

## 2. Run it only when the app has stopped writing

The agent is a second writer to the app's database. It is meant for an organisation that is already being deleted, whose
binding Matura has retired: the organisation is being deleted, and Matura no longer launches the app for it. Rows the app still writes for the
organisation after a table's turn are not deleted by that run (the count after shows them, and the agent tries again);
rows of a `link: soft` table written after their parent was deleted can no longer be tied to the organisation. Before you
turn the agent on, make sure the app writes nothing for a retiring organisation: background jobs, queues and caches
included. The grace period of the organisation's deletion is the time to do it in.

## 3. The login the agent needs

The agent uses a **delete login**: the same least-privilege login as for `matura data delete`, made from the map.

```sh
matura data grants --manifest manifest.json --purpose delete --role matura_agent --from-database   # as the owner
```

The statements it prints give the role `SELECT` on the key columns of the mapped tables and on the columns that name the
app's folders (`files[].column`), `DELETE` on the mapped tables, and `DELETE` on Matura's contract tables when they are
there. Run them yourself as the owner of the tables, set the password, and put the address in `DATABASE_URL` (or a file
named by `--database-url-file`). The agent cannot insert, truncate or drop anything; it can update, and read, only the
columns a `person.clear` list names ([section 18.4](data-map.md#184-the-delete-login)). Keep row-level security on:
the map's `session` settings are set in every transaction, so the database refuses another organisation's rows even if the
map names a wrong column.

**One direct connection per run.** The address must name the database, not a pooler (PgBouncer and the like): the
engine's lock is a session lock, and a pooler hands it to another connection. The agent refuses a run when it finds a
pooler in between (`pooler` in the log), in any pooling mode. The agent opens one connection
for each run and closes it after. The address is read from the environment or a file, is never an argument, and is never
logged: errors say `login-refused`, `unreachable`, `maturad-<status>` or a SQLSTATE, and nothing the database wrote.

**The database must hold the login to its policies.** Before each run the agent looks at the role it logged in as and
refuses a superuser (`superuser` in the log) or a role with `BYPASSRLS` (`bypassrls`), with `--login owner` too. Nothing is
removed or deleted; give it the role the statements above make.

**It is a second writer.** The login can delete rows in the app's tables, from outside the app. Give it to the agent
only; keep the address in a Secret; do not reuse the app's own login.

## 4. Folders and files

The map's `files` block ([data map guide](data-map.md), section 2) names roots by logical name (`workspaces`). You tell the
agent where each is **on its own disk**: `--root workspaces=/data/workspaces`. A root of the map with no `--root` stops
the run before anything is removed (`root-missing`), and so does a path that is not absolute, does not exist or is `/`.

| Layout | What is removed |
|---|---|
| `folder-per-row` | For each row of the organisation in `table` (the rows the deletion will remove, not the ones `keep` leaves), the folder named by `column`, with everything in it |
| `file-per-row` | The file named exactly by `column` |
| `folder-per-tenant` | The folder named by the organisation's id |

Folders go **before** the rows that name them, so that a stopped run can find them again.

**The column must be unique.** For the `…-per-row` layouts, `column` must carry a primary key or a unique index of its
own. The names are read from the organisation's rows, but a value is whatever the app wrote: if two rows could hold the
same name, a row of one organisation could name another's folder. Without the index nothing is removed and no row is
deleted (`column-not-unique` in the log). On a file system that ignores case, keep the names in one case.

**What cannot go wrong.** The agent opens each root as a directory and does everything inside it (Go's `os.Root`): a
path that would leave the root, by `..` or by a symbolic link, is refused by the operating system itself. In addition:

- A value from a row is used only if it matches `^[A-Za-z0-9_-]{1,128}$`. `..`, `a/b`, `/etc/passwd`, a name with a dot
  or a space are **skipped and reported** (`skipped` in the report), never joined to a path.
- An entry that is a symbolic link is skipped, not followed and not removed. Links inside a folder that is removed are
  removed as links; what they point to is never opened.
- The organisation's folders only: the names come from the organisation's own rows, in a column no two rows can share
  a value of, or from its id. Another organisation's folder, even with a similar name, is never listed.
- A folder that is already gone is no error, so a run can be repeated.
- A folder or file the disk refuses to remove (permissions, a busy mount) **stops the run before any row is deleted**
  (`remove-failed` in the log). The agent tries again, with a longer wait each time (one minute, doubling, up to an
  hour), and the hourly catch-up queues it again. Fix the permission and it goes on by itself.

The user the agent runs as needs write permission on the folders it removes: give it the app's own user id, or a group
the app's folders belong to.

## 5. Flags and settings

| Setting | Meaning |
|---|---|
| `MATURA_URL`, `MATURA_APP` | maturad's address and the app's slug |
| `MATURA_CLIENT_ID`, `MATURA_APP_SECRET` | The app's client id (default: the slug) and own secret (else `MATURA_CLIENT_SECRET`, or `--client-secret-file`). The agent never prints either |
| `DATABASE_URL` | The delete login's address (`--database-url-env NAME`, or `--database-url-file`) |
| `--root NAME=PATH` | Where a `files` root is on this disk (repeatable) |
| `--service NAME` | The service to delete for (default `main`, or the only one whose map says `delete.by: agent`) |
| `--manifest FILE` | Optional: refuse a map whose hash differs from this manifest's |
| `--state-dir DIR` | Keeps the feed cursor and the counts of a deletion over several runs. Without it a restart reads the feed from its present position and relies on the catch-up, and the counts of a deletion under way are kept in memory only: a deletion that a restart interrupts may then need `--prove-with` |
| `--interval` (30 s), `--catch-up` (1 h) | How often the feed is read and the retiring bindings are listed |
| `--batch`, `--pause`, `--budget`, `--statement-timeout` | As `matura data delete`; `--budget` (15 min) is the length of one turn of the engine, and the next turn goes on |
| `--prove-with ID` | Another live organisation to show that the login sees rows. The agent also takes some from the feed's index |
| `--dry-run` | Counts what it would remove and delete, in order, for each queued organisation; removes, deletes and confirms nothing |
| `--once` | Catches up once, handles what is retiring, and exits: 0 when nothing is left to do, 1 when something failed or waits |
| `--listen ADDR` | Serves `/healthz`, `/readyz` and `/metrics` (`matura_agent_runs_total{result}`, `matura_agent_pending`, `matura_agent_feed_ok`, rows deleted, files removed, last success). Off by default; bind it to a private address. See [the probes](#71-the-probes) |

Exit status: 0 on a clean stop (or `--once` with nothing left), 1 when a run refused or failed under `--once`, 2 for
settings that are wrong.

## 6. What the log says

One line per step, with the organisation's id and a **code**, never a row's value, the database's address or what the
database wrote: `hash-mismatch`, `unapproved`, `not-agent`, `mismatch` (maturad answered for another organisation or
service than the one asked about), `root-missing`, `column-not-unique`, `remove-failed`, `pooler`, `login-refused`,
`superuser` and `bypassrls` (section 3), `unreachable`, `maturad-401` (the client id or secret), `maturad-404` (the app's slug), `findings` (the plan cannot delete: the codes of the findings follow), `rows-remain`, `unproven` (nothing
showed that the login sees the rows: give `--prove-with`), `lock-timeout`, `busy` (another deletion of the organisation
holds the lock: two agents, or a person with `matura data delete`), `confirm`. A run that did not finish is tried again.
Matura sees a `retiring` binding and, after 7 days, raises its alert ([alerts](alerts.md)); `matura data runs --held`
lists what is held.

## 7. Running it

Examples to copy: [`deploy/examples/data-agent/compose.yaml`](../../deploy/examples/data-agent/compose.yaml) (a container
in the app's Compose file, with the app's folder volume), and
[`helm-values.yaml`](../../deploy/examples/data-agent/helm-values.yaml) with
[`helm-template.yaml`](../../deploy/examples/data-agent/helm-template.yaml) (a one-replica Deployment in the app's own
chart, with the folder volume claim). Matura's own chart does not run the agent: it belongs to the app's release, since it
needs the app's database and the app's disk. The image is `ghcr.io/<owner>/matura-cli:<version>` (its entry point is
`matura`).

Before the first real deletion: run `matura data lint`, approve the map, make the login, and run the agent with
`--dry-run --once` while an organisation is retiring (or against a copy): read the counts and the list of what would be
removed.

### 7.1 The probes

| Path | 200 means | 503 means | Use it for |
|---|---|---|---|
| `/healthz` | The agent's own work goes on: its loop, a page of the feed, a statement, a batch or a folder of a deletion, however long the deletion takes | Nothing of the kind for three times the longest of `--interval`, `--statement-timeout`, `--pause` and 30 seconds (90 seconds by default) | The liveness probe |
| `/readyz` | The change feed was read when it was last asked | The last read failed, or none was made yet | Monitoring only |

Do not restart the agent because of `/readyz`: when maturad is down, a restart does not bring it back. The feed is not
read while a deletion runs, so `/readyz` and the metric `matura_agent_feed_ok` then say what the last read found;
`matura_agent_last_feed_timestamp_seconds` says when that was. An agent set up with a liveness probe on `/healthz` needs
no change.

## 8. What it does not do

It does not stop the app's running work or clear its in-memory caches; they go at the app's next restart. It reaches
mounted folders only: object storage, search indexes and caches stay the app's work (`objects`, `keys` and `outside` in
the map are shown to the organisation as such). It does not export. It does not decide
whether an organisation should be deleted: it acts on Matura's word, which is the organisation's deletion after its grace
period.
