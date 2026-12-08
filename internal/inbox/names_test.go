package inbox

import "testing"

func TestNames(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{ThreadName("https://github.com/acme/k8s-app-billing-configurations/pull/2083", "x", "prs"), "billing-2083"},
		{ThreadName("issue:https://github.com/acme/acme.x.devops/issues/754", "x", ""), "devops-754"},
		{ThreadName("k", "PR https://github.com/acme/shop/pull/12 is red", ""), "shop-12"},
		{ThreadName("disk/vol-1", "Volume data-1 is 91% full", "disk-filling"), "disk-filling-volume-data-1-is-91"},
		{ThreadName("ask/x", "Why is the shop slow?", ""), "why-is-the-shop-slow"},
		{ThreadName("a", "Health", ""), "t-health"},
		{ThreadName("a", "w-x", ""), "t-w-x"},
		{ThreadName("a", "!!!", ""), "thread"},
		{RowName(Merge, "notice:prs", "th-billing-2083"), "merge-billing-2083"},
		{RowName(Approval, "def:watch/gh-old@3", "th-health"), "approve-watch-gh-old"},
		{RowName(Direction, "inv:ik1", "th-devops-754"), "direction-devops-754"},
		{RowName(Approval, "config:7", "th-health"), "approve-power-7"},
		{RowName("tell", "task:ik1.A.1", "th-x"), "tell-ik1-a-1"},
	} {
		if c.got != c.want {
			t.Errorf("%q, want %q", c.got, c.want)
		}
	}
}
