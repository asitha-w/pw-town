#!/bin/sh
# A kind cluster for the end-to-end tests (one node) with the sample shop in it. Run again: a no-op.
# Needs kind, kubectl and Docker. Then:  export KUBECONFIG=~/.kube/pw-sample.yaml
set -eu
cd "$(dirname "$0")"
. ./env.sh
kind get clusters 2>/dev/null | grep -qx "$NAME" || kind create cluster --name "$NAME" --kubeconfig "$KUBECONFIG" --wait 120s
kubectl --context "$CTX" apply -f shop.yaml >/dev/null
kubectl --context "$CTX" -n shop rollout status deploy/frontend deploy/api deploy/worker --timeout=180s
echo "sample up: context $CTX in $KUBECONFIG"
