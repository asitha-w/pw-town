package guard

import (
	"strings"
	"testing"
)

// TestNamespaces: a kubectl connection held to namespaces carries a command only in them, read in
// every form of the option; reads of cluster-scoped kinds stay allowed, changes to them never; a
// file needs the option; with no list nothing is checked.
func TestNamespaces(t *testing.T) {
	held := []string{"shop", "web"}
	for _, c := range []struct {
		cmd    string
		change bool
		ok     bool
	}{
		{"kubectl get pods -n shop", false, true},
		{"kubectl get pods -nshop", false, true},
		{"kubectl get pods -n=shop", false, true},
		{"kubectl get pods --namespace shop", false, true},
		{"kubectl get pods --namespace=web", false, true},
		{"kubectl get -o yaml -n shop pods", false, true},
		{"kubectl logs web-0 -n shop -c app", false, true},
		{"kubectl rollout restart deploy/web -n shop", true, true},
		{"kubectl get pods", false, false},
		{"kubectl get pods -n other", false, false},
		{"kubectl get pods -nother", false, false},
		{"kubectl get pods --namespace=other", false, false},
		{"kubectl get pods --namespace other", false, false},
		{"kubectl get pods -n shop -n other", false, false},
		{"kubectl get pods -n= shop", false, false},
		{"kubectl get pods -A", false, false},
		{"kubectl get pods -oyamlA -n shop", false, true}, // the A is -o's value
		{"kubectl get pods -An shop", false, false},
		{"kubectl get pods --all-namespaces", false, false},
		{"kubectl get --raw /api/v1/namespaces/other/pods", false, false},
		{"kubectl get nodes", false, true},
		{"kubectl get ns", false, true},
		{"kubectl describe node/n1", false, true},
		{"kubectl get storageclasses,pv", false, true},
		{"kubectl get nodes,pods", false, false},
		{"kubectl top nodes", false, true},
		{"kubectl version", false, true},
		{"kubectl api-resources", false, true},
		{"kubectl cluster-info dump", false, false},
		{"kubectl delete node n1", true, false},
		{"kubectl label nodes n1 x=y -n shop", true, false},
		{"kubectl create namespace other", true, false},
		{"kubectl delete clusterrole.rbac.authorization.k8s.io/x", true, false},
		{"kubectl cordon n1", true, false},
		{"kubectl apply -f deploy.yaml", true, false},
		{"kubectl apply -fdeploy.yaml", true, false},
		{"kubectl diff --filename=deploy.yaml", false, false},
		{"kubectl apply -f deploy.yaml -n shop", true, true},
		{"kubectl exec web-0 -n shop -- ls -n other", true, true},
		// a short option that takes no value in this verb never hides the next word
		{"kubectl logs -n shop -p -nkube-system web-0", false, false},
		{"kubectl logs -n shop -f -n kube-system web-0", false, false},
		{"kubectl logs -n shop -pnkube-system web-0", false, false},
		{"kubectl logs -n shop -fp --namespace=kube-system web-0", false, false},
		{"kubectl logs -n shop -p --namespace kube-system web-0", false, false},
		{"kubectl logs -n shop -p -n=kube-system web-0", false, false},
		{"kubectl logs -n kube-system -n shop web-0", false, false},
		{"kubectl get pods -l --namespace shop", false, false}, // -l takes "--namespace": no namespace named
		{"kubectl logs -n shop -p -f web-0", false, true},
		{"kubectl get pods -n shop -ojson", false, true},
		{"kubectl get pods -n shop -l app=web,tier=n", false, true},
	} {
		rule := Namespaces(strings.Fields(c.cmd), held, c.change)
		if (rule == "") != c.ok {
			t.Errorf("%s: rule %q, want carried %v", c.cmd, rule, c.ok)
		}
	}
	if Namespaces(strings.Fields("kubectl get pods -A"), nil, false) != "" || Namespaces(strings.Fields("gcx metrics query -n x"), held, false) != "" {
		t.Error("a connection with no namespaces, or another tool, was checked")
	}
}
