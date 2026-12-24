#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Backs up Matura's databases (control plane, Keycloak and OpenFGA) to a directory, or restores and checks them.
#
#   scripts/backup.sh backup  <dir>                 pg_dump each database; write row counts, a manifest, SHA-256 sums
#   scripts/backup.sh verify  <dir>                 check the sums (and the signature, with MATURA_BACKUP_VERIFY_KEY)
#   scripts/backup.sh restore-test <dir> [--report URL]
#                                                   restore into throwaway databases and compare row counts;
#                                                   --report posts the result to maturad at URL as evidence
#   scripts/backup.sh restore <dir> <db> <target>   verify, then restore one dump into an existing empty database
#   scripts/backup.sh latest  <root>                print the newest complete backup directory under <root>
#   scripts/backup.sh prune   <root> <days>         delete the dated backup directories under <root> older than <days>
#                                                   days, never the newest complete one, and those a killed backup
#                                                   left incomplete once nothing in them has changed for a day
#
# Connection: MATURA_BACKUP_URL is a superuser (or BYPASSRLS) URL without a database name, e.g.
# postgres://postgres@db:5432 (parameters such as ?sslmode=verify-full may follow). MATURA_BACKUP_DATABASES lists the
# databases, dumped in that order (default "matura keycloak openfga"; with the default, a server without an openfga
# database is backed up without it, and restore-test checks the databases the backup holds). Each dump and its row
# counts come from one snapshot; the databases are dumped one after another, so they are not of the same instant.
# A backup that fails removes what it wrote. restore-test uses databases named restore_test_<database>_<time>_<process>
# and drops those that a killed run left more than a day ago.
# --report needs MATURA_TOKEN, an operator token with the scope evidence:write (POST /admin/v1/evidence).
#
# Encryption (age or gpg, whichever the key is for; the plain dump is never written to disk):
#   MATURA_BACKUP_RECIPIENT    backup: an age recipient (age1…, ssh-…), a GPG key id in your keyring, or a file with an
#                              armored GPG public key or with age recipients
#   MATURA_BACKUP_IDENTITY     restore, restore-test: the age identity file, or a file with the GPG secret key (without
#                              a passphrase; with a key id as recipient it may stay empty: your keyring is used)
# Tamper detection (openssl; an RSA or EC key in PEM files):
#   MATURA_BACKUP_SIGNING_KEY  backup: private key; signs SHA256SUMS
#   MATURA_BACKUP_VERIFY_KEY   verify, restore, restore-test: public key; an unsigned or altered backup is refused
# MATURA_BACKUP_MAX_AGE_HOURS  restore-test: also fails when the backup is older than this
#
# docs/guide/backup.md. The Helm chart runs this script from CronJobs (backup.enabled).
set -euo pipefail

usage() { sed -n '3,/^set -euo/{/^set -euo/!p;}' "$0"; exit 2; }
die() { echo "$1" >&2; exit "${2:-1}"; }
cmd="${1:-}"; dir="${2:-}"
[ -n "$cmd" ] && [ -n "$dir" ] || usage
report=""
if [ "$cmd" = restore-test ]; then
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
    --report) report="${2:-}"; [ -n "$report" ] || usage; shift 2 ;;
    --report=*) report="${1#--report=}"; shift ;;
    *) echo "unknown option: $1" >&2; usage ;;
    esac
  done
  if [ -n "$report" ] && [ -z "${MATURA_TOKEN:-}" ]; then
    die "--report needs MATURA_TOKEN (an operator token with the scope evidence:write)" 2
  fi
fi
case "$cmd" in
verify | latest | prune) base="" ;; # reads files only
*) base="${MATURA_BACKUP_URL:?set MATURA_BACKUP_URL, e.g. postgres://postgres@localhost:5432}" ;;
esac
dbs="${MATURA_BACKUP_DATABASES:-matura keycloak openfga}"
url() { # url <database>: the base URL with the database, before any parameters
  local b="${base%%\?*}" q=""
  [ "$b" = "$base" ] || q="?${base#*\?}"
  echo "${b%/}/$1$q"
}
json_str() { local s="${1//\\/\\\\}"; s="${s//\"/\\\"}"; printf '"%s"' "$s"; }

