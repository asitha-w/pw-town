package guard

import "strings"

// floor is a tool's part of the broker that no town.yaml can open, checked before the never list.
// Each tool's commands were read once against four questions: does it print the login, send it
// elsewhere, mint a new credential and hand it back, or run a program or read config from a path the
// worker can write? What answered yes is here. It is a list: a tool upgrade that adds a command or option means reading it again.
type floor struct {
	verbs     []string            // the only words allowed right after the tool; nil: any not refused
	notVerbs  []string            // words refused right after the tool
	words     []string            // command words refused wherever they stand
	parts     []string            // parts of a hyphenated word (connection-string is one) refused wherever they stand
	flags     []string            // options refused in every form
	verbFlags map[string][]string // options refused under one verb
	short     string              // short options that take a value, to read -abc as pflag does
	urls      map[string][]string // under these verbs, an argument holding // starts with one of these
}

var github = []string{"https://github.com/"}

var floors = map[string]floor{
	// kubectl: no config, proxy, port-forward, edit, plugin, kustomize or alpha (not on verbs; an
	// unknown verb would run a kubectl-<verb> plugin); no certificate (approving a signing request
	// mints a client certificate) and no create token; no option that names another kubeconfig,
	// cluster, server, user or credential, a cache or profile path, a kustomize plugin, or a -v that
	// logs requests.
	"kubectl": {
		verbs: strings.Fields("get describe logs top events explain api-resources api-versions version cluster-info auth " +
			"apply create delete replace patch label annotate set scale rollout autoscale expose run exec cp debug attach wait diff " +
			"cordon uncordon drain taint"),
		words: []string{"token"},
		flags: strings.Fields("--kubeconfig --context --cluster --user --server -s --token --as --as-group --as-uid " +
			"--certificate-authority --client-certificate --client-key --username --password --insecure-skip-tls-verify " +
			"--as-user-extra --kuberc --proxy-url --vmodule --tls-server-name --cache-dir --profile --profile-output -v --v -k " +
			"--kustomize --enable-alpha-plugins " +
			"--enable-exec --enable-helm --helm-command"),
		short: "onlfcLpC",
	},
	// gh: no auth, config, alias, extension, codespace or browse (not on verbs; an unknown verb runs
	// an alias or an extension); nothing that clones or checks out with gh's own git (a worker clones
	// with git), adds a key (deploy-key; ssh-key and gpg-key are not on verbs), opens a browser or
	// editor, or names another host; gh api reaches api.github.com.
	"gh": {
		verbs: strings.Fields("api pr issue repo run workflow release search label status cache secret variable ruleset project gist org"),
		words: strings.Fields("clone checkout sync set-default deploy-key"),
		flags: strings.Fields("--hostname --clone --web -w --editor"),
		short: "RtbFfHXqLBlamjpTeEoOnDcdgiNkuyzSrs",
		urls:  map[string][]string{"api": {"https://api.github.com/"}},
	},
	// az: no login, token, config, extension, cloud (endpoints), ssh, credential download (aks
	// get-credentials, acr login) or installer; nothing that mints or shows a secret: its tree is too
	// large to list them, so any word with a part key(s), credential(s), token(s), sas, secrets,
	// password(s) or connection-string(s) (signalr key list, list-read-only-keys, generate-sas,
	// list-connection-strings), and a publishing profile; no --debug; az rest reaches ARM and Graph,
	// and never with --resource (which sends a token to any URL).
	"az": {
		notVerbs:  strings.Fields("config extension cloud find init feedback interactive upgrade self-test bicep login logout ssh"),
		words:     strings.Fields("login logout install-cli ssh create-for-rbac list-publishing-profiles"),
		parts:     strings.Fields("key keys credential credentials token tokens sas secrets password passwords connectionstring connectionstrings"),
		flags:     strings.Fields("--debug --expose-token"),
		verbFlags: map[string][]string{"rest": {"--resource"}},
		urls:      map[string][]string{"rest": {"https://management.azure.com/", "https://graph.microsoft.com/"}},
	},
	// gcx: no config, login, setup, skills, providers, dev or completion (not on verbs), no editor or
	// server, no other config or context, nothing that logs request headers; gcx api takes a path.
	"gcx": {
		verbs: strings.Fields("aio11y alert api appo11y datasources dashboards fleet frontend irm k6 kg logs metrics " +
			"profiles slo synth traces resources commands help-tree"),
		words: strings.Fields("edit serve login config"),
		flags: strings.Fields("--context --config --log-http-payload --verbose -v"),
		short: "odXH",
		urls:  map[string][]string{"api": nil},
	},
	"git": {
		verbs: strings.Fields("clone fetch push ls-remote"),
		urls:  map[string][]string{"clone": github, "fetch": github, "push": github, "ls-remote": github},
	},
}

// gitOptions are the options the broker carries for each git subcommand: none runs a program, names
// config, borrows from another repository or forces.
var gitOptions = map[string][]string{
	"clone":     {"--depth", "--branch", "-b", "--single-branch", "--no-tags", "--filter", "--origin", "-o", "--quiet", "-q", "--no-checkout", "-n"},
	"fetch":     {"--depth", "--deepen", "--unshallow", "--prune", "-p", "--tags", "-t", "--no-tags", "--quiet", "-q", "--filter"},
	"push":      {"--set-upstream", "-u", "--tags", "--dry-run", "-n", "--quiet", "-q"},
	"ls-remote": {"--heads", "--tags", "--refs", "--quiet", "-q", "--exit-code"},
}
