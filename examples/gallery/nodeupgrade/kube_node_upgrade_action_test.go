package main

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// cluster is a Kubernetes cluster and its node as the test's fake kubectl and
// ssh see them. It keeps the state the real ones would, so a step that does
// nothing, or a check that says done too soon, shows as a node in the wrong
// state.
type cluster struct {
	mu sync.Mutex
	// server is the API server the kubectl context points at, serverVersion
	// its version.
	server, serverVersion string
	node                  string
	machineID, hostID     string   // what the node reports, and what /etc/machine-id holds on the host at --host
	kubelet               string   // the version the RUNNING kubelet reports
	pkg                   string   // the installed kubelet package's version
	unschedulable         bool     // the node is cordoned
	pods                  []string // owner kind of each pod on the node; "" is a pod no controller owns
	notReady              int      // Ready queries that say False before it says True
	failApt, failRestart  int      // make this many of them fail
	failDrain             int
	log                   []string // each change and ssh command, in order
	kubectlCalls          [][]string
}

func newCluster() *cluster {
	return &cluster{
		server: "https://k8s.example.invalid:6443", serverVersion: "v1.30.4",
		node: "worker-3", machineID: "0123456789abcdef0123456789abcdef", hostID: "0123456789abcdef0123456789abcdef", kubelet: "v1.30.1", pkg: "1.30.1-1.1",
		pods: []string{"ReplicaSet", "StatefulSet", "DaemonSet", "Node"},
	}
}

func (c *cluster) did(what string) { c.log = append(c.log, what) }

func (c *cluster) count(what string) int {
	n := 0
	for _, l := range c.log {
		if l == what {
			n++
		}
	}
	return n
}

func (c *cluster) kube(argv []string) ([]byte, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kubectlCalls = append(c.kubectlCalls, argv)
	fail := func(msg string) ([]byte, []byte, error) {
		return nil, []byte(msg), errors.New("exit status 1")
	}
	ok := func(s string) ([]byte, []byte, error) { return []byte(s), nil, nil }
	args := argv[3:] // kubectl --context NAME ...
	switch args[0] {
	case "config":
		return ok(c.server)
	case "version":
		return ok(`{"serverVersion":{"gitVersion":"` + c.serverVersion + `"}}`)
	case "cordon":
		c.unschedulable = true
		c.did("cordon")
		return ok("node/" + args[1] + " cordoned")
	case "uncordon":
		c.unschedulable = false
		c.did("uncordon")
		return ok("")
	case "drain":
		c.did("drain")
		if c.failDrain > 0 {
			c.failDrain--
			return fail("error when evicting pods: Cannot evict pod as it would violate the pod's disruption budget.")
		}
		if slices.Contains(c.pods, "") {
			return fail("cannot delete Pods declare no controller (use --force to override)")
		}
		c.unschedulable = true
		c.pods = slices.DeleteFunc(c.pods, func(k string) bool { return k != "DaemonSet" && k != "Node" })
		return ok("node drained")
	case "get":
		if args[1] == "pods" {
			return ok(strings.Join(c.pods, "\n"))
		}
		if args[2] != c.node {
			return fail(`Error from server (NotFound): nodes "` + args[2] + `" not found`)
		}
		switch jsonpath := args[4]; {
		case strings.Contains(jsonpath, "unschedulable"):
			if c.unschedulable {
				return ok("true")
			}
			return ok("")
		case strings.Contains(jsonpath, "machineID"):
			return ok(c.machineID)
		case strings.Contains(jsonpath, "kubeletVersion"):
			return ok(c.kubelet)
		case strings.Contains(jsonpath, "Ready"):
			if c.notReady > 0 {
				c.notReady--
				return ok("False")
			}
			return ok("True")
		}
	}
	return fail("unexpected kubectl call: " + strings.Join(argv, " "))
}