# clear_backup: removes from $dir what this script writes there, and nothing else
clear_backup() {
  rm -f "$dir"/SHA256SUMS "$dir"/SHA256SUMS.sig "$dir"/SHA256SUMS.tmp "$dir"/manifest.json "$dir"/*.dump \
    "$dir"/*.dump.age "$dir"/*.dump.gpg "$dir"/*.counts
}

gpg_home=""; tmp_db=""; unfinished=""
cleanup() {
  if [ -n "$unfinished" ]; then # a backup without its sums is of no use, and would fill the volume
    clear_backup || true
    rmdir "$dir" 2>/dev/null || true
  fi
  [ -z "$tmp_db" ] || psql -X -q -d "$(url postgres)" -c "DROP DATABASE IF EXISTS $tmp_db" >/dev/null 2>&1 || true
  if [ -n "$gpg_home" ]; then
    gpgconf --homedir "$gpg_home" --kill all >/dev/null 2>&1 || true
    rm -rf "$gpg_home"
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

need() { command -v "$1" >/dev/null 2>&1 || die "$1 is not installed (needed $2)" 2; }
# GPG leaves helper processes behind. In a database server's own container, where Postgres is process 1, it adopts them
# and takes the failed exit of one for a crash of its own: every connection is dropped. So GPG is refused there.
not_beside_server() {
  local first=""
  read -r first 2>/dev/null </proc/1/comm || true
  [ "$first" != postgres ] || die "this is the database server's own container (process 1 is postgres), where GPG would \
restart the server: run the script from another container or machine (docs/guide/backup.md)" 2
}
own_gpg_home() { # a keyring of this run's own, for a key given as a file
  [ -n "$gpg_home" ] || gpg_home="$(mktemp -d)"
}

# set_encryption: reads MATURA_BACKUP_RECIPIENT into method (none, age or gpg) and the encrypting command
method=none; enc=()
set_encryption() {
  local r="${MATURA_BACKUP_RECIPIENT:-}"
  [ -n "$r" ] || return 0
  if [ -f "$r" ]; then
    if grep -q 'BEGIN PGP PUBLIC KEY BLOCK' "$r"; then
      need gpg "to encrypt to a GPG key"; not_beside_server; own_gpg_home
      method=gpg enc=(gpg --homedir "$gpg_home" --batch --quiet --trust-model always --compress-algo none
        --recipient-file "$r" --encrypt)
    else method=age enc=(age -R "$r"); fi
  else
    case "$r" in
    age1* | ssh-*) method=age enc=(age -r "$r") ;;
    *) not_beside_server # --no-auto-key-locate: an unknown recipient is not looked for on a key server
      method=gpg enc=(gpg --batch --quiet --no-auto-key-locate --trust-model always --compress-algo none
        --recipient "$r" --encrypt) ;;
    esac
  fi
  need "$method" "to encrypt for MATURA_BACKUP_RECIPIENT"
  printf '' | "${enc[@]}" >/dev/null || die "cannot encrypt for MATURA_BACKUP_RECIPIENT" 2
}

# set_decryption <dump file>: the command that decrypts it to standard output
dec=()
set_decryption() {
  local id="${MATURA_BACKUP_IDENTITY:-}"
  [ -z "$id" ] || [ -f "$id" ] || die "MATURA_BACKUP_IDENTITY: no file $id" 2
  case "$1" in
  *.age)
    [ -n "$id" ] || die "$1 is encrypted: set MATURA_BACKUP_IDENTITY to the age identity file" 2
    need age "to decrypt $1"
    dec=(age -d -i "$id") ;;
  *.gpg)
    need gpg "to decrypt $1"
    not_beside_server
    dec=(gpg --batch --quiet --decrypt)
    if [ -n "$id" ]; then
      own_gpg_home
      gpg --homedir "$gpg_home" --batch --quiet --import "$id" || die "cannot import MATURA_BACKUP_IDENTITY" 2
      dec=(gpg --homedir "$gpg_home" --batch --quiet --decrypt)
    elif [ -z "$(gpg --batch --list-secret-keys --with-colons 2>/dev/null)" ]; then
      die "$1 is encrypted and your keyring has no secret key: set MATURA_BACKUP_IDENTITY to a file with it" 2
    fi ;;
  *) dec=() ;;
  esac
}

listed() { # listed <dir> <file>: SHA256SUMS covers the file
  awk -v f="./$2" 'substr($0, 67) == f { found = 1 } END { exit !found }' "$1/SHA256SUMS"
}

# check_files <dir>: the signature (when a key is given), the sums, and nothing in the directory that they leave out
check_files() {
  local d="$1" key="${MATURA_BACKUP_VERIFY_KEY:-}" out f
  [ -f "$d/SHA256SUMS" ] || { echo "$d has no SHA256SUMS: not a complete backup" >&2; return 1; }
  if [ -n "$key" ]; then
    need openssl "to check the signature"
    [ -f "$key" ] || die "MATURA_BACKUP_VERIFY_KEY: no file $key" 2
    [ -f "$d/SHA256SUMS.sig" ] || { echo "the backup is not signed (no SHA256SUMS.sig)" >&2; return 1; }
    openssl dgst -sha256 -verify "$key" -signature "$d/SHA256SUMS.sig" "$d/SHA256SUMS" >/dev/null 2>&1 ||
      { echo "the signature does not match: SHA256SUMS was changed, or signed with another key" >&2; return 1; }
  fi
  out="$(cd "$d" && sha256sum -c SHA256SUMS 2>&1)" || { grep -v ': OK$' <<<"$out" >&2; return 1; }
  for f in "$d"/*.dump "$d"/*.dump.age "$d"/*.dump.gpg "$d"/*.counts "$d"/manifest.json; do
    [ -e "$f" ] || continue
    # the sums of earlier versions of this script leave their manifest out
    [ -n "$key" ] || [ "${f##*/}" != manifest.json ] || grep -q '"format"' "$f" || continue
    listed "$d" "${f##*/}" || { echo "${f##*/} is not in SHA256SUMS" >&2; return 1; }
  done
}

