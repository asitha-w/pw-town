#!/bin/sh
# Deletes the sample cluster and its kubeconfig file.
set -eu
cd "$(dirname "$0")"
. ./env.sh
kind delete cluster --name "$NAME" --kubeconfig "$KUBECONFIG"
rm -f "$KUBECONFIG"
