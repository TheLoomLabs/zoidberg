package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// zoidberg:action kube node upgrade

// kubectl runs commands on this machine, where kubectl and its kubeconfig
// are. The real one by default; a test replaces it with a fake and restores
// it with t.Cleanup, so the test runs this action's own steps.
var kubectl = func() shell.Executor { return shell.Exec{} }

// sshHost makes the executor for the node, to upgrade and restart its kubelet.
var sshHost = func(host, user string) sshexec.Executor {
	return &sshexec.Client{Addr: host, User: user}
}

// How often, and for how long, the process waits for the node to be Ready on
// the new version. A test sets them small.
var (
	readyPoll   = 10 * time.Second
	readyWithin = 10 * time.Minute
)

// kubeNodeUpgrade upgrades the kubelet of one node, within its minor version.
func kubeNodeUpgrade() cli.Action {
	return cli.Action{
		Name:  "upgrade",
		Short: "Cordon a worker node, drain it, upgrade its kubelet within the minor version, and bring it back",
		Params: []cli.Param{
			{Name: "node", Usage: "the node's name, as kubectl get nodes shows it", Required: true, Validate: checkNode},
			{Name: "version", Usage: "the kubelet version to install, such as 1.30.2: the same minor version as the node has now, and not newer than the API server", Required: true, Validate: checkVersion},
			{Name: "context", Usage: "the kubectl context of the cluster; from the target", Required: true, Validate: checkContext},
			{Name: "api-server", Usage: "the API server URL the context must point at, such as https://k8s.example.invalid:6443; from the target: it stops a run against the wrong cluster", Required: true, Validate: checkServer},
			{Name: "host", Usage: "the node's address for ssh, a name or address with an optional :port (this node, so not from the target)", Required: true, Validate: checkHost},
			{Name: "user", Usage: "the ssh user, which can run sudo -n apt-get and systemctl without a password", Default: "deploy", Validate: checkUser},
			{Name: "drain-timeout", Usage: "how long the drain may take, such as 5m", Default: "5m", Validate: checkTimeout},
		},
		Examples: []cli.Example{
			{Args: "--target staging --node staging-worker-1 --host staging-worker-1.example.invalid --version 1.30.2 --dry-run", Text: "See what would change on a staging node"},
			{Args: "--target prod --node prod-worker-3 --host prod-worker-3.example.invalid --version 1.30.2", Text: "Upgrade one prod node; the next node is another run"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			node, version := v["node"], v["version"]
			k := &kubeCtl{exec: kubectl(), context: v["context"]}
			host := sshHost(v["host"], v["user"])
			reported := "v" + version // what a node's running kubelet reports
			return []engine.Step{
				&nodeStep{
					name: "check-cluster",
					doc: "check: the context's API server is " + v["api-server"] + ", the node exists there, the new version is the node's minor and not newer than the API server, and --host is the node (its /etc/machine-id is the one the node reports)\n" +
						"apply: none, the run fails when a check is wrong",
					check: func(ctx context.Context) (bool, error) {
						if err := k.guard(ctx, node, version, v["api-server"]); err != nil {
							return false, err
						}
						return true, k.sameMachine(ctx, node, v["host"], host)
					},
				},
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-upgrade",
					Summary:  fmt.Sprintf("Drain node %s of the cluster at %s, upgrade its kubelet to %s and put it back.\nThe pods on it are evicted, so their PodDisruptionBudgets are respected.", node, v["api-server"], version),
				},
				// Whether this run cordons the node is written on the node, so a
				// resume or a rerun still knows, and an operator's own cordon is
				// never undone: the node is ours only if it carries the mark.
				engine.Purpose(&nodeStep{
					name: "mark-node",
					doc: "check: the node carries the annotation " + cordonMark + ", or it is already cordoned (an operator's cordon, which this process leaves alone), or it already reports kubelet " + reported + "\n" +
						"apply: kubectl annotate node " + node + " " + cordonMark + "=true",
					check: func(ctx context.Context) (bool, error) {
						if done, err := k.reports(ctx, node, reported); done || err != nil {
							return done, err
						}
						if done, err := k.unschedulable(ctx, node); done || err != nil {
							return done, err
						}
						return k.marked(ctx, node)
					},
					apply: func(ctx context.Context) error {
						_, err := k.out(ctx, "annotate", "node", node, cordonMark+"=true", "--overwrite")
						return err
					},
				}, "a cordon that is this process's own is told from an operator's, so only ours is undone"),
				engine.Purpose(&nodeStep{
					name: "cordon",
					doc: "check: kubectl get node " + node + ", spec.unschedulable is true, or the node already reports kubelet " + reported + " (the upgrade is done, and uncordon puts it back)\n" +
						"apply: kubectl cordon " + node,
					check: func(ctx context.Context) (bool, error) {
						if done, err := k.reports(ctx, node, reported); done || err != nil {
							return done, err
						}
						return k.unschedulable(ctx, node)
					},
					apply: func(ctx context.Context) error { _, err := k.out(ctx, "cordon", node); return err },
				}, "no new pods are placed on the node while it is upgraded"),
				engine.Limit(engine.Purpose(&nodeStep{
					name: "drain",
					doc: "check: the node is cordoned and only DaemonSet and static pods run on it, or it already reports kubelet " + reported + "\n" +
						"apply: kubectl drain " + node + " --ignore-daemonsets --delete-emptydir-data --timeout=" + v["drain-timeout"] + "\n" +
						"never --force or --disable-eviction: a pod's PodDisruptionBudget holds, and a pod no controller owns stops the drain",
					check: func(ctx context.Context) (bool, error) {
						if done, err := k.reports(ctx, node, reported); done || err != nil {
							return done, err
						}
						return k.drained(ctx, node)
					},
					apply: func(ctx context.Context) error {
						_, err := k.out(ctx, "drain", node, "--ignore-daemonsets", "--delete-emptydir-data", "--timeout="+v["drain-timeout"])
						return err
					},
				}, "the pods leave through the eviction API, which respects PodDisruptionBudgets"), engine.Limits{Timeout: drainLimit(v["drain-timeout"])}),
				engine.Limit(engine.Purpose(&sshexec.Step{
					StepName: "upgrade-kubelet",
					// Done when the installed package is this version.
					CheckCommand: sshexec.Quote("sh", "-c", `dpkg-query -W -f='${Version}' kubelet | grep -q "^$1-"`, "sh", version),
					// kubelet is held on kubeadm nodes, so the hold is allowed to
					// change for this install and stays in place. No question can be
					// answered on the node, so dpkg keeps its own config files.
					ApplyCommand: sshexec.Quote("sudo", "-n", "sh", "-c",
						`apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y --allow-change-held-packages -o Dpkg::Options::=--force-confold "kubelet=$1-*"`, "sh", version),
					Exec: host,
				}, "the new kubelet package is installed, but the old one is still running"), engine.Limits{Timeout: 10 * time.Minute}),
				// A second step, not part of the first: if the package installs and
				// the restart fails, the check of upgrade-kubelet passes next time,
				// and only this step's check, what the RUNNING kubelet reports to the
				// API server, sees that the old one is still running.
				engine.Limit(engine.Purpose(&nodeStep{
					name:  "restart-kubelet",
					doc:   "check: the node reports kubelet " + reported + "\napply: sudo systemctl restart kubelet, on " + v["host"],
					check: func(ctx context.Context) (bool, error) { return k.reports(ctx, node, reported) },
					apply: func(ctx context.Context) error {
						_, _, err := host.Run(ctx, sshexec.Quote("sudo", "-n", "systemctl", "restart", "kubelet"))
						return err
					},
				}, "the new kubelet is the one running"), engine.Limits{Timeout: 2 * time.Minute}),
				engine.Limit(engine.Purpose(&nodeStep{
					name:  "wait-ready",
					doc:   "check: the node is Ready and reports kubelet " + reported + "\napply: none, the run waits for it",
					check: func(ctx context.Context) (bool, error) { return k.ready(ctx, node, reported) },
				}, "the node is back in service before pods are placed on it again"), engine.Limits{Poll: readyPoll, Within: readyWithin}),
				engine.Purpose(&nodeStep{
					name: "uncordon",
					doc: "check: kubectl get node " + node + ", spec.unschedulable is not true, or the node doesn't carry the annotation " + cordonMark + " (it was cordoned by someone else, and stays so)\n" +
						"apply: kubectl uncordon " + node,
					check: func(ctx context.Context) (bool, error) {
						u, err := k.unschedulable(ctx, node)
						if !u || err != nil {
							return !u, err
						}
						m, err := k.marked(ctx, node)
						return !m, err
					},
					apply: func(ctx context.Context) error { _, err := k.out(ctx, "uncordon", node); return err },
				}, "pods may be placed on the node again"),
				&nodeStep{
					name: "unmark-node",
					doc:  "check: the node doesn't carry the annotation " + cordonMark + "\napply: kubectl annotate node " + node + " " + cordonMark + "-",
					check: func(ctx context.Context) (bool, error) {
						m, err := k.marked(ctx, node)
						return !m, err
					},
					apply: func(ctx context.Context) error {
						_, err := k.out(ctx, "annotate", "node", node, cordonMark+"-")
						return err
					},
				},
			}, nil
		},
	}
}