dump_file() { # dump_file <dir> <database>: the name of its dump, plain or encrypted
  local f
  for f in "$2.dump" "$2.dump.age" "$2.dump.gpg"; do
    if listed "$1" "$f"; then echo "$f"; return 0; fi
  done
  echo "the backup holds no dump of $2" >&2; return 1
}

load() { # load <dir> <file> <database URL>: restores a dump, decrypting it on the way
  set_decryption "$2"
  if [ "${#dec[@]}" -eq 0 ]; then pg_restore --no-owner --no-privileges --exit-on-error -d "$3" "$1/$2"
  else "${dec[@]}" < "$1/$2" | pg_restore --no-owner --no-privileges --exit-on-error -d "$3"; fi
}

# report_evidence <passed> <details JSON object>: records the restore test in maturad's audit log
report_evidence() {
  local body to="${report%/}/admin/v1/evidence"
  body="{\"kind\":\"restore-test\",\"passed\":$1,\"details\":$2}"
  if command -v curl >/dev/null 2>&1; then
    curl -fsS --max-time 60 -o /dev/null -X POST -H "Authorization: Bearer $MATURA_TOKEN" \
      -H 'Content-Type: application/json' --data "$body" "$to" && { echo "reported to ${report%/}"; return 0; }
  else # the postgres images have no curl; perl's HTTP client speaks http there (https needs more modules)
    MATURA_TOKEN="$MATURA_TOKEN" REPORT_URL="$to" REPORT_BODY="$body" perl -MHTTP::Tiny -e '
      my $r = HTTP::Tiny->new(timeout => 60)->post($ENV{REPORT_URL}, { content => $ENV{REPORT_BODY}, headers =>
        { "Authorization" => "Bearer $ENV{MATURA_TOKEN}", "Content-Type" => "application/json" } });
      print STDERR "$r->{status} $r->{reason} $r->{content}\n" unless $r->{success};
      exit($r->{success} ? 0 : 1)' && { echo "reported to ${report%/}"; return 0; }
  fi
  echo "could not report the result to ${report%/}" >&2; return 1
}

