#!/bin/sh
# Size guard: lines of Go without tests, test/ or storetest/.
# Prints each package beside its budget and fails when a package is over its budget, when a package
# has no budget, or when the total is over the limit. A "!" marks each package that fails.
set -eu
cd "$(dirname "$0")/.."
LIMIT=21000

budget() {
	case "$1" in
	assets) echo 10 ;;
	cmd/pw) echo 3750 ;;
	internal/api) echo 7450 ;;
	internal/doctor) echo 410 ;;
	internal/flow) echo 4050 ;;
	internal/guard) echo 260 ;;
	internal/inbox) echo 600 ;;
	internal/know) echo 1450 ;;
	internal/plan) echo 1050 ;;
	internal/runes) echo 20 ;;
	internal/runner) echo 950 ;;
	internal/store) echo 120 ;;
	internal/town) echo 2000 ;;
	internal/view) echo 480 ;;
	internal/watch) echo 420 ;;
	*) echo - ;;
	esac
}

files=$(find . -name '*.go' ! -name '*_test.go' ! -path './test/*' ! -path '*/storetest/*' ! -path './.git/*' | sed 's|^\./||' | sort)
total=0
over=""
for pkg in $(for f in $files; do dirname "$f"; done | sed -E 's|^(internal/[^/]+).*|\1|' | sort -u); do
	n=0
	for f in $files; do
		case "$f" in "$pkg"/*) n=$((n + $(wc -l <"$f"))) ;; esac
	done
	b=$(budget "$pkg")
	mark=" "
	if [ "$b" = - ] || [ "$n" -gt "$b" ]; then
		mark="!"
		over="$over $pkg"
	fi
	printf '%s %-22s %6d / %s\n' "$mark" "$pkg" "$n" "$b"
	total=$((total + n))
done
mark=" "
if [ "$total" -gt "$LIMIT" ]; then mark="!"; fi
printf '%s %-22s %6d / %d\n' "$mark" total "$total" "$LIMIT"
status=0
if [ -n "$over" ]; then
	echo "size guard: over budget or without one:$over" >&2
	status=1
fi
if [ "$total" -gt "$LIMIT" ]; then
	echo "size guard: $total lines of Go without tests is over $LIMIT" >&2
	status=1
fi
exit $status