func (c *cluster) ssh(command string) ([]byte, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	exit1 := func() ([]byte, []byte, error) { return nil, nil, &sshexec.ExitError{Command: command, Code: 1} }
	words := strings.Fields(command)
	last := strings.Trim(words[len(words)-1], "'") // the version is the last word
	switch {
	case strings.HasPrefix(command, "'true'"): // a command that does nothing, as the real one would
		return nil, nil, nil
	case strings.Contains(command, "/etc/machine-id"):
		return []byte(c.hostID + "\n"), nil, nil
	case strings.Contains(command, "dpkg-query"):
		if strings.HasPrefix(c.pkg, last+"-") {
			return nil, nil, nil
		}
		return exit1()
	case strings.Contains(command, "apt-get install"):
		c.did("install")
		if c.failApt > 0 {
			c.failApt--
			return exit1()
		}
		c.pkg = last + "-1.1"
		return nil, nil, nil
	case strings.Contains(command, "'restart' 'kubelet'"):
		c.did("restart")
		if c.failRestart > 0 {
			c.failRestart--
			return exit1()
		}
		c.kubelet = "v" + strings.SplitN(c.pkg, "-", 2)[0]
		c.notReady = 2
		return nil, nil, nil
	}
	return nil, []byte("unexpected command: " + command), &sshexec.ExitError{Command: command, Code: 127}
}

// upgrade is the action run against c, with the real steps and a fake kubectl and ssh.
func upgrade(t *testing.T, c *cluster) *processtest.Tool {
	t.Helper()
	oldK, oldSSH, oldPoll, oldWithin := kubectl, sshHost, readyPoll, readyWithin
	t.Cleanup(func() { kubectl, sshHost, readyPoll, readyWithin = oldK, oldSSH, oldPoll, oldWithin })
	kubectl = func() shell.Executor { return &shell.Fake{Func: c.kube} }
	sshHost = func(string, string) sshexec.Executor { return &sshexec.Fake{Func: c.ssh} }
	readyPoll, readyWithin = time.Millisecond, 5*time.Second
	return processtest.New(t, kubeNodeUpgrade()).Answer("confirm-upgrade", true)
}

var values = cli.Values{
	"node": "worker-3", "version": "1.30.2", "host": "worker-3.example.invalid",
	"context": "prod", "api-server": "https://k8s.example.invalid:6443",
}

func TestUpgradeRunsEveryStepInOrderAndASecondRunChangesNothing(t *testing.T) {
	c := newCluster()
	tool := upgrade(t, c)

	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("check-cluster skipped", "confirm-upgrade confirmed", "cordon applied", "drain applied",
		"upgrade-kubelet applied", "restart-kubelet applied", "wait-ready waiting", "wait-ready waited", "uncordon applied")
	if want := []string{"cordon", "drain", "install", "restart", "uncordon"}; !slices.Equal(c.log, want) {
		t.Errorf("changes were %v, want %v", c.log, want)
	}
	if c.kubelet != "v1.30.2" || c.unschedulable || !slices.Equal(c.pods, []string{"DaemonSet", "Node"}) {
		t.Errorf("node after the run: %+v", c)
	}

	// The gate asks again; nothing is done twice, and a finished upgrade is not
	// cordoned and uncordoned again.
	c.log = nil
	res = tool.Run(values)
	res.AssertOK()
	res.AssertSteps("check-cluster skipped", "confirm-upgrade confirmed", "cordon skipped", "drain skipped",
		"upgrade-kubelet skipped", "restart-kubelet skipped", "wait-ready skipped", "uncordon skipped")
	if len(c.log) != 0 {
		t.Errorf("a second run changed %v", c.log)
	}
}

// A failure leaves a node cordoned, and a resume, or a rerun, finishes what is
// left without draining again.
func TestUpgradeAFailureIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, failure := range []string{"install", "restart"} {
		for _, again := range []string{"resume", "rerun"} {
			t.Run(failure+"/"+again, func(t *testing.T) {
				c := newCluster()
				var failedStep string
				switch failure {
				case "install":
					c.failApt, failedStep = 1, "upgrade-kubelet"
				case "restart":
					c.failRestart, failedStep = 1, "restart-kubelet"
				}
				tool := upgrade(t, c)
				res := tool.Run(values)
				res.AssertFailed(failedStep, "exit status 1")
				if !c.unschedulable {
					t.Fatal("the node should still be cordoned after the failure")
				}
				if again == "resume" {
					res = tool.Resume(values)
				} else {
					res = tool.Run(values)
				}
				res.AssertOK()
				if c.count("drain") != 1 || c.count("cordon") != 1 || c.count("install") < 1 || c.count("uncordon") != 1 {
					t.Errorf("changes were %v", c.log)
				}
				if failure == "restart" && c.count("install") != 1 {
					t.Errorf("the package was installed %d times: the restart failed, the install is done", c.count("install"))
				}
				if c.kubelet != "v1.30.2" || c.unschedulable {
					t.Errorf("node after finishing: %+v", c)
				}
			})
		}
	}
}

