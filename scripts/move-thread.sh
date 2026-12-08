#!/bin/sh
# One-off: moves a town made before Threads (when they were called Cases) to the new words, its
# Threads and open inbox rows to semantic ids, and its inbox to the kinds approval, merge, direction.
#
#   sh scripts/move-thread.sh <town folder>            say what would change, change nothing
#   sh scripts/move-thread.sh <town folder> --apply    change it
#
# The town folder: town.yaml's cases: section becomes threads:, and each watch's "# output: cases"
# header becomes "# output: threads" (pw refuses the old words). The database is moved by the core
# itself, once, at its next start (internal/store/move_thread.sql). The dry run also runs that move
# on the town's Postgres inside a transaction that is rolled back, and prints what it would move;
# it needs the town's Postgres container up (pw up, with pw stop on). Run it with the town stopped:
# run --apply before you start the new core. Running it again finds nothing to change.
# Delete this script once no town of the old shape is left.
set -eu
dir=${1:?usage: move-thread.sh <town folder> [--apply]}
apply=${2:-}
[ -f "$dir/town.yaml" ] || { echo "no town.yaml in $dir" >&2; exit 1; }
id=$(sed -n 's/^id: *"\{0,1\}twn-\([a-z0-9]*\)"\{0,1\} *$/\1/p' "$dir/town.yaml")
pg="pw-$id-postgres-1"
echo "TARGET: town folder $dir, database pwtown in container $pg"

files=""
grep -q '^cases:' "$dir/town.yaml" && files="$dir/town.yaml"
for f in "$dir"/watches/*; do
	[ -f "$f" ] && grep -q '^# output: cases *$' "$f" && files="$files $f"
done
if [ -z "$files" ]; then
	echo "folder: nothing to move"
else
	for f in $files; do echo "folder: $f"; done
fi
# A notify now opens an inbox item only with an action (approval, merge or direction): list the
# watches that print notify and never action. This script does not change them; they are yours.
for f in "$dir"/watches/*; do
	[ -f "$f" ] && grep -q 'notify' "$f" && ! grep -q '"action"\|action=' "$f" &&
		echo "watch: $f prints notify without action: its notices stay on their Thread until it says approval, merge or direction"
done

if [ "$apply" != "--apply" ]; then
	if docker inspect "$pg" >/dev/null 2>&1; then
		here=$(cd "$(dirname "$0")/.." && pwd)
		{
			echo "begin;"
			cat "$here/internal/store/move_thread.sql"
			echo "select 'threads ' || count(*) from town.threads;"
			echo "select 'ids moved ' || count(*) from town.threads where id like 'th-%';"
			echo "select 'knowledge nodes moved ' || count(*) from knowledge.nodes where id like 'work/th-%';"
			echo "select 'workflows with a thread ' || count(*) from dbos.workflow_status where attributes ? 'thread';"
			echo "select 'watch definitions moved ' || count(*) from town.defs where header->>'output' = 'threads';"
			echo "select 'thread ' || old || ' -> ' || new from thread_ids order by new;"
			echo "select 'inbox ' || id || ': ' || was || ' -> ' || case kind when 'closed' then 'closed (asks nothing)' else kind || ', id ' || new_id end"
			echo "  || '  ' || coalesce((select b.title from town.inbox b where b.id = m.new_id), m.title) from inbox_moves m"
			echo "  where state = 'open' order by kind, id;"
			echo "select 'inbox history (closed rows) re-kinded ' || count(*) from inbox_moves where state <> 'open';"
			echo "rollback;"
		} | docker exec -i "$pg" psql -U postgres -d pwtown -v ON_ERROR_STOP=1 -qAt
	else
		echo "database: $pg is not running; the core moves it at its next start"
	fi
	echo "dry run: nothing changed. Again with --apply to change the folder."
	exit 0
fi
for f in $files; do
	sed -i.bak -e 's/^cases:/threads:/' -e 's/^# output: cases *$/# output: threads/' "$f" && rm -f "$f.bak"
	echo "moved: $f"
done
echo "done. The core moves the database at its next start."
