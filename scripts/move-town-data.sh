#!/bin/sh
# One-off: brings the short ids and runners of a town made before this release to what a new town's
# schema has (internal/store/migrations/0001_town.sql):
#   - inbox items for a person get short ids N<n>: the kind inbox, the sequence town.short_n, the
#     trigger that numbers each new item, and an N<n> for each item it already holds, oldest first;
#   - jobs get their own short ids J<n>: the kind job, the sequence town.short_j, the trigger branch,
#     and each job that held a role's P<n> filed again as a job, oldest first;
#   - a runner's place is local or docker, as town.yaml allows;
#   - each call town.tool_calls holds gets the telemetry record (kind call) a new core writes as it
#     records one, so Trends' Connections figures have the history the table keeps. Only calls
#     older than the oldest call record are added, so a core that started first loses nothing and
#     nothing is counted twice; upkeep rolls those older than limits.telemetry_days into day records.
#
#   sh scripts/move-town-data.sh <town folder>            say what would change, change nothing
#   sh scripts/move-town-data.sh <town folder> --apply    change it
#
# It needs the town's Postgres container up (pw up). It runs as the role that owns the town's
# tables, so the core can use what it makes. Run --apply before you start the core of the new pw:
# a core started first shows no short id on an inbox item, and gives a new job none, until then.
# Running it again changes nothing. Delete this script once no town of the old shape is left.
set -eu
dir=${1:?usage: move-town-data.sh <town folder> [--apply]}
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
do $$ begin execute format('set local role %I', (select tableowner from pg_tables where schemaname = 'town' and tablename = 'short_ids')); end $$;
select 'items for a person without a short id ' || count(*) from town.inbox b where addressee in ('session', 'overseer')
  and not exists (select 1 from town.short_ids s where s.kind = 'inbox' and s.ref = b.id);
select 'jobs without a short id of their own ' || count(distinct name) from town.defs d where d.kind = 'job'
  and not exists (select 1 from town.short_ids s where s.kind = 'job' and s.ref = d.name);
select 'runners in place remote ' || count(*) from town.runners where place not in ('local', 'docker');
alter table town.short_ids drop constraint if exists short_ids_kind_check;
alter table town.short_ids add constraint short_ids_kind_check check (kind in ('agent','run','watch','investigation','role','job','inbox'));
create sequence if not exists town.short_n;
create sequence if not exists town.short_j;
create or replace function town.short_id() returns trigger language plpgsql as $f$
declare k text; p text; r text;
begin
  if tg_table_name = 'tasks' then
    r := new.id;
    if new.kind = 'watch' then k := 'run'; p := 'r'; else k := 'agent'; p := 'a'; end if;
  elsif tg_table_name = 'investigations' then
    k := 'investigation'; p := 'i'; r := new.id;
  elsif tg_table_name = 'inbox' then
    k := 'inbox'; p := 'n'; r := new.id;
  elsif new.kind = 'watch' then
    k := 'watch'; p := 'w'; r := new.name;
  elsif new.kind = 'job' then
    k := 'job'; p := 'j'; r := new.name;
  else
    k := 'role'; p := 'p'; r := new.name;
  end if;
  insert into town.short_ids (short, kind, ref)
    select upper(p) || nextval(('town.short_' || p)::regclass), k, r
    where not exists (select 1 from town.short_ids s where s.kind = k and s.ref = r)
    on conflict do nothing;
  return null;
end $f$;
drop trigger if exists inbox_short on town.inbox;
create trigger inbox_short after insert on town.inbox for each row
  when (new.addressee in ('session', 'overseer')) execute function town.short_id();
insert into town.short_ids (short, kind, ref)
  select 'N' || nextval('town.short_n'), 'inbox', id from (select b.id from town.inbox b where addressee in ('session', 'overseer')
    and not exists (select 1 from town.short_ids s where s.kind = 'inbox' and s.ref = b.id) order by b.created_at, b.id) x;
-- a job's P<n> goes; a role of the same name keeps its own
select 'job ' || s.ref || ' gives up ' || s.short from town.short_ids s where s.kind = 'role'
  and exists (select 1 from town.defs d where d.kind = 'job' and d.name = s.ref)
  and not exists (select 1 from town.defs d where d.kind = 'role' and d.name = s.ref);
delete from town.short_ids s where s.kind = 'role'
  and exists (select 1 from town.defs d where d.kind = 'job' and d.name = s.ref)
  and not exists (select 1 from town.defs d where d.kind = 'role' and d.name = s.ref);
insert into town.short_ids (short, kind, ref)
  select 'J' || nextval('town.short_j'), 'job', name from (select d.name from town.defs d where d.kind = 'job'
    and not exists (select 1 from town.short_ids s where s.kind = 'job' and s.ref = d.name)
    group by d.name order by min(d.proposed_at), d.name) x;
select 'job ' || s.ref || ' is ' || s.short from town.short_ids s where s.kind = 'job' order by s.short;
alter table town.runners drop constraint if exists runners_place_check;
alter table town.runners add constraint runners_place_check check (place in ('local','docker'));
-- the call records: the same labels as api.callRecord writes (flow.CallTool for the tool)
select 'calls without a telemetry record ' || count(*) || coalesce(', from ' || min(ended_at)::date, '') from town.tool_calls
  where ended_at < coalesce((select min(at) from town.telemetry where kind = 'call' or (kind = 'day' and labels->>'kind' = 'call')), 'infinity');
insert into town.telemetry (at, kind, name, run, labels)
  select ended_at, 'call', asked_kind, asked_by, jsonb_strip_nulls(jsonb_build_object('connection', connection,
    'tool', case when tool in ('kubectl', 'az', 'gh', 'git', 'gcx') then tool else 'other' end,
    'refused', case when decision = 'refused' then 'yes' else 'no' end))
  from town.tool_calls where ended_at < coalesce((select min(at) from town.telemetry where kind = 'call'
    or (kind = 'day' and labels->>'kind' = 'call')), 'infinity') order by ended_at;
select 'open item ' || s.short || ' is ' || b.id from town.inbox b join town.short_ids s on s.kind = 'inbox' and s.ref = b.id
  where b.state = 'open' order by b.created_at, b.id;
SQL
	echo "$end;"
} | docker exec -i "$pg" psql -U postgres -d pwtown -v ON_ERROR_STOP=1 -qAt
if [ "$end" = rollback ]; then
	echo "dry run: nothing changed. Again with --apply to change it."
else
	echo "done."
fi