// drainLimit is how long the drain step may run: the drain's own timeout and
// a margin for kubectl, so the step ends with kubectl's message, not the
// runner's.
func drainLimit(timeout string) time.Duration {
	d, err := time.ParseDuration(timeout)
	if err != nil {
		d = 5 * time.Minute // not reached: the parameter is validated
	}
	return d + 2*time.Minute
}

// nodeStep is a step of functions, so its check can read kubectl's answers
// and tell "not done" from "couldn't tell". A step with no apply only checks.
type nodeStep struct {
	name  string
	doc   string
	check func(ctx context.Context) (bool, error)
	apply func(ctx context.Context) error
}

func (s *nodeStep) Name() string { return s.name }

func (s *nodeStep) Check(ctx context.Context, _ *engine.Env) (bool, error) { return s.check(ctx) }

func (s *nodeStep) Apply(ctx context.Context, _ *engine.Env) error {
	if s.apply == nil {
		return errors.New(s.name + " only checks") // not reached: its check fails or waits instead
	}
	return s.apply(ctx)
}

// Doc says what the step checks and does, for docs.
func (s *nodeStep) Doc() string { return s.doc }

// kubeCtl runs kubectl against one context: every call names it, so a run
// can never use whatever context is current.
type kubeCtl struct {
	exec    shell.Executor
	context string
}

