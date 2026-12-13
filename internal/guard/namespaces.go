package guard

import (
	"fmt"
	"slices"
	"strings"
)

// clusterKinds are the cluster-scoped kinds kubectl names, singular, and their short names.
var clusterKinds = strings.Fields("node no namespace ns persistentvolume pv storageclass sc clusterrole clusterrolebinding " +
	"customresourcedefinition crd priorityclass pc ingressclass runtimeclass volumeattachment csidriver csinode apiservice " +
	"mutatingwebhookconfiguration validatingwebhookconfiguration certificatesigningrequest csr componentstatus cs")

// Namespaces is why a kubectl command breaks a connection held to namespaces (town.yaml
// namespaces:), or "". A word check like the floor; RBAC on the login is the hard limit
// (docs/design/door.md, which lists what it refuses).
func Namespaces(argv, allowed []string, change bool) string {
	if len(allowed) == 0 || len(argv) < 2 || argv[0] != "kubectl" {
		return ""
	}
	verb, held := argv[1], ": this connection is held to the namespaces "+strings.Join(allowed, ", ")
	var named, words []string
	file := false
	value := func(i int, v string, inline bool) (int, string) { // an option's value: in its word, else the next word
		if inline || v != "" || i+1 >= len(argv) {
			return i, v
		}
		return i + 1, argv[i+1]
	}
	for i := 2; i < len(argv) && argv[i] != "--"; i++ {
		a, v := argv[i], ""
		name, rest, eq := strings.Cut(a, "=")
		switch {
		case name == "--all-namespaces" || name == "--raw":
			return name + held
		case slices.Contains(strings.Fields("--namespace --filename --output --selector --container --field-selector"), name):
			if i, v = value(i, rest, eq); name == "--namespace" {
				named = append(named, v)
			}
			file = file || name == "--filename"
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-"):
			for j, c := range a[1:] { // a group of short options, read as pflag reads one
				if c == 'A' {
					return "-A" + held
				} else if strings.ContainsRune("onlfcLpC", c) {
					rest = a[2+j:]
					if i, v = value(i, strings.TrimPrefix(rest, "="), strings.HasPrefix(rest, "=")); c == 'n' {
						named = append(named, v)
					}
					file = file || c == 'f'
					break
				}
			}
		default:
			words = append(words, a)
		}
	}
	if verb == "cordon" || verb == "uncordon" || verb == "drain" || change && slices.ContainsFunc(words, clusterKind) {
		return "a change to a cluster-scoped object" + held
	}
	for _, n := range named {
		if !slices.Contains(allowed, n) {
			return fmt.Sprintf("namespace %q%s", n, held)
		}
	}
	switch {
	case len(named) > 0, slices.Contains(strings.Fields("version api-resources api-versions explain auth"), verb), verb == "cluster-info" && len(words) == 0:
		return ""
	case file:
		return "name the namespace with -f (kubectl " + verb + " -n <namespace> -f …): kubectl then refuses a file whose own namespace differs" + held
	case !change && len(words) > 0 && !slices.ContainsFunc(strings.Split(words[0], ","), func(k string) bool { return !clusterKind(k) }):
		return "" // a read of cluster-scoped kinds only (nodes, namespaces, storage classes)
	}
	return "name the namespace: kubectl " + verb + " -n <namespace> …" + held
}

// clusterKind reports whether a resource word (kind, kind/name, kind.group, kind1,kind2; plural or
// singular) names a cluster-scoped kind.
func clusterKind(w string) bool {
	return slices.ContainsFunc(strings.Split(strings.ToLower(w), ","), func(k string) bool {
		k, _, _ = strings.Cut(k, "/")
		k, _, _ = strings.Cut(k, ".")
		return slices.ContainsFunc([]string{k, strings.TrimSuffix(k, "s"), strings.TrimSuffix(k, "es")}, func(s string) bool { return slices.Contains(clusterKinds, s) })
	})
}
