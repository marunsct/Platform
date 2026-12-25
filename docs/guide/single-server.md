# One small server

Matura for real use on one machine, with Docker Compose: TLS, passwords and keys of its own, backups, and upgrades you can
take back. `scripts/matura-compose` does all of it. For several machines or a cluster use the
[Helm chart](../user-guide/production.md). The development stack (`deploy/compose/compose.yaml`) is another thing: never put
that one on a network.

## What you need

- A Linux machine with 4 GB of memory, 20 GB of free disk, Git and Docker with Compose, and a user who may use Docker.
  Whoever may use Docker on it controls this installation.
- **Two names** that lead to it, such as `id.example.com` (Matura) and `login.example.com` (sign-in). They cannot be changed later:
  passkeys and every app hold them. IPv4 only: give the names no AAAA record.
- Ports 80 and 443 free. Docker opens them past `ufw` and similar firewalls.
- Optional: a mail server that speaks TLS. Without one, admins pass invitation links on themselves and nobody can reset a
  forgotten password by mail.

## Choose where certificates come from

| `--tls` | When | What it asks of you |
|---|---|---|
| `acme` | The internet reaches the machine under names you own | Nothing more. The names become public in certificate logs. **Not run in CI**: the first installation is the test |
| `internal` | A home or office network | Install the root certificate (`matura-compose ca`) on every device, and in apps that check Matura's certificate |
| `files` | You have a certificate for both names, from your own authority or another | Replace the files before it ends, then run `up` |

Passkeys and the second factor need a certificate that the device trusts.

## Install

```sh
git clone https://github.com/marunsct/Platform.git matura-server && cd matura-server
scripts/matura-compose init                          # asks; for scripts there are options (matura-compose help)
scripts/matura-compose up                            # the first time it builds: allow 15 minutes
scripts/matura-compose operator add you@example.com  # prints a password for your first sign-in
scripts/matura-compose status
```

Then sign in at `https://id.example.com/portal/`, choose a password and set up the second factor.

`init` writes `~/matura/prod.env` (`MATURA_HOME` names another folder). **Copy that file to a safe place now**: it holds the
key that opens every stored secret, and no backup is of use without it.

- To change an answer: `init --force`, then `up`. It keeps every password and key.
- Other [settings of maturad](../spec/02-technical-specification.md), such as Google sign-in, go in `~/matura/maturad.env`, one
  `NAME=value` on a line. Then `up`.
- With `acme`, let only your operators reach the operator pages and API: `--operator-addresses "203.0.113.0/24"`. Everyone
  else gets 403 there. Requests from the machine itself come from the first address of the containers' network
  (`172.30.250.1`).
- If that network is in use where you are, choose another: `--subnet 10.77.0`, before the first `up`.

Only the proxy is published. It passes on Matura and, of Keycloak, only what signing in needs: not its administration, not the
`master` realm.

## Move a development stack here