// out runs kubectl with args and returns what it prints. A kubectl that
// fails is an error, never "not done".
func (k *kubeCtl) out(ctx context.Context, args ...string) (string, error) {
	stdout, stderr, err := k.exec.Run(ctx, "kubectl", append([]string{"--context", k.context}, args...)...)
	if err != nil {
		return "", fmt.Errorf("kubectl %s: %w: %s", args[0], err, strings.TrimSpace(string(stderr)))
	}
	return strings.TrimSpace(string(stdout)), nil
}

// cordonMark is the annotation on a node this process cordoned. It has no
// prefix: a key without one is for you to name, so change it to yours.
const cordonMark = "zoidberg-cordoned"

// marked says whether the node carries the annotation.
func (k *kubeCtl) marked(ctx context.Context, node string) (bool, error) {
	out, err := k.out(ctx, "get", "node", node, "-o", "jsonpath={.metadata.annotations."+cordonMark+"}")
	return out == "true", err
}

func (k *kubeCtl) unschedulable(ctx context.Context, node string) (bool, error) {
	out, err := k.out(ctx, "get", "node", node, "-o", "jsonpath={.spec.unschedulable}")
	return out == "true", err
}

// reports says whether the node's running kubelet reports this version.
func (k *kubeCtl) reports(ctx context.Context, node, version string) (bool, error) {
	out, err := k.out(ctx, "get", "node", node, "-o", "jsonpath={.status.nodeInfo.kubeletVersion}")
	return out == version, err
}

// ready says whether the node is Ready on this version.
func (k *kubeCtl) ready(ctx context.Context, node, version string) (bool, error) {
	if ok, err := k.reports(ctx, node, version); !ok || err != nil {
		return false, err
	}
	out, err := k.out(ctx, "get", "node", node, "-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`)
	return out == "True", err
}

// drained says whether the node is cordoned and only pods that stay on a
// drained node run on it: DaemonSet pods and static (mirror) pods, which have
// a Node as their owner. A pod no controller owns blocks it, as it blocks
// kubectl drain.
func (k *kubeCtl) drained(ctx context.Context, node string) (bool, error) {
	if u, err := k.unschedulable(ctx, node); !u || err != nil {
		return false, err
	}
	out, err := k.out(ctx, "get", "pods", "--all-namespaces",
		"--field-selector", "spec.nodeName="+node+",status.phase!=Succeeded,status.phase!=Failed",
		"-o", `jsonpath={range .items[*]}{.metadata.name}{" "}{.metadata.ownerReferences[0].kind}{"\n"}{end}`)
	if err != nil || out == "" {
		return out == "", err
	}
	// One line per pod: its name, then its owner's kind. A pod no controller
	// owns has the name only. The name is always there, so no line is blank and
	// none is trimmed away, wherever the pod is in the list.
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || (fields[1] != "DaemonSet" && fields[1] != "Node") {
			return false, nil
		}
	}
	return true, nil
}

// sameMachine refuses a --host that is not the node: the machine id the node
// reports to the API server must be /etc/machine-id on the host that will get
// the package and the restart. A typo in --host would otherwise upgrade a
// kubelet that was never drained.
func (k *kubeCtl) sameMachine(ctx context.Context, node, address string, host sshexec.Executor) error {
	reported, err := k.out(ctx, "get", "node", node, "-o", "jsonpath={.status.nodeInfo.machineID}")
	if err != nil {
		return err
	}
	stdout, _, err := host.Run(ctx, sshexec.Quote("cat", "/etc/machine-id"))
	if err != nil {
		return fmt.Errorf("couldn't read /etc/machine-id on %s: %w", address, err)
	}
	if got := strings.TrimSpace(string(stdout)); reported == "" || got != reported {
		return fmt.Errorf("%s is not node %s: its machine id is %q and the node reports %q, so nothing was changed", address, node, got, reported)
	}
	return nil
}

