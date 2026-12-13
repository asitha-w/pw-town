#!/bin/sh
# One-off: brings a town made before a kube connection could be held to namespaces to what a new
# town has (internal/store/migrations/0001_town.sql, docs/design/door.md):
#   - town.connections gets the column namespaces (empty for every existing connection: no hold,
#     as before). The core's next start writes town.yaml's namespaces: into it; a connection given
#     namespaces: is revoked and agreed again under a new id, as any change of its agreement is.
#   - nothing else moves.
#
#   sh scripts/move-namespaces.sh <town folder>            say what would change, change nothing
#   sh scripts/move-namespaces.sh <town folder> --apply    change it
#
# It needs the town's Postgres container up (pw up). It runs as the role that owns the town's
# tables, so the core can use what it makes. Run --apply before you start the core of the new pw:
# a core started first fails on the missing column. Running it again changes nothing. Delete this
# script once no town of the old shape is left.
set -eu
dir=${1:?usage: move-namespaces.sh <town folder> [--apply]}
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
select 'town.connections gets the column namespaces: every connection stays unheld' where not exists (select 1 from information_schema.columns
    where table_schema = 'town' and table_name = 'connections' and column_name = 'namespaces');
alter table town.connections add column if not exists namespaces jsonb not null default '[]';
SQL
	echo "$end;"
} | docker exec -i "$pg" psql -U postgres -d pwtown -v ON_ERROR_STOP=1 -qAt
if [ "$end" = rollback ]; then
	echo "dry run: nothing changed. Again with --apply to change it."
else
	echo "done. Hold a kube connection to namespaces with: pw config set connections.<name>.namespaces \"[<namespace>]\""
fi
