#!/bin/sh
# One-off: brings a town made before runners carried calls over the API to what a new town has
# (internal/store/migrations/0001_town.sql, docs/design/rings.md):
#   - town.connections gets the column runner, filled with the town's local runner for every
#     connection, so no agreement is revoked by the move (every login is on the local runner today);
#   - the tables town.runners (each runner's identity: the hashes of its registration token and
#     credential) and town.handoffs (the calls the core hands to runners) are made, empty.
#   - a brokered command a local runner of the old pw had taken and not finished is not moved: its
#     call is recorded lost when its wait ends, never run twice. The dry run counts them; stop the
#     town's work first (pw stop, let running calls end) to have none.
# The local runner enrols itself at its first start (its credential lands in
# .pw/secrets/runners/<name>); nothing else is needed for a town on one machine.
#
#   sh scripts/move-rings.sh <town folder>            say what would change, change nothing
#   sh scripts/move-rings.sh <town folder> --apply    change it
#
# It needs the town's Postgres container up (pw up). It runs as the role that owns the town's
# tables, so the core can use what it makes. Run --apply before you start the core of the new pw:
# a core started first fails on the missing tables. Running it again changes nothing. Delete this
# script once no town of the old shape is left.
set -eu
dir=${1:?usage: move-rings.sh <town folder> [--apply]}
apply=${2:-}
[ -f "$dir/town.yaml" ] || { echo "no town.yaml in $dir" >&2; exit 1; }
id=$(sed -n 's/^id: *"\{0,1\}twn-\([a-z0-9]*\)"\{0,1\} *$/\1/p' "$dir/town.yaml")
local=$(awk '/^ *- name:/ {n=$3} /^ *where: *local/ {print n; exit}' "$dir/town.yaml" | tr -d '"')
case "$local" in ''|*[!a-z0-9-]*) echo "town.yaml names no local runner I can read" >&2; exit 1 ;; esac
pg="pw-$id-postgres-1"
echo "TARGET: database pwtown in container $pg (town folder $dir); connections held by runner $local"
docker inspect "$pg" >/dev/null 2>&1 || { echo "$pg is not running: pw up first" >&2; exit 1; }

end=rollback
[ "$apply" = "--apply" ] && end=commit
{
	echo "begin;"
	cat <<SQL
do \$\$ begin execute format('set local role %I', (select tableowner from pg_tables where schemaname = 'town' and tablename = 'connections')); end \$\$;
set local client_min_messages = warning;
select 'town.connections gets the column runner: every connection is held by $local' where not exists (select 1 from information_schema.columns
    where table_schema = 'town' and table_name = 'connections' and column_name = 'runner');
select 'brokered commands taken by the old local runner and not finished (recorded lost when their wait ends): ' || count(*)
    from dbos.workflow_status where name = 'command' and status in ('PENDING', 'ENQUEUED');
do \$\$ begin
  if not exists (select 1 from information_schema.columns where table_schema = 'town' and table_name = 'connections' and column_name = 'runner') then
    alter table town.connections add column runner text not null default '';
    update town.connections set runner = '$local';
  end if;
end \$\$;
select 'town.runners and town.handoffs are made, empty' where to_regclass('town.handoffs') is null;
create table if not exists town.runners (
  name         text primary key,
  invite       text unique,
  invite_until timestamptz,
  credential   text unique,
  state        text not null default 'invited' check (state in ('invited','active','revoked')),
  joined_at    timestamptz,
  revoked_at   timestamptz,
  seen         timestamptz);
create table if not exists town.handoffs (
  id         text primary key,
  runner     text not null,
  body       jsonb not null,
  state      text not null default 'queued' check (state in ('queued','claimed','done','lost')),
  outcome    jsonb,
  at         timestamptz not null default now(),
  claim_by   timestamptz not null,
  due        timestamptz not null,
  claimed_at timestamptz);
create index if not exists handoffs_waiting on town.handoffs (runner, at) where state in ('queued','claimed');
SQL
	echo "$end;"
} | docker exec -i "$pg" psql -U postgres -d pwtown -v ON_ERROR_STOP=1 -qAt
if [ "$end" = rollback ]; then
	echo "dry run: nothing changed. Again with --apply to change it."
else
	echo "done. Start the new pw: pw up. A runner on another machine: INSTALL.md, \"A runner on another machine\"."
fi
