#!/bin/sh
# One-off: gives a town made before inbox items had short ids what a new town's schema has
# (internal/store/migrations/0001_town.sql): the kind inbox in town.short_ids, the sequence
# town.short_n, the trigger that numbers each new item for a person, and an N<n> for each item for
# a person it already holds, oldest first.
#
#   sh scripts/move-inbox-short.sh <town folder>            say what would change, change nothing
#   sh scripts/move-inbox-short.sh <town folder> --apply    change it
#
# It needs the town's Postgres container up (pw up). It runs as the role that owns the town's
# tables, so the core can use what it makes. Run --apply before you start the core of the new pw;
# a core started first shows no short id on an item until then. Running it again changes nothing.
# Delete this script once no town of the old shape is left.
set -eu
dir=${1:?usage: move-inbox-short.sh <town folder> [--apply]}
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
alter table town.short_ids drop constraint if exists short_ids_kind_check;
alter table town.short_ids add constraint short_ids_kind_check check (kind in ('agent','run','watch','investigation','role','inbox'));
create sequence if not exists town.short_n;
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
