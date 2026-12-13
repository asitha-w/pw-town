#!/bin/sh
# One-off: moves a town made before knowledge at the centre to what a new town has
# (docs/design/knowledge.md, internal/store/migrations/0002_knowledge.sql):
#   - every node, entry and link in the database is written out as a file in <town>/knowledge, a
#     new git repository: one commit per node, at the time and by the writer of its last change;
#   - the review of each playbook marked reviewed becomes a row of knowledge.reviews (the version
#     its last review line names), and the field reviewed goes;
#   - the embedding columns and the vector extension go; nodes get the column hash;
#   - a snapshot of every node, entry and link stays in knowledge.moved_* until --check finds that
#     the index rebuilt from the files alone has all of it.
#
# Back up the town first: docker exec pw-<id>-postgres-1 pg_dump -U postgres pwtown > town-backup.sql
#
#   sh scripts/move-knowledge.sh <town folder>            say what would move, change nothing
#   sh scripts/move-knowledge.sh <town folder> --apply    move it (the core stopped, Postgres up)
#   pw up && pw know rebuild                              the new pw reads the files in
#   sh scripts/move-knowledge.sh <town folder> --check    prove nothing was lost; drop the snapshot
#
# --apply needs the town's Postgres container up and its core stopped (docker stop
# pw-<id>-core-1): a core writing during the move would write to the database only. It refuses a
# town whose knowledge folder is a git repository already, so running it again moves nothing.
# Delete this script and move-knowledge.sql once no town of the old shape is left.
set -eu
dir=${1:?usage: move-knowledge.sh <town folder> [--apply|--check]}
mode=${2:-}
here=$(cd "$(dirname "$0")" && pwd)
[ -f "$dir/town.yaml" ] || { echo "no town.yaml in $dir" >&2; exit 1; }
id=$(sed -n 's/^id: *"\{0,1\}twn-\([a-z0-9]*\)"\{0,1\} *$/\1/p' "$dir/town.yaml")
pg="pw-$id-postgres-1"
k="$dir/knowledge"
echo "TARGET: database pwtown in container $pg, folder $k (town folder $dir)"
docker inspect "$pg" >/dev/null 2>&1 || { echo "$pg is not running: pw up, then docker stop pw-$id-core-1" >&2; exit 1; }

part() { sed -n "/^-- @$1:/,/^-- @/p" "$here/move-knowledge.sql"; }
psql() {
	{
		echo "begin;"
		echo "do \$\$ begin execute format('set local role %I', (select tableowner from pg_tables where schemaname = 'knowledge' and tablename = 'nodes')); end \$\$;"
		echo "set local client_min_messages = warning;"
		cat
		echo "commit;"
	} | docker exec -i "$pg" psql -U postgres -d pwtown -v ON_ERROR_STOP=1 -qAt
}

if [ "$mode" = --check ]; then
	out=$(part check | psql)
	echo "$out"
	if echo "$out" | grep -q '^lost'; then
		echo "something was lost: the snapshot stays in knowledge.moved_*; fix the files, pw know rebuild, and check again" >&2
		exit 1
	fi
	echo "drop table knowledge.moved_nodes, knowledge.moved_entries, knowledge.moved_edges;" | psql
	echo "nothing lost; the snapshot is dropped."
	exit 0
fi

[ -d "$k/.git" ] && { echo "$k is a git repository already: this town has moved (--check proves it)"; exit 0; }
echo "the database holds:"
echo "select type || ': ' || count(*) || ' node(s)' from knowledge.nodes group by type
	union all select 'entries: ' || count(*) from knowledge.entries union all select 'links: ' || count(*) from knowledge.edges
	union all select 'reviewed, to carry: ' || id from knowledge.nodes where type = 'playbook' and fields->>'reviewed' = 'true';" | psql
if [ "$mode" != --apply ]; then
	echo "dry run: nothing changed. Back the town up, stop its core, and run again with --apply."
	exit 0
fi
[ "$(docker inspect -f '{{.State.Running}}' "pw-$id-core-1" 2>/dev/null)" = true ] && { echo "the core is running: docker stop pw-$id-core-1 first" >&2; exit 1; }

part move | psql
rows=$(mktemp)
trap 'rm -f "$rows"' EXIT
part render | psql >"$rows"
mkdir -p "$k"
git -C "$k" init -q -b main
n=0
while IFS='|' read -r node epoch by b64; do
	f="$k/$node.md"
	mkdir -p "$(dirname "$f")"
	printf '%s' "$b64" | base64 -d >"$f"
	git -C "$k" add -- "$node.md"
	GIT_AUTHOR_DATE="@$epoch +0000" GIT_COMMITTER_DATE="@$epoch +0000" git -C "$k" -c user.name="pw town" -c user.email=town@pw.invalid \
		-c commit.gpgsign=false -c core.hooksPath=/dev/null commit -q -m "moved from the database: $node" -m "Writer: $by (move)" -- "$node.md"
	n=$((n + 1))
done <"$rows"
echo "done: $n node file(s) in $k, one commit each. Next: pw up, pw know rebuild, then this script with --check."