# row counts of every user table, sorted: one query per table, run by \gexec
count_sql="SELECT format('SELECT %L || '' '' || count(*) FROM %I.%I', format('%I.%I', schemaname, relname),
  schemaname, relname) FROM pg_stat_user_tables ORDER BY format('%I.%I', schemaname, relname) \\gexec"

counts() { # counts <database>
  psql -X -q -At -v ON_ERROR_STOP=1 -d "$(url "$1")" <<<"$count_sql"
}

# dump <database> <file>: the dump and the row counts, both from one exported snapshot, so that rows written while the
# dump runs do not make restore-test fail. Sets started and lsn.
dump() {
  local db="$1" file="$2" pid in out snapshot line
  coproc SNAP { exec psql -X -q -At -v ON_ERROR_STOP=1 -d "$(url "$db")"; }
  pid=$SNAP_PID
  exec {in}>&"${SNAP[1]}" {out}<&"${SNAP[0]}"
  # the session waits, idle in its transaction, for as long as pg_dump runs
  cat >&"$in" <<'SQL'
SELECT count(set_config(name, '0', false)) FROM pg_settings
  WHERE name IN ('statement_timeout', 'idle_in_transaction_session_timeout', 'transaction_timeout') \g /dev/null
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT pg_export_snapshot() || ' ' || to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') || ' ' ||
  CASE WHEN pg_is_in_recovery() THEN pg_last_wal_replay_lsn() ELSE pg_current_wal_lsn() END;
SQL
  read -r snapshot started lsn <&"$out" || die "could not take a snapshot of $db"
  if [ "$method" = none ]; then
    pg_dump --format=custom --no-owner --no-privileges --snapshot="$snapshot" --file="$dir/$file" "$(url "$db")"
  else
    pg_dump --format=custom --no-owner --no-privileges --snapshot="$snapshot" "$(url "$db")" |
      "${enc[@]}" > "$dir/$file"
  fi
  printf '%s\n' "$count_sql" '\echo --end--' 'COMMIT;' '\q' >&"$in"
  : > "$dir/$db.counts"
  while read -r line <&"$out" && [ "$line" != --end-- ]; do echo "$line" >> "$dir/$db.counts"; done
  [ "$line" = --end-- ] || die "could not count the rows of $db"
  exec {in}>&- {out}<&-
  wait "$pid" || die "could not count the rows of $db"
}

# drop_left_over: drops the databases of restore tests that were killed: those whose name says they are more than a day
# old, and those an earlier version of this script named without a time, when they carry this process's id
drop_left_over() {
  local d db old="''"
  for db in $dbs; do old="$old,'restore_test_${db//[^a-zA-Z0-9_]/_}_$$'"; done
  while read -r d; do
    [ -z "$d" ] || psql -X -q -d "$(url postgres)" -c "DROP DATABASE IF EXISTS \"$d\"" ||
      echo "the database $d of an earlier restore test stays: it is in use, or another role's" >&2
  done < <(psql -X -q -At -d "$(url postgres)" -c "SELECT datname FROM pg_database
    WHERE datname ~ '^restore_test_.*_[0-9]{14}_[0-9]+$' AND substring(datname FROM '_([0-9]{14})_[0-9]+$')
      < to_char((now() - interval '1 day') AT TIME ZONE 'UTC', 'YYYYMMDDHH24MISS')
    OR datname IN ($old)")
}

# newest <root>: the newest directory under it that holds a complete backup (SHA256SUMS is written last), by name for
# the dated names this script's users give them
newest() {
  local d found=""
  for d in "$1"/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]*/; do
    [ -f "$d/SHA256SUMS" ] && found="${d%/}"
  done
  [ -n "$found" ] && echo "$found"
}

