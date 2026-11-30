# nodeupgrade: upgrade a worker node's kubelet within its minor version

`nodeupgrade kube node upgrade` cordons a node, drains it, upgrades its kubelet package, restarts the
kubelet, waits until the node is Ready on the new version and uncordons it. One node per run: the next
node is another run, started when you have looked at this one.

```sh
nodeupgrade --target staging kube node upgrade --node staging-worker-1 --host staging-worker-1.example.invalid --version 1.30.2 --dry-run
nodeupgrade --target prod kube node upgrade --node prod-worker-3 --host prod-worker-3.example.invalid --version 1.30.2
```

The diagram and the steps are in [DOCS.md](DOCS.md); the two targets, which hold the kubectl context and
the API server of each cluster, are in [targets.json](targets.json) (`.invalid` hosts, nothing real).
Every kubectl call names the context, so a run never uses whichever one is current.

## What each step reads

| Step | Done when | What it can't see |
|---|---|---|
| `check-cluster` | (only checks) the context's API server is the one the target names, the node is in it, the new version has the node's minor version, is not older than the node's kubelet (a downgrade is another process) and is not newer than the API server, and `--host` is the node: `/etc/machine-id` read over ssh on `--host` is the machine id the node reports | that the cluster behind a correct URL is the one you meant; a node pool the cloud provider upgrades for you |
| `confirm-upgrade` | a person says yes (asked on every run, in every environment) | |
| `mark-node` | the node carries the annotation `zoidberg-cordoned`, or it is already cordoned (then the cordon is someone else's and is left alone), or it already reports the new kubelet | that an annotation you removed by hand meant to say the cordon is no longer ours |
| `cordon` | the node is unschedulable, or it already reports the new kubelet (an upgrade that is finished is not cordoned again) | |
| `drain` | cordoned, and only DaemonSet and static pods run on it (one line per pod, name then owner kind: a pod with no owner has no kind, wherever it is in the list) | pods that appear after the check; what a pod's data needs: `--delete-emptydir-data` discards emptyDir volumes |
| `upgrade-kubelet` | the installed package is `kubelet=<version>-*` | that the running kubelet is the new one: that is the next step |
| `restart-kubelet` | the node REPORTS the new version: the running kubelet, not the file on disk | |
| `wait-ready` | the node is Ready and reports the new version; it waits up to 10 minutes | whether the workloads that come back are healthy |
| `uncordon` | the node is schedulable, or it doesn't carry the annotation (the cordon wasn't ours) | |
| `unmark-node` | the node doesn't carry the annotation | |

- **Package and restart are two steps** with their own checks: if the install succeeds and the restart
  fails, a rerun or `--resume` restarts without installing again, and the package check alone would say
  the node is done.
- **The ssh user needs passwordless sudo** (`sudo -n`) for apt-get and systemctl. apt runs with
  `DEBIAN_FRONTEND=noninteractive` and `--force-confold`: nobody is there to answer a question about a
  changed config file, so the node keeps its own. The drain step's time limit is `--drain-timeout`
  plus two minutes.
- **The drain uses the eviction API**, never `--force` or `--disable-eviction`: a PodDisruptionBudget
  holds the drain (it times out and the run fails, which is right: look at why, then `--resume`), and
  a pod no controller owns stops it too.
- **Scope: a patch upgrade of a kubelet installed from the Kubernetes apt packages.** The version must
  have the node's minor version: a minor upgrade needs `kubeadm upgrade node` and the package repository
  of the next minor (pkgs.k8s.io has one per minor), so `check-cluster` refuses it, and the control
  plane is upgraded by hand before any of this. The kubelet package is held on kubeadm nodes: the install
  allows the change and leaves the hold in place.
- **The cordon is told apart by an annotation**, `zoidberg-cordoned` (a key without a prefix is for you to
  name: change `cordonMark`). A node an operator cordoned for another reason has none, so the run goes on
  with the upgrade and leaves the node cordoned at the end, as it found it. Our own cordon survives a
  failure, a `--resume` and a rerun because the annotation is on the node. The tests answer for
  `kubectl annotate` and the jsonpath of the key in the shape the simulator gives; no real cluster was involved.
- The checks parse kubectl's `jsonpath` output; the tests answer in that shape, and no real cluster was
  involved. Run `--dry-run` against staging first: it runs only the checks.

## Copy it into your tool

1. Copy `kube_node_upgrade_action.go` and `kube_node_upgrade_action_test.go` into your tool's folder.
2. In your tool's folder run `zoidberg new kube node upgrade`: it registers the action file that is
   already there in `registry.go`.
3. Merge the targets of `targets.json` into your targets file, with your contexts and API servers, and
   keep `"confirm": true` on prod.
4. `go mod tidy && go run . docs > DOCS.md && go test ./... && go run . lint`: the docs first, because your
   tool's own `TestDocs` holds `DOCS.md` to the steps. `targets_test.go` stays here: it holds this
   folder's `targets.json` to the action, and your targets file is yours.

Change the package commands if your nodes aren't Debian or Ubuntu (`dnf`, `yum versionlock`), and
`kubectl` or `sshHost` if you reach the cluster or nodes another way. The tests run the action's own
steps against a simulated cluster, so they keep working after you change it, and they fail if a step's
check or apply is made to do nothing.