// The checks come before the first change: a wrong cluster, a node that isn't
// there, another minor version and a kubelet newer than the API server change
// nothing.
func TestUpgradeGuardsRefuseBeforeAnyChange(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(c *cluster, v cli.Values)
		want string
	}{
		"wrong cluster":              {func(c *cluster, v cli.Values) { c.server = "https://k8s.other.invalid:6443" }, "wrong cluster"},
		"missing node":               {func(c *cluster, v cli.Values) { v["node"] = "worker-9" }, "not in the cluster"},
		"another minor":              {func(c *cluster, v cli.Values) { v["version"] = "1.31.0" }, "another minor version"},
		"newer than api":             {func(c *cluster, v cli.Values) { c.serverVersion = "v1.30.1" }, "newer than the API server"},
		"host is another machine":    {func(c *cluster, v cli.Values) { c.hostID = "ffffffffffffffffffffffffffffffff" }, "is not node worker-3"},
		"node reports no machine id": {func(c *cluster, v cli.Values) { c.machineID = "" }, "is not node worker-3"},
	} {
		t.Run(name, func(t *testing.T) {
			cl := newCluster()
			v := cli.Values{}
			for k, x := range values {
				v[k] = x
			}
			c.edit(cl, v)
			res := upgrade(t, cl).Run(v)
			res.AssertFailed("check-cluster", c.want)
			if len(cl.log) != 0 {
				t.Errorf("a refused run changed %v", cl.log)
			}
		})
	}
}

// The drain's step limit follows --drain-timeout, so a longer drain is not cut
// off by the runner, and the apt command can't stop to ask a question.
func TestUpgradeDrainLimitAndAptAreRight(t *testing.T) {
	for in, want := range map[string]time.Duration{"5m": 7 * time.Minute, "30m": 32 * time.Minute, "2h": 2*time.Hour + 2*time.Minute, "90s": 3*time.Minute + 30*time.Second} {
		if got := drainLimit(in); got != want {
			t.Errorf("drainLimit(%q) = %v, want %v", in, got, want)
		}
	}
	c := newCluster()
	var cmds []string
	tool := upgrade(t, c)
	sshHost = func(string, string) sshexec.Executor {
		return &sshexec.Fake{Func: func(cmd string) ([]byte, []byte, error) { cmds = append(cmds, cmd); return c.ssh(cmd) }}
	}
	tool.Run(values).AssertOK()
	apt := strings.Join(cmds, "\n")
	for _, want := range []string{"DEBIAN_FRONTEND=noninteractive apt-get install", "-o Dpkg::Options::=--force-confold"} {
		if !strings.Contains(apt, want) {
			t.Errorf("no ssh command has %q:\n%s", want, apt)
		}
	}
}

// A pod no controller owns stops the drain, as kubectl drain does, so the
// kubelet is not touched.
func TestUpgradeAPodNoControllerOwnsStopsTheDrain(t *testing.T) {
	c := newCluster()
	c.pods = append(c.pods, "")
	res := upgrade(t, c).Run(values)
	res.AssertFailed("drain", "no controller")
	if c.count("install") != 0 || c.count("restart") != 0 {
		t.Errorf("the kubelet was changed after a failed drain: %v", c.log)
	}
}

// The drain uses the eviction API: never --force or --disable-eviction.
func TestUpgradeDrainRespectsPodDisruptionBudgets(t *testing.T) {
	c := newCluster()
	c.failDrain = 1 // a PodDisruptionBudget refuses the eviction
	tool := upgrade(t, c)
	tool.Run(values).AssertFailed("drain", "disruption budget")
	var drain string
	for _, call := range c.kubectlCalls {
		if call[3] == "drain" {
			drain = strings.Join(call, " ")
		}
	}
	for _, bad := range []string{"--force", "--disable-eviction"} {
		if strings.Contains(drain, bad) {
			t.Errorf("the drain used %s: %s", bad, drain)
		}
	}
	if !strings.Contains(drain, "--ignore-daemonsets") || !strings.Contains(drain, "--timeout=5m") {
		t.Errorf("the drain was %s", drain)
	}
	tool.Resume(values).AssertOK()
}