case "$cmd" in
backup)
  umask 077 # the dumps hold password hashes, second-factor secrets and (sealed) every secret of the installation
  set_encryption
  if [ -n "${MATURA_BACKUP_SIGNING_KEY:-}" ]; then
    need openssl "to sign the backup"
    openssl dgst -sha256 -sign "$MATURA_BACKUP_SIGNING_KEY" -out /dev/null /dev/null ||
      die "cannot sign with MATURA_BACKUP_SIGNING_KEY (an RSA or EC private key in PEM)" 2
  fi
  if [ -z "${MATURA_BACKUP_DATABASES:-}" ]; then # openfga is there only when fine-grained permissions are
    found="$(psql -X -At -d "$(url postgres)" -c "SELECT 1 FROM pg_database WHERE datname = 'openfga'")"
    if [ "$found" != 1 ]; then
      echo "no openfga database on this server: backing up without it (if OpenFGA keeps its data elsewhere, back it up there)"
      dbs="matura keycloak"
    fi
  fi
  mkdir -p "$dir"
  # what an earlier run left in the directory goes, a plain dump beside an encrypted one included
  clear_backup
  unfinished=yes
  files=(); dumps=""
  # In this order: maturad makes a Keycloak account before it writes the rows that name it, so dumping matura before
  # keycloak leaves no row of the dump without its account (accounts deleted between the two dumps excepted).
  for db in $dbs; do
    file="$db.dump"; [ "$method" = none ] || file="$file.$method"
    dump "$db" "$file"
    files+=("./$file" "./$db.counts")
    dumps="$dumps${dumps:+,}
    {\"database\":$(json_str "$db"),\"file\":$(json_str "$file"),\"started_at\":\"$started\",\"lsn\":\"$lsn\"}"
  done
  server="$(psql -X -At -d "$(url postgres)" -c 'SHOW server_version')"
  signed=false; [ -z "${MATURA_BACKUP_SIGNING_KEY:-}" ] || signed=true
  cat > "$dir/manifest.json" <<JSON
{"format":2,
 "created_at":"$(date -u +%FT%TZ)",
 "databases":$(json_str "$dbs"),
 "server":$(json_str "$server"),
 "encryption":"$method","recipient":$(json_str "${MATURA_BACKUP_RECIPIENT:-}"),"signed":$signed,
 "dumps":[$dumps]}
JSON
  (cd "$dir" && sha256sum "${files[@]}" ./manifest.json > SHA256SUMS.tmp)
  if [ "$signed" = true ]; then
    openssl dgst -sha256 -sign "$MATURA_BACKUP_SIGNING_KEY" -out "$dir/SHA256SUMS.sig" "$dir/SHA256SUMS.tmp"
  fi
  mv "$dir/SHA256SUMS.tmp" "$dir/SHA256SUMS" # last: a directory with it holds a whole backup
  unfinished=""
  echo "backup written to $dir"
  ;;
verify)
  check_files "$dir" || exit 1
  if [ -n "${MATURA_BACKUP_VERIFY_KEY:-}" ]; then echo "checksums ok, signature ok"
  elif [ -f "$dir/SHA256SUMS.sig" ]; then echo "checksums ok (signature not checked: set MATURA_BACKUP_VERIFY_KEY)"
  else echo "checksums ok"; fi
  ;;
restore)
  db="${3:?database name}"; target="${4:?target database}"
  check_files "$dir" || exit 1
  file="$(dump_file "$dir" "$db")" || exit 1
  load "$dir" "$file" "$(url "$target")"
  ;;
