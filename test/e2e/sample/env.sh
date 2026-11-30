# Shared by up.sh, down.sh and break.sh. The cluster has its own kubeconfig file, so your default
# kubeconfig is never read or changed and its current context never moves.
NAME=${PW_SAMPLE_NAME:-pw-sample}
export KUBECONFIG=${PW_SAMPLE_KUBECONFIG:-$HOME/.kube/pw-sample.yaml}
CTX=kind-$NAME