`adopt` moves a [development stack](../user-guide/getting-started.md) with real sign-in, and all its data, to this set-up on the
same machine. The development stack is stopped and otherwise left alone, so you can go back. Use a second clone of the
repository, as under [Install](#install), but do not run `init` or `up`:

```sh
scripts/matura-compose adopt --check   # what it found, what it would do, what changes for people and apps
scripts/matura-compose adopt           # asks what init asks, then moves; about 20 minutes, 5 of them without sign-in
scripts/matura-compose adopt --back    # stop this installation, start the development stack again
```

It takes `init`'s options too. It backs the stack up and restores the backup once as a test; copies the three databases and
compares every table's row count; seals stored secrets under the new key; gives Keycloak's administrator and
maturad's client new passwords and proves that the published ones are refused; and only then opens the proxy. If it is
interrupted, run it again.

The sign-in address changes, so:

- Everyone signs in again, with the same password. **Passkeys and security keys are bound to the old address**: they are
  removed from the copy and must be registered again. Operators need a second factor from now on.
- Every app needs the new issuer, and with `--tls internal` the root certificate. An app on this machine may stay where it is
  ([below](#apps-on-the-same-machine)). Outside development a new webhook address must be `https`, and audit streams and test
  events reach an address inside your network only with `MATURA_OUTBOUND_ALLOW=<that address>` in `~/matura/maturad.env`.
- Google, GitHub and organisations' own identity providers need the new redirect address, which `adopt` prints.

An app's own database in the development stack's PostgreSQL does not move: that container then keeps running for it.

What you do in the new set-up is not in the old one if you go back. When you are sure, remove the old stack
(`docker compose -p matura down --volumes`: its data is then gone) and the backup `~/matura/backups/adopt-…`, which opens
with the published key.

## Back up

`matura-compose backup` writes to `~/matura/backups/<time>/`, checks the files and removes backups older than 14 days
(`MATURA_BACKUP_KEEP_DAYS` in `prod.env`). `restore-test` loads the newest one into throwaway databases and compares the
row counts. Run both on a timer, for example with `crontab -e`:

```
15 2 * * *  /home/you/matura-server/scripts/matura-compose backup
45 3 * * 0  /home/you/matura-server/scripts/matura-compose restore-test
```

**Copy the folder to another machine.** To encrypt backups, name a file with an armored GPG public key as
`MATURA_BACKUP_RECIPIENT` in `prod.env`; they then hold `prod.env` and `maturad.env` too. Restoring needs
`MATURA_BACKUP_IDENTITY=<file with the secret key>` in front of the command, and so does `upgrade`, which tests its backup.
(`age` is not in the database's image: for it, run [`scripts/backup.sh`](backup.md) yourself.)

To put a backup in the place of what is there:

```sh
scripts/matura-compose restore ~/matura/backups/2027-01-31T021500Z --yes-replace-the-data
```

It backs up the present data first, loads the backup beside it, changes them over in one step, and
[compares the result with Keycloak](backup.md#reconcile-after-a-restore). On a new machine: clone the repository, put
`prod.env` (and `maturad.env`) in `~/matura`, run `init --force`, then `restore`.

## Upgrade, and go back

```sh
scripts/matura-compose upgrade --check   # what it would do
scripts/matura-compose upgrade           # to the newest main; --to <tag or commit> for another
scripts/matura-compose rollback          # back to the version before
```

`upgrade` makes a backup, restores it once as a test, and builds the new version while the present one runs. Sign-in is then
away for a minute or two. It needs 8 GB of free disk.

`rollback` keeps the data when the earlier version can work with it. When it cannot (the database changed too much, or
Keycloak has a new version, which changes its own database), it says so and changes nothing. `rollback --yes-replace-the-data`
then returns to the backup from before the upgrade: **what was written since is lost**, but for a backup made just before.

Every command can be interrupted. If a step was left half done, the next command says how to finish it. Move the
checkout with `upgrade` only, not with `git pull`.

## Apps on the same machine

An app reaches Matura as a browser does, by its public names. In a container, lead both to the machine:

```yaml
extra_hosts: ["id.example.com:host-gateway", "login.example.com:host-gateway"]
```

With `--tls internal` the app must also trust the root certificate. Apps have ports of their own: 80 and 443 are the
proxy's.

## Watch it

`matura-compose status` checks the containers, the certificate, the disk and the age of the backups, and ends with status 1 when
something is wrong: run it on a timer that tells you. `matura-compose logs maturad` shows a log.

## What this does not give

One machine. When it stops, sign-in stops; an upgrade interrupts sign-in for a minute or two. A restart takes seconds,
and people who are signed in stay so: apps with the sign-in kits answer 503 meanwhile and carry on by themselves ([when
maturad is away](sizing.md#when-maturad-or-its-database-is-away)). Backups are on the same disk until you copy them
away. Nobody has measured how many people it serves. Keycloak needs an update about every three months, which is an
upgrade of Matura. What watches it is `matura-compose status` and whatever you add.

One installation is one region. Matura does not move or copy an organisation's records between regions; for a second
region, run a second installation. An app's own data is where the app's database is.
`init --region` names the place on the trust page and in the policy templates (`MATURA_REGION` in `prod.env`).
`init --languages en,ja` offers Japanese beside English ([what is translated](portal.md#languages)).

The containers' memory limits are 2.5 GB together. Measured in CI with one person signed in, all of them use about 0.8 GB,
Keycloak 0.6 GB of it; memory grows with sessions and data.
