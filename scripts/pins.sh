#!/bin/sh
# Pins guard: files that cannot read versions.env must name the same versions it does.
set -eu
cd "$(dirname "$0")/.."
. ./versions.env
fail=0
need() { # file value
	if ! grep -qF -- "$2" "$1"; then echo "pins: $1 does not name $2 (versions.env)" >&2; fail=1; fi
}
need .github/workflows/ci.yml "image: $POSTGRES_IMAGE"
need dev/compose.yaml "\${POSTGRES_IMAGE:-$POSTGRES_IMAGE}"
if grep -q dbos-transact-golang go.mod; then need go.mod "github.com/dbos-inc/dbos-transact-golang $DBOS_VERSION"; fi
case "$BASE_IMAGE" in node:"$NODE_VERSION"-*) ;; *) echo "pins: BASE_IMAGE is not node:$NODE_VERSION" >&2; fail=1 ;; esac
exit $fail
