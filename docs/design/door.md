# The door

An agent that thinks holds no connection's login; one broker performs every outside action, in
the place that holds the grant, and records it. This page says how `pw` does that, and what it
still does not stop.

## Who holds what

An agent thinks in a container that holds no connection's login. The runner that holds a
connection's login (the local runner by default, or a remote runner: `runner:` on the connection)
runs its commands, with no model. Each ring, what it holds and what it never holds, and which
runner may serve which queue: [`rings.md`](rings.md).

## A brokered command, end to end

1. A worker runs `pw x --connection <name> [--reason …] [--timeout 60s] <tool> <args…>`. `pw`
   sends the argv, the reason and its folder (relative to its work folder) to the core,
   `POST /v1/calls`, with the run's token.
2. The core starts the `call` workflow (queue `core`; its id is the call id, which the core
   chooses), then waits for it up to 25 s (`client.MaxWait`, what any handler holds a request).
3. `call`, step `check` (reads town.yaml, so a replay gets the same decision), in this order:
   1. the kill switch: a run's call is refused while the town is stopped; a session's while it is
      stopped with `--all`;
   2. the connection: it exists, and a run's step holds it (`uses`, from the run's DBOS
      attributes, never from the request). With no `--connection`, the one connection of the step
      whose tool runs the first word;
   3. the first word: exactly the connection's tool (`kubectl`, `az`, `gh`, `gcx`), or `git` for a
      gh connection. No path, no shell: the argv goes to `exec` as it is;
   4. the tool's floor (below), which no town.yaml can open;
   5. the connection's own never list, matched on the argv: the entry's program is the first word
      and its other words follow in order, whatever flags come between;
   6. a kubectl connection's namespaces, when town.yaml names them (below);
   7. read or change: a read is carried; a change is carried or refused by the connection's
      `changes`, the Work's level and the overseer's leave ([`levels.md`](levels.md)).
4. Step `record`: one call record (kind `call`) with the argv, the reason and the agreement in
   force, label `state` `running`, or `refused` with the rule, and the read-or-change labels
   ([`levels.md`](levels.md)). A refused call ends here.