restore-test)
  status=0; results=""; age=""
  if [ -z "${MATURA_BACKUP_DATABASES:-}" ]; then # what the backup says it holds
    held="$(sed -n 's/.*"databases":"\([^"]*\)".*/\1/p' "$dir/manifest.json" 2>/dev/null || true)"
    dbs="${held:-$dbs}"
  fi
  created="$(sed -n 's/.*"created_at":"\([^"]*\)".*/\1/p' "$dir/manifest.json" 2>/dev/null || true)"
  if [ -n "${MATURA_BACKUP_MAX_AGE_HOURS:-}" ]; then
    t="${created/T/ }"
    if ! at="$(date -u -d "${t%Z}" +%s 2>/dev/null)" || [ -z "$created" ] ||
      [ $(($(date -u +%s) - at)) -gt $((MATURA_BACKUP_MAX_AGE_HOURS * 3600)) ]; then
      age="older than $MATURA_BACKUP_MAX_AGE_HOURS hours"; status=1
      echo "the newest backup is $age (made ${created:-at an unknown time}): are backups still being made?" >&2
    fi
  fi
  if check_files "$dir"; then
    drop_left_over
    for db in $dbs; do # a missing key is a mistake of the setup, not a failed test: stop before reporting
      if file="$(dump_file "$dir" "$db" 2>/dev/null)"; then set_decryption "$file"; fi
    done
    for db in $dbs; do
      name="${db//[^a-zA-Z0-9_]/_}" # a database's name may have 63 characters
      tmp_db="restore_test_${name:0:24}_$(date -u +%Y%m%d%H%M%S)_$$"
      if file="$(dump_file "$dir" "$db")" &&
        psql -X -q -d "$(url postgres)" -c "CREATE DATABASE $tmp_db" &&
        load "$dir" "$file" "$(url "$tmp_db")"; then
        if diff <(counts "$tmp_db") "$dir/$db.counts" >/dev/null; then r="restored, row counts match"
        else r="row counts differ after restore"; status=1; fi
      else r="restore failed"; status=1; fi
      echo "$db: $r"
      psql -X -q -d "$(url postgres)" -c "DROP DATABASE IF EXISTS $tmp_db" || true
      tmp_db=""
      results="$results${results:+,}$(json_str "$db"):$(json_str "$r")"
    done
  else
    echo "checksums or signature do not match"; status=1; results='"checksums":"do not match"'
  fi
  if [ -n "$report" ]; then
    passed=true; [ "$status" -eq 0 ] || passed=false
    details="{\"backup\":$(json_str "$(basename "$dir")"),\"backup_created_at\":$(json_str "$created"),\"host\":$(json_str "${HOSTNAME:-$(uname -n)}"),${age:+\"age\":$(json_str "$age"),}\"databases\":{$results}}"
    report_evidence "$passed" "$details" || { [ "$status" -ne 0 ] || status=3; }
  fi
  exit $status
  ;;
latest)
  newest "$dir" || die "no complete backup under $dir"
  ;;
prune)
  days="${3:?days to keep}"
  [[ "$days" =~ ^[0-9]+$ ]] && [ "$days" -gt 0 ] || die "prune: days is a number above 0" 2
  keep="$(newest "$dir" || true)"
  limit="$(date -u -d "@$(($(date -u +%s) - days * 86400))" +%Y-%m-%dT%H%M%SZ)"
  for d in "$dir"/*/; do
    d="${d%/}"; name="${d##*/}"
    # only the dated names: 2026-10-17 or 2026-10-17T011500Z
    [[ "$name" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}(T[0-9]{6}Z)?$ ]] || continue
    [ "$d" != "$keep" ] && [ ! -L "$d" ] || continue
    if [[ "$name" < "$limit" ]]; then
      rm -rf -- "$d"; echo "removed $d"
    elif [ ! -f "$d/SHA256SUMS" ] && [ -z "$(find "$d" -mtime -1)" ]; then
      rm -rf -- "$d"; echo "removed $d, an incomplete backup"
    fi
  done
  ;;
*) usage ;;
esac
