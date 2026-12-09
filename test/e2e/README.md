# End-to-end tests

The Go tests (`make check`, with `PW_TEST_DATABASE_URL` set so the database tests run) cover the
workflows with a fake Claude. What needs a real town is tried by hand against the kind sample:

```
sh test/e2e/sample/up.sh                     # a kind cluster with a small shop in it
export KUBECONFIG=~/.kube/pw-sample.yaml     # its own kubeconfig; your default one is not touched
mkdir -p ~/pw-towns/test && cd ~/pw-towns/test
pw init --name test
pw secret claude                             # at a terminal
pw connection add kube --context kind-pw-sample
pw up
pw connection check
pw x kubectl get pods -A
pw ask "How many pods are running, by namespace?"   # then: pw show <the id it prints>
pw define <repo>/test/e2e/watches/crashloops.py   # then: pw reply <the item it prints> approve
sh test/e2e/sample/break.sh frontend-oom     # a Work starts within about two minutes
```

`uidcheck.sh` checks, in the town image, that a worker and a watch script cannot read the town's
secrets or each other's environment.
