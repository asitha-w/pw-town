#!/bin/sh
# Size guard: lines of Go without tests, test/ or storetest/.
# Prints each package beside its budget, marks one over budget with "!", and fails only when the
# total is over the limit.
set -eu
cd "$(dirname "$0")/.."
LIMIT=21000

budget() {
	case "$1" in
	cmd/pw) echo 4700 ;;
	internal/town) echo 2300 ;;
	internal/store) echo 150 ;;
	internal/api) echo 6500 ;;
	internal/flow) echo 2500 ;;
	internal/runner) echo 1200 ;;
	internal/guard) echo 850 ;;
	internal/doctor) echo 500 ;;
	internal/watch) echo 600 ;;
	internal/plan) echo 900 ;;
	internal/know) echo 1500 ;;
	internal/view) echo 1300 ;;
	internal/inbox) echo 350 ;;
	*) echo - ;;
	esac
}

files=$(find . -name '*.go' ! -name '*_test.go' ! -path './test/*' ! -path '*/storetest/*' ! -path './.git/*' | sed 's|^\./||' | sort)
total=0
for pkg in $(for f in $files; do dirname "$f"; done | sed -E 's|^(internal/[^/]+).*|\1|' | sort -u); do
	n=0
	for f in $files; do
		case "$f" in "$pkg"/*) n=$((n + $(wc -l <"$f"))) ;; esac
	done
	b=$(budget "$pkg")
	mark=" "
	if [ "$b" != - ] && [ "$n" -gt "$b" ]; then mark="!"; fi
	printf '%s %-22s %6d / %s\n' "$mark" "$pkg" "$n" "$b"
	total=$((total + n))
done
printf '  %-22s %6d / %d\n' total "$total" "$LIMIT"
if [ "$total" -gt "$LIMIT" ]; then
	echo "size guard: $total lines of Go without tests is over $LIMIT" >&2
	exit 1
fi
