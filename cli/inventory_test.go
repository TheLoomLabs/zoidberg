package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// invTool is the action s r ship with the parameters host (a target's address),
// token (a secret reference) and port, which doesn't decide which run it is.
// Its step records the values each target ran with.
type invTool struct {
	mu    sync.Mutex
	ran   map[string]Values // by target
	apply func(ctx context.Context, target string) error
}

func newInvTool() *invTool { return &invTool{ran: map[string]Values{}} }

type invStep struct {
	t *invTool
	v Values
}

func (invStep) Name() string                                     { return "work" }
func (invStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (s invStep) Apply(ctx context.Context, env *engine.Env) error {
	s.t.mu.Lock()
	s.t.ran[env.Target()] = s.v
	apply := s.t.apply
	s.t.mu.Unlock()
	if apply != nil {
		return apply(ctx, env.Target())
	}
	return nil
}

func (it *invTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "ship",
		Params: []Param{{Name: "host"}, {Name: "token"}, {Name: "port", SameRun: true}},
		Build: func(v Values) ([]engine.Step, error) {
			return []engine.Step{invStep{it, v}}, nil
		},
	}}}}}}
}

func (it *invTool) count() int { it.mu.Lock(); defer it.mu.Unlock(); return len(it.ran) }
func (it *invTool) values(target string) Values {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.ran[target]
}

// inventoryDir makes a targets file with the inventory hosts, whose command is
// the script hosts.sh printing the file inv.json beside it, and returns the
// file's path. cfgFmt is the file's JSON with %s where the hosts inventory's
// settings go.
func inventoryDir(t *testing.T, targets, inventory, inv string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("inv.json", inv, 0o600)
	write("hosts.sh", "#!/bin/sh\ntouch asked\ncat inv.json\n", 0o700)
	write("targets.json", fmt.Sprintf(`{"inventories": {"hosts": %s}, "targets": %s}`, inventory, targets), 0o600)
	return filepath.Join(dir, "targets.json")
}

func setInventory(t *testing.T, cfg, inv string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), "inv.json"), []byte(inv), 0o600); err != nil {
		t.Fatal(err)
	}
}

func asked(cfg string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(cfg), "asked"))
	return err == nil
}

func invRun(t *testing.T, it *invTool, cfg, state string, args ...string) (string, string, error) {
	t.Helper()
	as(t, "alice")
	return execute(t.Context(), state, it.systems(), strings.NewReader(""), append([]string{"--config", cfg, "s", "r", "ship"}, args...)...)
}

const (
	hostsCmd  = `{"output_settings": ["host", "port"], "command": ["./hosts.sh"], "defaults": {"secrets": {"token": "env:TOKEN_{TARGET}"}, "settings": {"port": "22"}}}`
	threeWeb  = `{"targets": {"web-1": {"settings": {"host": "10.0.0.1"}}, "web-2": {"settings": {"host": "10.0.0.2"}}, "web-3": {"settings": {"host": "10.0.0.3"}}}}`
	fileLocal = `{"ops-box": {"settings": {"host": "10.9.9.9"}}}`
)

// Targets an inventory lists are targets: a fleet runs on them, each with the
// settings it printed and the file's defaults, and the secret reference built
// from its name.
func TestInventoryTargetsRunLikeTheFilesOwn(t *testing.T) {
	cfg := inventoryDir(t, fileLocal, hostsCmd, threeWeb)
	it := newInvTool()
	out, errOut, err := invRun(t, it, cfg, t.TempDir(), "--targets", "web-*", "--concurrency", "2")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if v := it.values("web-2"); v["host"] != "10.0.0.2" || v["token"] != "env:TOKEN_WEB_2" || v["port"] != "22" {
		t.Errorf("web-2 ran with %v", v)
	}
	if it.count() != 3 || !strings.Contains(out, "3 of 3 targets succeeded") {
		t.Errorf("ran %d\n%s", it.count(), out)
	}
	// One target by name, and a mix of the file's and the inventory's.
	it = newInvTool()
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-3"); err != nil || it.values("web-3")["host"] != "10.0.0.3" {
		t.Errorf("--target web-3: %v %v", err, it.ran)
	}
	it = newInvTool()
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--targets", "ops-box,web-1"); err != nil || it.count() != 2 {
		t.Errorf("--targets ops-box,web-1: %v %v", err, it.ran)
	}
}

