#!/bin/sh
# One-off: brings a town made before following through to what a new town has
# (internal/store/migrations/0001_town.sql, docs/design/following-through.md):
#   - the table town.settled, its index and its change trigger (a new town's 0001 makes them; an
#     existing town applied 0001 before they were in it, so its core would fail on the missing
#     table). The record kind miss and the phase following are written by the core at every start
#     (enums.sql) and need nothing here.
#   - nothing else moves: settled rows start empty (a finding answered before this settles at its
#     next answer), and Works recorded before keep their old path (dbos.Patch "follow").
#
# Levels change with it, from the record as it stands: a Work that carried a change counts as good
# only when it ended verified, which no Work before this did, so a playbook at finish on such Works
# falls back to propose. The script prints those playbooks; nothing is written for them.
#
#   sh scripts/move-follow.sh <town folder>            say what would change, change nothing
#   sh scripts/move-follow.sh <town folder> --apply    change it
#
# It needs the town's Postgres container up (pw up). It runs as the role that owns the town's
# tables, so the core can use what it makes. Run --apply before you start the core of the new pw.
# Running it again changes nothing. Delete this script once no town of the old shape is left.
set -eu
dir=${1:?usage: move-follow.sh <town folder> [--apply]}
apply=${2:-}
[ -f "$dir/town.yaml" ] || { echo "no town.yaml in $dir" >&2; exit 1; }
id=$(sed -n 's/^id: *"\{0,1\}twn-\([a-z0-9]*\)"\{0,1\} *$/\1/p' "$dir/town.yaml")
pg="pw-$id-postgres-1"
echo "TARGET: database pwtown in container $pg (town folder $dir)"
docker inspect "$pg" >/dev/null 2>&1 || { echo "$pg is not running: pw up first" >&2; exit 1; }

end=rollback
[ "$apply" = "--apply" ] && end=commit
{
	echo "begin;"
	cat <<'SQL'
do $$ begin execute format('set local role %I', (select tableowner from pg_tables where schemaname = 'town' and tablename = 'work')); end $$;
set local client_min_messages = warning;
select 'town.settled is made' where not exists (select 1 from pg_tables where schemaname = 'town' and tablename = 'settled');
create table if not exists town.settled (
  key     text primary key,
  watch   text not null,
  hash    text not null,
  work    text not null,
  answer  text not null default '',
  at      timestamptz not null default now(),
  seen_at timestamptz not null default now(),
  seen    int not null default 0);
create index if not exists settled_watch on town.settled (watch);
drop trigger if exists settled_changed on town.settled;
create trigger settled_changed after insert or delete on town.settled
  for each statement execute function town.changed();
select 'playbook counted good on a change that was never verified (finish may fall back to propose): ' || p
  from (select distinct w.labels->>'playbook' p from town.record w where w.kind = 'work' and w.labels->>'outcome' = 'answered'
    and w.labels ? 'playbook' and exists (select 1 from town.record c where c.kind = 'call' and c.work = w.work
    and c.labels->>'change' = 'yes' and c.labels->>'refused' = 'no' and c.body->>'exit_code' = '0')) x order by p;
SQL
	echo "$end;"
} | docker exec -i "$pg" psql -U postgres -d pwtown -v ON_ERROR_STOP=1 -qAt
if [ "$end" = rollback ]; then
	echo "dry run: nothing changed. Again with --apply to change it."
else
	echo "done. Start the new pw (pw up); pw list playbook shows each playbook's level as it now counts."
fi
