#!/bin/sh
# Breaks the sample shop in one known way, or puts it back.
#   break.sh frontend-oom   the frontend eats memory under a 4Mi limit: OOMKilled, then CrashLoopBackOff
#   break.sh api-config     the api exits at start on a bad DB_URL: CrashLoopBackOff, the reason is in its log
#   break.sh worker-image   the worker's image tag does not exist: ImagePullBackOff (no crash loop)
#   break.sh fix            the healthy shop again
set -eu
cd "$(dirname "$0")"
. ./env.sh
k() { kubectl --context "$CTX" -n shop "$@"; }
case "${1:-}" in
frontend-oom)
	k patch deploy frontend --type json -p '[
	  {"op":"replace","path":"/spec/template/spec/containers/0/command","value":["sh","-c","echo frontend up; echo warming the cache; tail /dev/zero"]},
	  {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/memory","value":"4Mi"},
	  {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/memory","value":"4Mi"}]' ;;
api-config)
	k patch deploy api --type json -p '[
	  {"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"postgres://orders@db.shop:5432"},
	  {"op":"replace","path":"/spec/template/spec/containers/0/command","value":["sh","-c","echo \"api starting, db $DB_URL\"; case \"$DB_URL\" in */orders) ;; *) echo \"fatal: DB_URL has no database name\" >&2; exit 1;; esac; sleep 3600"]}]' ;;
worker-image)
	k set image deploy/worker worker=busybox:9.99-does-not-exist ;;
fix)
	k apply -f shop.yaml
	k rollout status deploy/frontend deploy/api deploy/worker --timeout=180s ;;
*)
	sed -n 2,6p "$0"; exit 2 ;;
esac