// What a run is allowed comes from the file's defaults, not from the output.
func TestInventoryTargetsKeepTheFilesPolicy(t *testing.T) {
	people(t, teamPeople)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	inv := `{"output_settings": ["host", "port"], "command": ["./hosts.sh"], "defaults": {"require_reason": true, "rules": {"run": [{"actions": ["s r"], "users": ["bob"]}]}}}`
	cfg := inventoryDir(t, `{}`, inv, threeWeb)
	it := newInvTool()
	out, _, err := invRun(t, it, cfg, t.TempDir(), "--targets", "web-*", "--reason", "CHG-1 go")
	if ExitCode(err) != ExitNotAllowed || it.count() != 0 {
		t.Errorf("alice may not run: exit %d (%v), ran %v\n%s", ExitCode(err), err, it.ran, out)
	}
	inv = `{"output_settings": ["host", "port"], "command": ["./hosts.sh"], "defaults": {"require_reason": true}}`
	cfg = inventoryDir(t, `{}`, inv, threeWeb)
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-1"); ExitCode(err) != ExitUsage {
		t.Errorf("no reason: exit %d (%v)", ExitCode(err), err)
	}
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-1", "--reason", "CHG-2 x"); err != nil {
		t.Errorf("with a reason: %v", err)
	}
}

// The command runs only when a run needs a target the file doesn't have.
func TestInventoryRunsOnlyWhenNeeded(t *testing.T) {
	cfg := inventoryDir(t, fileLocal, hostsCmd, threeWeb)
	it := newInvTool()
	for _, args := range [][]string{{"--target", "ops-box"}, {"--targets", "ops-box"}, {"--target", "ops-box", "--dry-run"}} {
		if _, _, err := invRun(t, it, cfg, t.TempDir(), args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if asked(cfg) {
			t.Fatalf("%v ran the inventory command", args)
		}
	}
	// A hand-written target works with the command failing and no network.
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), "hosts.sh"), []byte("#!/bin/sh\ntouch asked\necho the cloud is unreachable >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "ops-box"); err != nil || asked(cfg) {
		t.Errorf("hand-written target with a failing inventory: %v (asked %v)", err, asked(cfg))
	}
	// A run that needs it says why it can't go on, and starts nothing.
	before := it.count()
	_, _, err := invRun(t, it, cfg, t.TempDir(), "--targets", "web-*")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "inventory hosts: its command failed: exit status 3") || !strings.Contains(err.Error(), "the cloud is unreachable") || it.count() != before {
		t.Errorf("failing inventory: exit %d (%v)", ExitCode(err), err)
	}
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-1"); ExitCode(err) != ExitUsage {
		t.Errorf("--target web-1 with a failing inventory: %v", err)
	}
}

