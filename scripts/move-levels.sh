#!/bin/sh
# One-off: brings a town made before earned levels to what a new town has
# (internal/store/migrations/0001_town.sql, docs/design/levels.md):
#   - town.connections gets the columns changes (none, propose or finish; none for every existing
#     connection: read only until the overseer says otherwise) and reads;
#   - every playbook marked reviewed is unmarked: the Mayor could mark one before, and a review now
#     binds one version and only the overseer's session gives it. The list is printed, to review
#     again (pw know set playbook/<slug> reviewed=true);
#   - town.yaml loses its autonomy line, which a new pw refuses.
#
#   sh scripts/move-levels.sh <town folder>            say what would change, change nothing
#   sh scripts/move-levels.sh <town folder> --apply    change it
#
# It needs the town's Postgres container up (pw up). It runs as the role that owns the town's
# tables, so the core can use what it makes. Run --apply before you start the core of the new pw:
# a core started first fails on the missing columns. Running it again changes nothing. Delete this
# script once no town of the old shape is left.
set -eu
dir=${1:?usage: move-levels.sh <town folder> [--apply]}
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
do $$ begin execute format('set local role %I', (select tableowner from pg_tables where schemaname = 'town' and tablename = 'connections')); end $$;
set local client_min_messages = warning;
select 'connections, each read only until you say otherwise ' || count(*) from town.connections
  where state = 'active' and not exists (select 1 from information_schema.columns
    where table_schema = 'town' and table_name = 'connections' and column_name = 'changes');
alter table town.connections add column if not exists changes text not null default 'none'
  check (changes in ('none', 'propose', 'finish'));
alter table town.connections add column if not exists reads jsonb not null default '[]';
select 'to review again: ' || id from knowledge.nodes where type = 'playbook' and fields->>'reviewed' = 'true' order by id;
update knowledge.nodes set fields = fields || '{"reviewed": false}', version = version + 1, updated_at = now() where type = 'playbook' and fields->>'reviewed' = 'true';
SQL
	echo "$end;"
} | docker exec -i "$pg" psql -U postgres -d pwtown -v ON_ERROR_STOP=1 -qAt
if grep -q '^autonomy:' "$dir/town.yaml"; then
	echo "town.yaml: $(grep '^autonomy:' "$dir/town.yaml") goes"
	[ "$end" = commit ] && sed -i.bak '/^autonomy:/d' "$dir/town.yaml"
fi
if [ "$end" = rollback ]; then
	echo "dry run: nothing changed. Again with --apply to change it."
else
	echo "done. Every connection is read only (changes: none) until you say otherwise: pw config set connections.<name>.changes propose"
fi