func TestUpgradeDeclinedGateChangesNothing(t *testing.T) {
	c := newCluster()
	res := upgrade(t, c).Answer("confirm-upgrade", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if len(c.log) != 0 {
		t.Errorf("a declined gate changed %v", c.log)
	}
}

// Every kubectl call names the context, so a run never uses the current one.
func TestUpgradeEveryKubectlCallNamesTheContext(t *testing.T) {
	c := newCluster()
	upgrade(t, c).Run(values).AssertOK()
	if len(c.kubectlCalls) < 10 {
		t.Fatalf("only %d kubectl calls", len(c.kubectlCalls))
	}
	for _, call := range c.kubectlCalls {
		if call[0] != "kubectl" || call[1] != "--context" || call[2] != "prod" {
			t.Errorf("a kubectl call doesn't start with --context prod: %v", call)
		}
	}
}

// The commands on the node quote the version, which can't become another command.
func TestUpgradeRefusesValuesThatCouldBecomeCommands(t *testing.T) {
	for field, bad := range map[string][]string{
		"node":          {"worker;3", "Worker-3", "-x", "a b", "$(id)"},
		"version":       {"1.30", "1.30.2; rm -rf /", "v1.30.2", "1.30.2-1", "$(id)"},
		"context":       {"a b", "$(id)", "-x", "prod;id"},
		"api-server":    {"http://k8s.example.invalid", "https://a b", "https://k8s;id", "k8s.example.invalid"},
		"host":          {"w;id", "$(id)", "-oProxyCommand=x", "a b"},
		"user":          {"root; id", "Deploy", "$(id)"},
		"drain-timeout": {"5", "5m; id", "0m", "-5m", "5 m"},
	} {
		for _, v := range bad {
			c := newCluster()
			vals := cli.Values{}
			for k, x := range values {
				vals[k] = x
			}
			vals[field] = v
			if res := upgrade(t, c).Run(vals); res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(c.kubectlCalls) != 0 || len(c.log) != 0 {
				t.Errorf("%s %q ran something: %v %v", field, v, c.kubectlCalls, c.log)
			}
		}
	}
}

func TestCheckSkew(t *testing.T) {
	for _, c := range []struct {
		version, current, server, want string // want is "" for allowed
	}{
		{"1.30.2", "v1.30.1", "v1.30.4", ""},
		{"1.30.4", "v1.30.1", "v1.30.4", ""},
		{"1.30.2", "v1.30.2", "v1.30.2", ""},
		{"1.30.5", "v1.30.1", "v1.30.4", "newer than the API server"},
		{"1.31.0", "v1.30.1", "v1.31.2", "another minor version"},
		{"1.29.9", "v1.30.1", "v1.30.4", "another minor version"},
		{"1.30.2", "v1.30.1", "v1.30.4-eks-1", ""},
		{"1.30.5", "v1.30.1", "v1.30.4-eks-1", "newer than the API server"},
		{"1.30.2", "garbage", "v1.30.4", "can't compare"},
	} {
		err := checkSkew(c.version, c.current, c.server)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("checkSkew(%q, %q, %q) = %v, want %q", c.version, c.current, c.server, err, c.want)
		}
	}
}

// targets.json is what the README says it is: every setting is a parameter of
// the action, every target gives the required ones that don't change per node,
// prod confirms, and the Examples name targets that exist.
func TestTargetsFile(t *testing.T) {
	b, err := os.ReadFile("targets.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Targets map[string]struct {
			Confirm  bool              `json:"confirm"`
			Settings map[string]string `json:"settings"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	act := kubeNodeUpgrade()
	params := map[string]cli.Param{}
	for _, p := range act.Params {
		params[p.Name] = p
	}
	perRun := map[string]bool{"node": true, "version": true, "host": true} // given on the command line
	for name, target := range file.Targets {
		for k, v := range target.Settings {
			p, ok := params[k]
			if !ok {
				t.Errorf("target %s sets %q, which is not a parameter", name, k)
			} else if err := p.Validate(v); err != nil {
				t.Errorf("target %s: %v", name, err)
			}
		}
		for k, p := range params {
			if _, ok := target.Settings[k]; p.Required && !ok && !perRun[k] {
				t.Errorf("target %s doesn't set the required %q", name, k)
			}
		}
	}
	if !file.Targets["prod"].Confirm || file.Targets["staging"].Confirm {
		t.Error("prod must confirm, and staging need not")
	}
	for _, ex := range act.Examples {
		words := strings.Fields(ex.Args)
		for i, w := range words {
			if w == "--target" {
				if _, ok := file.Targets[words[i+1]]; !ok {
					t.Errorf("example %q names the target %q, which targets.json lacks", ex.Args, words[i+1])
				}
			}
		}
	}
}