func TestInventoryCommandLimits(t *testing.T) {
	cfg := inventoryDir(t, `{}`, `{"output_settings": ["host", "port"], "command": ["./hosts.sh"], "timeout": "1s"}`, threeWeb)
	setTimeout := func(d string) {
		t.Helper()
		data, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, []byte(strings.Replace(string(data), `"timeout": "1s"`, `"timeout": "`+d+`"`, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := func(body string) {
		if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), "hosts.sh"), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	it := newInvTool()
	script("sleep 30\n")
	began := time.Now()
	_, _, err := invRun(t, it, cfg, t.TempDir(), "--targets", "*")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "didn't finish within 1s") || time.Since(began) > 10*time.Second {
		t.Errorf("slow: %v after %v", err, time.Since(began))
	}
	// Only the slow command is on the short timeout: the cases below must not
	// depend on how fast a loaded machine starts a script.
	setTimeout("5m")
	// Just under 1 MiB of output is read, 1 MiB is too much.
	pad := func(n int) string {
		return `{"targets": {"web-1": {"settings": {"host": "h"}}}}` + strings.Repeat(" ", n-len(`{"targets": {"web-1": {"settings": {"host": "h"}}}}`))
	}
	for _, tt := range []struct {
		size int
		ok   bool
	}{{1<<20 - 1, true}, {1 << 20, false}, {1<<20 + 1, false}} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), "inv.json"), []byte(pad(tt.size)), 0o600); err != nil {
			t.Fatal(err)
		}
		script("cat inv.json\n")
		_, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-1")
		if tt.ok && err != nil || !tt.ok && (err == nil || !strings.Contains(err.Error(), "1 MiB or more")) {
			t.Errorf("%d bytes: %v", tt.size, err)
		}
	}
	// Too many targets.
	var b strings.Builder
	b.WriteString(`{"targets": {`)
	for i := range inventoryMaxTargets + 1 {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"t%d": {}`, i)
	}
	b.WriteString("}}")
	setInventory(t, cfg, b.String())
	script("cat inv.json\n")
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--targets", "t1"); err == nil || !strings.Contains(err.Error(), "more than the 10000") {
		t.Errorf("too many: %v", err)
	}
	// Nothing printed.
	script("true\n")
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-1"); err == nil || !strings.Contains(err.Error(), "printed nothing") {
		t.Errorf("nothing: %v", err)
	}
}

// What the output says is checked as untrusted input, and no message shows a value.
func TestInventoryOutputIsChecked(t *testing.T) {
	for _, tt := range []struct {
		name, out, want string
	}{
		{"not JSON", `{"targets": {"web-1": {"settings": {"host": "SECRETVALUE"`, "not JSON, at byte"},
		{"wrong kind", `{"targets": {"web-1": {"settings": {"host": 5}}}}`, "the wrong kind of value"},
		{"unknown top-level member", `{"hosts": {}}`, `and should have only "targets"`},
		{"bad name", `{"targets": {"Web-1": {}}}`, "use lowercase letters"},
		{"long name", `{"targets": {"` + strings.Repeat("a", 101) + `": {}}}`, "at most 100 bytes"},
		{"duplicate names", `{"targets": {"web-1": {}, "web-1": {}}}`, "isn't what it should be"},
		{"null target", `{"targets": {"web-1": null}}`, "target web-1 is null"},
		{"secrets in the output", `{"targets": {"web-1": {"secrets": {"token": "vault:secret/prod#pw"}}}}`, "secrets can't come from an inventory"},
		{"a password in a setting", `{"targets": {"web-1": {"settings": {"host": "user:SECRETVALUE@h"}}}}`, "holds a password"},
		{"a control character", `{"targets": {"web-1": {"settings": {"host": "a\u001b[31mb"}}}}`, "control character"},
		{"a long value", `{"targets": {"web-1": {"settings": {"host": "` + strings.Repeat("x", inventoryMaxValue+1) + `"}}}}`, "too long"},
		{"a setting the inventory may not set", `{"targets": {"web-1": {"settings": {"token": "h"}}}}`, "setting token isn't one this inventory may set (output_settings: host, port)"},
		{"unknown member", `{"targets": {"web-1": {"labels": {}}}}`, `unknown member "labels"`},
	} {
		cfg := inventoryDir(t, `{}`, hostsCmd, tt.out)
		it := newInvTool()
		_, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-1")
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) || it.count() != 0 {
			t.Errorf("%s: exit %d (%v)", tt.name, ExitCode(err), err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRETVALUE") {
			t.Errorf("%s: the error shows a value: %v", tt.name, err)
		}
	}
	// The policy fields are the file's: each one is refused in the output.
	for _, field := range fileOnly {
		cfg := inventoryDir(t, `{}`, hostsCmd, fmt.Sprintf(`{"targets": {"web-1": {"%s": false}}}`, field))
		_, _, err := invRun(t, newInvTool(), cfg, t.TempDir(), "--target", "web-1")
		if err == nil || !strings.Contains(err.Error(), field+" can't come from an inventory") {
			t.Errorf("%s in the output: %v", field, err)
		}
	}
	// Several problems are named together, up to five.
	var many strings.Builder
	many.WriteString(`{"targets": {`)
	for i := range 9 {
		fmt.Fprintf(&many, `%s"Bad%d": {}`, map[bool]string{true: ",", false: ""}[i > 0], i)
	}
	many.WriteString("}}")
	cfg := inventoryDir(t, `{}`, hostsCmd, many.String())
	_, _, err := invRun(t, newInvTool(), cfg, t.TempDir(), "--targets", "*")
	if err == nil || strings.Count(err.Error(), "use lowercase") != inventoryProblems {
		t.Errorf("problems: %v", err)
	}
}

func TestInventoryNameClashesAreErrors(t *testing.T) {
	cfg := inventoryDir(t, `{"web-2": {"settings": {"host": "h"}}}`, hostsCmd, threeWeb)
	it := newInvTool()
	_, _, err := invRun(t, it, cfg, t.TempDir(), "--targets", "web-*")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "target web-2 is also in the targets file") || it.count() != 0 {
		t.Errorf("clash with the file: %v", err)
	}
	// And between two inventories.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.sh"), []byte("#!/bin/sh\necho '{\"targets\": {\"x-1\": {}}}'\n"), 0o700)
	os.WriteFile(filepath.Join(dir, "b.sh"), []byte("#!/bin/sh\necho '{\"targets\": {\"x-1\": {}}}'\n"), 0o700)
	both := filepath.Join(dir, "targets.json")
	os.WriteFile(both, []byte(`{"inventories": {"a": {"output_settings": ["host"], "command": ["./a.sh"]}, "b": {"output_settings": ["host"], "command": ["./b.sh"]}}}`), 0o600)
	_, _, err = invRun(t, it, both, t.TempDir(), "--target", "x-1")
	if err == nil || !strings.Contains(err.Error(), "target x-1 is also in inventory a") {
		t.Errorf("clash between inventories: %v", err)
	}
}

func TestInventoryIsChecked(t *testing.T) {
	for _, tt := range []struct{ inv, want string }{
		{`{"output_settings": ["host"], "command": ["./h"], "shell": "x"}`, "command (a list, run with no shell) or shell"},
		{`{}`, "command (a list, run with no shell) or shell"},
		{`{"command": ["./h"]}`, "output_settings is required"},
		{`{"command": ["./h"], "output_settings": ["hots"]}`, "output_settings: hots is not a parameter of any action (did you mean host?)"},
		{`{"command": [""]}`, "command is empty"},
		{`{"output_settings": ["host"], "command": ["./h"], "timeout": "1h"}`, "timeout"},
		{`{"output_settings": ["host"], "command": ["./h"], "timeout": "soon"}`, "timeout"},
		{`{"output_settings": ["host"], "command": ["./h"], "defaults": {"settings": {"nope": "x"}}}`, "the defaults of inventory hosts"},
		{`{"output_settings": ["host"], "command": ["./h"], "defaults": {"secrets": {"token": "plain"}}}`, "not a reference"},
		{`{"output_settings": ["host"], "command": ["./h"], "defaults": {"plan_expires_after": "soon"}}`, "plan_expires_after"},
		{`{"output_settings": ["host"], "command": ["./h"], "bogus": 1}`, "bogus"},
	} {
		cfg := inventoryDir(t, `{"a": {}}`, tt.inv, `{}`)
		_, _, err := invRun(t, newInvTool(), cfg, t.TempDir(), "--target", "a")
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: exit %d (%v), want %q", tt.inv, ExitCode(err), err, tt.want)
		}
	}
}

// config show lists the inventory's targets and where each came from; a failing
// inventory still shows the file's.
func TestInventoryConfigShow(t *testing.T) {
	cfg := inventoryDir(t, fileLocal, `{"output_settings": ["host", "port"], "command": ["./hosts.sh"], "defaults": {"confirm": true}}`, threeWeb)
	out, _, err := execute(t.Context(), t.TempDir(), newInvTool().systems(), strings.NewReader(""), "--config", cfg, "s", "config", "show")
	if err != nil || !strings.Contains(out, "web-2 (from inventory hosts, asks before each run): host=10.0.0.2") || !strings.Contains(out, "  ops-box: host=10.9.9.9") {
		t.Errorf("%v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), "hosts.sh"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, _, err = execute(t.Context(), t.TempDir(), newInvTool().systems(), strings.NewReader(""), "--config", cfg, "s", "config", "show")
	if ExitCode(err) != ExitUsage || !strings.Contains(out, "ops-box") || err == nil || !strings.Contains(err.Error(), "inventory hosts") {
		t.Errorf("failing inventory: %v\n%s", err, out)
	}
}

// A fleet over an inventory that changed between the run and the resume.
func TestInventoryFleetResumeAfterTheInventoryChanged(t *testing.T) {
	cfg := inventoryDir(t, `{}`, hostsCmd, threeWeb)
	state := t.TempDir()
	it := newInvTool()
	it.apply = func(_ context.Context, target string) error {
		if target == "web-2" {
			return fmt.Errorf("boom")
		}
		return nil
	}
	out, _, err := invRun(t, it, cfg, state, "--targets", "web-*", "--max-failures", "0")
	if ExitCode(err) != ExitFailed {
		t.Fatalf("first run: exit %d (%v)\n%s", ExitCode(err), err, out)
	}
	id := fleetID(t, out) // web-1 ok, web-2 failed, web-3 never started
	it.apply = nil
	resumeWith := func(inv string, wantErr string, args ...string) {
		t.Helper()
		setInventory(t, cfg, inv)
		before := it.count()
		out, _, err := invRun(t, it, cfg, state, append([]string{"--targets", "web-*", "--resume", "--fleet", id}, args...)...)
		if wantErr == "" {
			if err != nil {
				t.Fatalf("resume: %v\n%s", err, out)
			}
			return
		}
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), wantErr) || it.count() != before {
			t.Errorf("want %q: exit %d (%v), ran %d more", wantErr, ExitCode(err), err, it.count()-before)
		}
		if err != nil && (strings.Contains(err.Error(), "10.0.0.") || strings.Contains(err.Error(), "TOKEN_")) {
			t.Errorf("the message shows a value: %v", err)
		}
	}
	// A new host that the pattern now matches.
	resumeWith(strings.Replace(threeWeb, `"web-3"`, `"web-4": {"settings": {"host": "10.0.0.4"}}, "web-3"`, 1),
		"didn't select web-4, which is new in inventory hosts: name the fleet's targets, such as --targets web-1,web-2,web-3")
	// A host that failed and was replaced: its address changed.
	resumeWith(strings.Replace(threeWeb, "10.0.0.2", "10.0.7.7", 1), "web-2: host changed since the fleet ran it")
	// A host that failed and is gone.
	resumeWith(`{"targets": {"web-1": {"settings": {"host": "10.0.0.1"}}, "web-3": {"settings": {"host": "10.0.0.3"}}}}`,
		"the fleet also ran on web-2, which is no longer in the targets file or its inventories")
	// A value that doesn't decide which run it is, changed on a target to be resumed.
	resumeWith(strings.Replace(threeWeb, `"web-2": {"settings": {"host": "10.0.0.2"}}`, `"web-2": {"settings": {"host": "10.0.0.2", "port": "2222"}}`, 1),
		"web-2: port changed since its run started")
	// Unchanged, it resumes: web-1 left alone, web-2 resumed, web-3 started.
	resumeWith(threeWeb, "")
	if it.count() != 3 {
		t.Errorf("after the resume: %v", it.ran)
	}
}

// A plan of an inventory target is applied with the inventory run again: the
// values the plan was made with must still be the target's, and a target that
// is gone is said to be.
func TestInventoryPlanAndApply(t *testing.T) {
	p := newPctx(t, `{}`)
	p.cfg = inventoryDir(t, `{}`, `{"output_settings": ["host"], "command": ["./hosts.sh"]}`, `{"targets": {"web-1": {"settings": {"host": "10.0.0.1"}}}}`)
	setClock(t, utcTime("2026-03-02 10:00"), "UTC")
	as(t, "alice")
	p.mustRun("--target", "web-1", "s", "r", "ship", "--plan", p.plan, "--reason", "CHG-5 ship it")
	if pf := p.read(); pf.Target != "web-1" || pf.Values["host"] != "10.0.0.1" {
		t.Fatalf("plan = %+v", pf)
	}
	as(t, "bob")
	p.mustRun("plan", "approve", p.plan)
	// The host changed in the inventory since the plan was made.
	setInventory(t, p.cfg, `{"targets": {"web-1": {"settings": {"host": "10.0.7.7"}}}}`)
	_, _, err := p.run("apply", p.plan)
	if err == nil || p.tool.b.applies != 0 || !strings.Contains(err.Error(), "make the plan again") {
		t.Errorf("apply over a changed host: %v (b applied %d)", err, p.tool.b.applies)
	}
	// The target is gone.
	setInventory(t, p.cfg, `{"targets": {}}`)
	_, _, err = p.run("apply", p.plan)
	wantCode(t, err, ExitUsage, "plan "+p.read().id()+" is for target web-1, which")
	if err != nil && !strings.Contains(err.Error(), "or its inventories") {
		t.Errorf("the message doesn't say inventories: %v", err)
	}
	// As it was, it applies.
	setInventory(t, p.cfg, `{"targets": {"web-1": {"settings": {"host": "10.0.0.1"}}}}`)
	p.mustRun("apply", p.plan)
	if p.tool.b.applies != 1 {
		t.Errorf("b applied %d times", p.tool.b.applies)
	}
}

// A targets file that is only inventories has no "targets" member.
func TestInventoryOnlyFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.sh"), []byte("#!/bin/sh\necho '{\"targets\": {\"x-1\": {}}}'\n"), 0o700)
	cfg := filepath.Join(dir, "targets.json")
	os.WriteFile(cfg, []byte(`{"inventories": {"a": {"output_settings": ["host"], "command": ["./a.sh"]}}, "default": "x-1"}`), 0o600)
	it := newInvTool()
	if _, _, err := invRun(t, it, cfg, t.TempDir()); err != nil || it.count() != 1 {
		t.Errorf("the default target from an inventory: %v %v", err, it.ran)
	}
}

// A resume that names only hand-written targets still knows what the inventory
// lists: a target of the fleet that is left out but exists is "left out", not
// "gone".
func TestInventoryResumeWithANarrowerSelectionSaysLeftOut(t *testing.T) {
	cfg := inventoryDir(t, fileLocal, hostsCmd, threeWeb)
	state := t.TempDir()
	it := newInvTool()
	it.apply = func(_ context.Context, target string) error {
		if target == "web-1" {
			return fmt.Errorf("boom")
		}
		return nil
	}
	out, _, _ := invRun(t, it, cfg, state, "--targets", "ops-box,web-1")
	id := fleetID(t, out)
	it.apply = nil
	_, _, err := invRun(t, it, cfg, state, "--targets", "ops-box", "--resume", "--fleet", id)
	if err == nil || !strings.Contains(err.Error(), "the fleet also ran on web-1, which --targets leaves out: give the same --targets") || strings.Contains(err.Error(), "no longer") {
		t.Errorf("%v", err)
	}
}

func countedRuns(cfg string) int {
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(cfg), "calls"))
	return strings.Count(string(data), "\n")
}

// A fleet runs the inventory once, whatever the number of targets, and every
// target runs with what that one list said: a list that changes after the first
// call can't change or lose a selected target.
func TestInventoryFleetRunsTheCommandOnce(t *testing.T) {
	for _, flags := range [][]string{{}, {"--dry-run"}, {"--concurrency", "3"}, {"--canary", "1", "--max-failures", "1"}} {
		cfg := inventoryDir(t, `{}`, hostsCmd, threeWeb)
		changed := `{"targets": {"web-1": {"settings": {"host": "10.9.9.1"}}, "web-2": {"settings": {"host": "10.9.9.2"}}}}`
		script := "#!/bin/sh\necho x >>calls\nif [ -f seen ]; then printf '%s' '" + changed + "'; else touch seen; cat inv.json; fi\n"
		if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), "hosts.sh"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		it := newInvTool()
		out, _, err := invRun(t, it, cfg, t.TempDir(), append([]string{"--targets", "web-*"}, flags...)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
		if n := countedRuns(cfg); n != 1 {
			t.Errorf("%v: the inventory ran %d times", flags, n)
		}
		if len(flags) > 0 && flags[0] == "--dry-run" {
			continue
		}
		for n, host := range map[string]string{"web-1": "10.0.0.1", "web-2": "10.0.0.2", "web-3": "10.0.0.3"} {
			if got := it.values(n)["host"]; got != host {
				t.Errorf("%v: %s ran with host %q, the list it was selected from said %q", flags, n, got, host)
			}
		}
	}
	// A resume runs it once too, and so does a plain run of a target.
	cfg := inventoryDir(t, `{}`, hostsCmd, threeWeb)
	os.WriteFile(filepath.Join(filepath.Dir(cfg), "hosts.sh"), []byte("#!/bin/sh\necho x >>calls\ncat inv.json\n"), 0o700)
	it := newInvTool()
	state := t.TempDir()
	it.apply = func(_ context.Context, target string) error {
		if target == "web-2" {
			return fmt.Errorf("boom")
		}
		return nil
	}
	out, _, _ := invRun(t, it, cfg, state, "--targets", "web-*", "--max-failures", "0")
	id := fleetID(t, out)
	it.apply = nil
	os.Remove(filepath.Join(filepath.Dir(cfg), "calls"))
	if _, _, err := invRun(t, it, cfg, state, "--targets", "web-*", "--resume", "--fleet", id); err != nil || countedRuns(cfg) != 1 {
		t.Errorf("resume: %v, the inventory ran %d times", err, countedRuns(cfg))
	}
}

// The output may set only the settings the inventory names; the file's defaults
// can set anything.
func TestInventoryOutputSettingsAreTheFilesChoice(t *testing.T) {
	inv := `{"output_settings": ["host"], "command": ["./hosts.sh"], "defaults": {"settings": {"port": "22"}}}`
	cfg := inventoryDir(t, `{}`, inv, `{"targets": {"web-1": {"settings": {"host": "10.0.0.1"}}}}`)
	it := newInvTool()
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--target", "web-1"); err != nil || it.values("web-1")["port"] != "22" || it.values("web-1")["host"] != "10.0.0.1" {
		t.Errorf("host from the output, port from the defaults: %v %v", err, it.ran)
	}
	setInventory(t, cfg, `{"targets": {"web-1": {"settings": {"host": "10.0.0.1", "port": "2222", "token": "x"}}}}`)
	_, _, err := invRun(t, newInvTool(), cfg, t.TempDir(), "--target", "web-1")
	if err == nil || !strings.Contains(err.Error(), "setting port isn't one this inventory may set (output_settings: host)") || !strings.Contains(err.Error(), "setting token isn't one") {
		t.Errorf("%v", err)
	}
}

// An inventory that gives only names says so with an empty list, and a command
// that was killed is said to be, not "ended by a signal (killed)".
func TestInventoryNamesOnlyAndKilledCommand(t *testing.T) {
	inv := `{"output_settings": [], "command": ["./hosts.sh"], "defaults": {"settings": {"host": "shared.example.com"}}}`
	cfg := inventoryDir(t, `{}`, inv, `{"targets": {"web-1": {}, "web-2": {}}}`)
	it := newInvTool()
	if _, _, err := invRun(t, it, cfg, t.TempDir(), "--targets", "web-*"); err != nil || it.values("web-2")["host"] != "shared.example.com" {
		t.Errorf("names only: %v %v", err, it.ran)
	}
	setInventory(t, cfg, `{"targets": {"web-1": {"settings": {"host": "x"}}}}`)
	_, _, err := invRun(t, newInvTool(), cfg, t.TempDir(), "--target", "web-1")
	if err == nil || !strings.Contains(err.Error(), "(output_settings: none)") {
		t.Errorf("%v", err)
	}
	os.WriteFile(filepath.Join(filepath.Dir(cfg), "hosts.sh"), []byte("#!/bin/sh\nkill -9 $$\n"), 0o700)
	_, _, err = invRun(t, newInvTool(), cfg, t.TempDir(), "--target", "web-1")
	if err == nil || !strings.Contains(err.Error(), "its command failed: it was killed") || strings.Contains(err.Error(), "signal killed") {
		t.Errorf("%v", err)
	}
}