// guard refuses a run that is against the wrong cluster, a node that isn't
// there, a kubelet of another minor version than the node has (that needs
// kubeadm and another package repository: do it by hand), or a kubelet newer
// than the API server (Kubernetes allows the kubelet to be older, never newer).
func (k *kubeCtl) guard(ctx context.Context, node, version, apiServer string) error {
	server, err := k.out(ctx, "config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}")
	if err != nil {
		return err
	}
	if server != apiServer {
		return fmt.Errorf("the kubectl context %q points at %q, not at %q: this is the wrong cluster, so nothing was changed", k.context, server, apiServer)
	}
	current, err := k.out(ctx, "get", "node", node, "-o", "jsonpath={.status.nodeInfo.kubeletVersion}")
	if err != nil {
		return fmt.Errorf("node %q is not in the cluster at %s: %w", node, apiServer, err)
	}
	raw, err := k.out(ctx, "version", "-o", "json")
	if err != nil {
		return err
	}
	var v struct {
		Server struct {
			GitVersion string `json:"gitVersion"`
		} `json:"serverVersion"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil || v.Server.GitVersion == "" {
		return fmt.Errorf("couldn't read the API server's version from kubectl version: %v", err)
	}
	return checkSkew(version, current, v.Server.GitVersion)
}

// checkSkew compares the version to install with the node's current kubelet
// and the API server's version, as kubectl reports them (v1.30.2, maybe with a
// suffix such as -eks-1).
func checkSkew(version, current, server string) error {
	want, ok1 := parseVersion(version)
	have, ok2 := parseVersion(current)
	api, ok3 := parseVersion(server)
	if !ok1 || !ok2 || !ok3 {
		return fmt.Errorf("can't compare versions %q, %q and %q", version, current, server)
	}
	switch {
	case want[0] == have[0] && want[1] == have[1] && want[2] < have[2]:
		return fmt.Errorf("the node's kubelet is %s, newer than %s: this process upgrades; a downgrade is a different process", current, version)
	case want[0] != have[0] || want[1] != have[1]:
		return fmt.Errorf("the node's kubelet is %s and %s is another minor version: this process upgrades within a minor version; a minor upgrade needs kubeadm and the next minor's package repository, and is done by hand", current, version)
	case want[0] > api[0] || (want[0] == api[0] && (want[1] > api[1] || (want[1] == api[1] && want[2] > api[2]))):
		return fmt.Errorf("kubelet %s would be newer than the API server %s, which Kubernetes doesn't allow", version, server)
	}
	return nil
}

var versionRE = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

// parseVersion reads the numbers of 1.30.2 or v1.30.2-eks-1.
func parseVersion(s string) ([3]int, bool) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

var (
	nodeRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	versionOK = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}$`)
	contextRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@:/-]{0,127}$`)
	serverRE  = regexp.MustCompile(`^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	hostRE    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	userRE    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	timeoutRE = regexp.MustCompile(`^[1-9][0-9]{0,3}[smh]$`)
)

func checkNode(s string) error {
	if !nodeRE.MatchString(s) {
		return fmt.Errorf("%q is not a node name (lower-case letters, digits, - and .)", s)
	}
	return nil
}

func checkVersion(s string) error {
	if !versionOK.MatchString(s) {
		return fmt.Errorf("%q is not a version such as 1.30.2", s)
	}
	return nil
}

func checkContext(s string) error {
	if !contextRE.MatchString(s) {
		return fmt.Errorf("%q is not a kubectl context name", s)
	}
	return nil
}

func checkServer(s string) error {
	if !serverRE.MatchString(s) {
		return fmt.Errorf("%q is not an API server URL such as https://k8s.example.invalid:6443", s)
	}
	return nil
}

func checkHost(s string) error {
	if len(s) > 261 || !hostRE.MatchString(s) {
		return fmt.Errorf("%q is not a host name or address, with an optional :port", s)
	}
	return nil
}

func checkUser(s string) error {
	if !userRE.MatchString(s) {
		return fmt.Errorf("%q is not a user name", s)
	}
	return nil
}

func checkTimeout(s string) error {
	if !timeoutRE.MatchString(s) {
		return fmt.Errorf("%q is not a duration such as 5m", s)
	}
	return nil
}
