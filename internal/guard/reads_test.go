package guard

import (
	"strings"
	"testing"
)

// Each tool's reads are carried at look; the changes that look like them are not, and anything
// not known to be a read is a change. The connection's own reads widen it word for word only.
func TestRead(t *testing.T) {
	reads := []string{
		"kubectl get pods -n shop", "kubectl describe pod web-1", "kubectl logs web-1 --since 1h", "kubectl top pods", "kubectl events",
		"kubectl auth can-i get pods", "kubectl rollout status deploy/web", "kubectl diff -f m.yaml", "kubectl version",
		"gh pr view 12", "gh pr list --state open", "gh pr diff 12", "gh pr checks 12", "gh run view 9 --log", "gh status",
		"gh search prs is:open", "gh api repos/o/r/pulls", "gh api -X GET repos/o/r", "gh api --method=get repos/o/r", "gh api -iXGET repos/o/r",
		"gh api -H Accept:application/vnd.github.raw repos/o/r/contents/x", "git clone https://github.com/o/r", "git fetch origin", "git ls-remote https://github.com/o/r",
		"az aks list", "az vm show -g rg -n vm", "az graph query -q x", "az version", "az rest --url https://management.azure.com/x",
		"gcx metrics query up", "gcx dashboards list", "gcx alert rules list", "gcx commands",
	}
	changes := []string{
		"kubectl delete pod web-1", "kubectl rollout restart deploy/web", "kubectl auth reconcile -f r.yaml", "kubectl apply -f m.yaml",
		"kubectl exec web-1 -- cat /etc/hosts", "kubectl cp web-1:/x y", "kubectl debug web-1", "kubectl scale deploy/web --replicas 0",
		"gh pr merge 12", "gh pr create --title x", "gh pr comment 12 --body x", "gh issue close 3", "gh run rerun 9",
		"gh api -X POST repos/o/r/issues", "gh api --method PATCH repos/o/r", "gh api -XPOST repos/o/r", "gh api -iX DELETE repos/o/r",
		"gh api -f title=x repos/o/r/issues", "gh api -Fbody=@b repos/o/r/issues", "gh api --field a=b repos/o/r", "gh api --raw-field=a=b repos/o/r",
		"gh api --input body.json repos/o/r", "gh api -H X-HTTP-Method-Override:DELETE repos/o/r", "gh api graphql -f query=x",
		"git push origin fix", "az aks delete -n x", "az vm restart -n x", "az aks command invoke -n x", "az rest --method post --url https://management.azure.com/x",
		"az rest -m put --url u", "az rest --body {} --url u", "gcx dashboards delete get", "gcx resources push", "gcx api /api/x", "gcx", "kubectl",
	}
	for _, c := range reads {
		if !Read(strings.Fields(c)[0], strings.Fields(c), nil) && !(strings.HasPrefix(c, "git") && Read("gh", strings.Fields(c), nil)) {
			t.Errorf("%q is a read, not carried as one", c)
		}
	}
	for _, c := range changes {
		tool := strings.Fields(c)[0]
		if tool == "git" {
			tool = "gh"
		}
		if Read(tool, strings.Fields(c), nil) {
			t.Errorf("%q is a change, read as a read", c)
		}
	}
	extra := []string{"kubectl exec -n db pg-0 -- psql -c"}
	if !Read("kubectl", strings.Fields("kubectl exec -n db pg-0 -- psql -c select"), extra) ||
		Read("kubectl", strings.Fields("kubectl exec -n db pg-1 -- psql -c select"), extra) ||
		Read("kubectl", strings.Fields("kubectl exec -n db pg-0 -- sh -c x"), extra) {
		t.Error("a connection's reads: only commands that begin with exactly its words")
	}
}