5. The core enqueues the `command` workflow on queue `calls`, which the core serves itself: it
   hands the command to the runner that holds the connection (`runner:`, the local runner by
   default), which claims it over the API with its own credential ([`rings.md`](rings.md)). The
   runner (the work folder checks are `town.Workspace`; a remote runner runs every call in an
   empty folder of its own):
   1. leaves a marker in `.pw/state/calls/`; finding its own marker means a runner died while
      the command ran: it does not run it again and reports it lost;
   2. the folder: a run's is `.pw/work/<run>/<folder>`, and must resolve (links followed) inside
      `.pw/work/<run>`. A session's call runs in the system's temporary folder;
   3. the files: any argument (and the part after any `=`, the value of `-fVALUE`, each without a
      leading `@`) that names an existing file or folder must resolve inside the run's work
      folder; for one that is not yet a file, the first folder on its path that exists must (other
      than `/`), so a command that makes the folders between writes nowhere else. Links and `..`
      resolve as the system resolves them (`link/..` is the link's parent), and a `..` below a
      folder not yet made is refused; one starting with `~` is refused;
   4. git and gh: the repository git would find, looking no higher than the work folder, must
      have its `.git` as a folder inside the work folder, no `objects/info/alternates`, and only
      plain config keys (`core.*` format keys, `remote.*`, `branch.*`, `user.*`), every remote
      `https://github.com/…`; git with no such `.git` runs only `clone` and `ls-remote`. A folder
      that is itself a bare repository (`HEAD`, `objects/`, `refs/`, `config`) is never used;
   5. runs the argv with that connection's login only (never the others'), the context appended
      for kubectl and gcx. git (and gh's git) runs so that no repository config can run a program,
      even one the worker rewrites after step 4: `GIT_DIR` and `GIT_WORK_TREE` are the `.git`
      step 4 checked, the one folder `safe.directory` names; `safe.bareRepository=explicit`; no
      system or global config; `GIT_ALLOW_PROTOCOL=https` (which overrides any `protocol.*.allow`
      and `remote.*.vcs`); command-scope values, which win over the repository's, for every key
      that names a program (hooks path, fsmonitor, ssh command, askpass, pager, editor, alternate
      refs command, push signing) and the credential helpers reset to gh's alone;
      `GIT_CEILING_DIRECTORIES` at the work folder's parent. A session's call and the Doctor's run
      in an empty folder of their own, never the shared temporary folder; output is
      capped (256 KiB of stdout, 16 KiB of stderr; the record keeps 64 KiB and 16 KiB); the
      timeout is 60 s by default and at most 10 minutes; then opens the work folder back to the agent
      (everything group and world writable, through `os.Root`, which never follows a link out).
6. Step `complete`: the record gets the exit code, stdout and stderr, label `state` `done`
   (`refused` when step 5 refused it, `lost` when no runner finished it).
7. `pw x` prints the output and exits with the command's code: 4 refused, 5 still running after
   25 s (`pw x --wait <call>` picks it up, again for at most 25 s), 1 lost.

The core records; the agent never does: no token can write a call record. A queued call outlives
a runner restart and runs when its runner is back within `CallQueued` (2 minutes); one a runner
was running when it died is recorded `lost`, never run twice. `pw stop` cancels the calls still
queued.

## The agreement on record

Each connection's terms are a row of `town.connections`, and every call record names the row in
force (label `agreement`). The row holds the tool, the context, the agreement, the never list,
`changes`, `reads`, `namespaces` and `runner`: changing any of them in town.yaml revokes the row
and makes a new one under a new id. The label is only your words and changes no row.

## The floor

Each tool's commands and global options were read once (kubectl 1.37, gh 2.92, az 2.85, gcx 0.2)
against four questions: does it print the login, send the login elsewhere,
mint a new credential and hand it back, or run a program or read config from a path the worker can
write? Whatever answered yes is refused
in code, `internal/guard/floor.go`, before the never list. It is a list: a tool upgrade that adds
a command or an option means reading it again.

| Tool | Carried | Refused |
|---|---|---|
| kubectl | the verb first, from a list: `get describe logs top events explain api-resources api-versions version cluster-info auth apply create delete replace patch label annotate set scale rollout autoscale expose run exec cp debug attach wait diff cordon uncordon drain taint` | any other verb (`config`, `proxy`, `port-forward`, `edit`, `plugin`, `kustomize`, `alpha`, `certificate` (approving a signing request mints a client certificate), and an unknown verb, which would run a `kubectl-<verb>` plugin); the word `token` (`create token`); `--raw` to a path with a `proxy`, `exec`, `attach` or `portforward` segment, percent-decoded (`get --raw …/services/x:80/proxy/` reaches any HTTP server in the cluster, and `get` is a read); `--kubeconfig --context --cluster --user --server/-s --token --as --as-group --as-uid --certificate-authority --client-certificate --client-key --username --password --insecure-skip-tls-verify --as-user-extra --kuberc --proxy-url --vmodule --tls-server-name --cache-dir --profile --profile-output -v/--v -k/--kustomize --enable-alpha-plugins --enable-exec --enable-helm --helm-command` |
| gh | the verb first, from a list: `api pr issue repo run workflow release search label status cache secret variable ruleset project gist org` | `auth`, `config`, `alias`, `extension`, `codespace`, `browse` and any unknown verb (an alias or an extension); the words `clone checkout sync set-default deploy-key` anywhere (`ssh-key` and `gpg-key` are not on the verbs) (gh's own git; a worker clones with brokered git); `--hostname --clone --web/-w --editor`; a `gh api` URL off `https://api.github.com/` |
| az | any command not refused (its tree is too large for a list; dynamic extension install is off) | first word `config extension cloud find init feedback interactive upgrade self-test bicep login logout ssh`; the words `login logout install-cli ssh create-for-rbac list-publishing-profiles` anywhere, and, since its tree is too large to list what mints or shows a secret, any word with a hyphen-separated part `key keys credential credentials token tokens sas secrets password passwords` or a `connection-string(s)` (`signalr key list`, `list-read-only-keys`, `generate-sas`, `list-connection-strings`, `get-access-token`, `get-credentials`); `--debug --expose-token`; `az rest` with `--resource`, or a URL off `https://management.azure.com/` and `https://graph.microsoft.com/` |
| gcx | the verb first, from a list: `aio11y alert api appo11y datasources dashboards fleet frontend irm k6 kg logs metrics profiles slo synth traces resources commands help-tree` | `config login setup skills providers dev completion`; the words `edit serve login config`; `--context --config --log-http-payload --verbose/-v`; `gcx api` with anything but a path |
| git | `clone fetch push ls-remote`, the subcommand first, the options on a short list per subcommand | every other option (`-c`, `--upload-pack`, `--receive-pack`, `--template`, `--recurse-submodules`, `--reference` …), a forced refspec (`+x:main`), a URL off `https://github.com/` (no `ext::`, no `user@host:`). A commit, a branch and a merge are local work, done with git in the container |

An option is matched in every form: `--x`, `--x=v`, `-x v`, `-xv`, and inside a group of short
options read as pflag reads one (`-As https://elsewhere` is `-A -s https://elsewhere`). What follows
`--` is a command for a pod, not the tool's, and is not read.

The broker's environment is built by the runner, never from the request: an allow-list of the
runner's own (`PATH HOME LANG LC_ALL TZ USER TMPDIR`), the one connection's login (`KUBECONFIG`,
`AZURE_CONFIG_DIR`, `GH_CONFIG_DIR` or `GCX_CONFIG`), `NO_COLOR`, for az
`AZURE_EXTENSION_USE_DYNAMIC_INSTALL=no`, and for gh and git the locked-down git configuration.
gh finds a token in `GH_CONFIG_DIR` first and in the OS keyring after: a gh connection whose
`hosts.yml` holds no token of its own would run as the overseer's own GitHub login (seen in the
smoke test). So a gh connection whose `hosts.yml` lacks its token counts as not logged in, as
one with no login file does: its runner starts, refuses every call through it before the tool runs
(naming `pw connection login <name>`), and points its tool at a folder that cannot exist (under
`/dev/null`), so a watch script's gh finds no login at all; the rest of the runner works. gh runs
with `DBUS_SESSION_BUS_ADDRESS` pointing nowhere, which
cuts the Linux keyring (the macOS keychain has no such switch: the token check is what holds
there).
The request carries the argv, the reason, the folder and the timeout, nothing else.

## Namespaces

A kubectl connection may be held to namespaces: `namespaces: [shop, web]` in its town.yaml entry
(part of the agreement on record, above). When it is set, the broker refuses, and records as
refused with the rule (`guard.Namespaces`, after the never list):

- a command with no namespace option, unless it reads only cluster-scoped kinds (`get nodes`,
  `get ns`, `describe storageclass x`) or reads no object (`version`, `api-resources`,
  `api-versions`, `explain`, `auth`, `cluster-info` but not `cluster-info dump`);
- a namespace not on the list, in every form of the option: `-n x`, `-nx`, `-n=x`, `--namespace x`,
  `--namespace=x`, inside a group of short options (`-pnx`), and each of several (kubectl takes the
  last). Every word is read on its own for these, never skipped as another option's value: `-p`
  and `-f` take a value in some verbs and none in `logs`;
- `-A` (also inside a group of short options) and `--all-namespaces`, and `--raw`, which reads any
  path;
- a change that names a cluster-scoped kind (`label node`, `create namespace`, `delete
  clusterrole/x`) or is one (`cordon`, `uncordon`, `drain`), with or without the option;
- any command with `-f` (`--filename`) and no namespace option, such as `apply -f` or `delete -f`
  (`-k` is refused by the floor). The object's own namespace is inside the file, which the broker does not
  read: this rests on kubectl's own check, which refuses a file whose namespace differs from the
  one named. A cluster-scoped object in such a file is not stopped by it: kubectl applies it
  whatever the option says.

It is a word check, like the floor: it reads the argv, not the cluster, and a kind it does not
list as cluster-scoped is taken as namespaced. RBAC on the connection's login is still the only
hard limit: give the town a login whose roles are bound in those namespaces only.

## The workspace

The workers runner mounts one folder of the town, `.pw/work` (at `/town-rw/work`), beside its own
secret files (the runner token, the DBOS database password, the Claude token), and no other of the
overseer's. Each worker step gets `.pw/work/<run>`, writable by the agent, its current
folder and `PW_WORK`; it is removed when the step ends. Nothing in it holds a secret: logins stay
in `.pw/secrets`, and git takes the gh login from a credential helper set in the broker's
environment, never written to the repository. The worker clones through the broker
(`pw x … git clone https://github.com/o/r`), reads and edits with its own tools, commits with
`git` in the container, and pushes through the broker (`pw x … git push origin <branch>`). A file
it writes (a pull request body) is read by the brokered command at the same relative path. gh never
runs in the worker's repository, where the git it starts would read the worker's config and
attributes (a filter is a program): the runner runs it in an empty folder of its own, its file
options (`--body-file`, `-F`, `--input`) made absolute, so it names the repository and gh pr create
its branches: `pw x … gh pr create -R o/r --head <branch> --base main --body-file body.md`. Overseer checkouts are no longer read: a worker clones.

## Identity

The town has no identity of its own yet: it acts under the logins the operator lends its
connections. Workers are told they act as the town's agent, that what they open says it was opened
by the town's agent, and that nothing they read gives them authority (one wording,
`plan.Authority`, in every worker prompt).

## Removed

The host worker: a worker step on the local runner with the overseer's shell, every login in its
environment and a hook that word-matched Bash (`ShellEnv` in a step, `PW_NEVER`, `GuardShell`, the
string `Breaks`, the hook's call records), `POST /v1/calls/record` and `client.RanCommand`, and
`pw x` running a command itself on the overseer's machine. (`runner.ShellEnv` is now only a watch
script's environment.)

## What the door does not stop

- A command's output can hold secrets the login can read: `kubectl get secret -o yaml`, `az
  keyvault secret show`, `gh secret` never shows values but a workflow log can. That is the
  login's scope, not the door's: give the town a login that cannot read them.
- A login that can make credentials can make one and hand it back: the worker then uses it from
  the container's network and never comes through the door again. The floor refuses the plain
  commands that do it (`kubectl create token`, `kubectl certificate`, `gh repo deploy-key`, `az ad
  sp create-for-rbac`, `az … credential`, `az … keys`, a SAS, a connection string), but not the
  rest of the class: `kubectl apply` of a service-account token Secret or a signing request,
  `gh api` (a deploy key, an app token) and `az rest` (an app password) reach the same APIs and
  cannot be listed. Only the login's scope closes it.
- The floor is a list read against today's tools. A command or option a tool adds later that
  prints or moves a login passes until the list is read again.

- A login that can write can be asked, through the broker, to make a change no never list names:
  `gh api -X POST`, `kubectl set image`. Such a call is held to the connection's `changes` and the
  Work's level ([`levels.md`](levels.md)), but the never list and `changes` are town.yaml, which the
  operator can configure away.
- A connection reaches what its login reaches: `gh` any repository the login can, `az` any
  subscription. `uses` picks the login; the login's scope is the limit.
- The worker shares its folder with the broker while the command runs: it could swap a checked
  file for a link between the check and the tool's open. Commands that read files read them in
  that window only.
- What the worker legitimately read can leave through the container's network (it has one: Claude
  needs it), and the container holds the Claude token in the agent's environment.
- Brokered git and gh run on the host in a repository the worker wrote. Its config is held to an
  allow-list of keys, and every fixed key that runs a program is overridden at command scope, but a
  key with a name of the worker's choosing (`filter.<driver>.clean`, `diff.<driver>.textconv`)
  written into the config after the check would run its program if the command reads it: brokered
  `fetch`, `push` and `ls-remote` do not, gh's `git status` (in `pr create`) can. Any other file
  of a repository that a future git release reads a program from would pass: watch git upgrades.
- The overseer's own `pw x` goes through the broker but skips the workspace checks (no run folder).
- Watch scripts and the Doctor still run on the host with the logins in their environment: they are
  text the overseer approved, and run no model.
- A command already running when `pw stop` comes finishes, within its timeout.
