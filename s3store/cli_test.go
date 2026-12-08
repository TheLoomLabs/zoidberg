//go:build integration

package s3store_test

// What the shared store is for, through the real command line: several
// "machines" (a tool each, with its own home and user, and no state directory
// in common) that share a bucket and nothing else.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/versitytest"
	"github.com/TheLoomLabs/zoidberg/internal/who"
	"github.com/TheLoomLabs/zoidberg/s3store"
	"github.com/TheLoomLabs/zoidberg/store"
)

// step counts what is done to it, and can be told to hang or fail.
type step struct {
	name    string
	mu      sync.Mutex
	applied int
	always  bool   // never done: each run applies it
	done    bool   // done by an Apply
	failMsg string // Apply fails with this
	failOn  string // ... only for this target, when set
	block   func(ctx context.Context) error
}

func (s *step) Name() string { return s.name }
func (s *step) Check(context.Context, *engine.Env) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done && !s.always, nil
}
func (s *step) Apply(ctx context.Context, env *engine.Env) error {
	s.mu.Lock()
	s.applied++
	fail, block := s.failMsg, s.block
	if s.failOn != "" && env.Target() != s.failOn {
		fail = ""
	}
	s.mu.Unlock()
	if block != nil {
		if err := block(ctx); err != nil {
			return err
		}
	}
	if fail != "" {
		return errors.New(fail)
	}
	s.mu.Lock()
	s.done = true
	s.mu.Unlock()
	return nil
}
func (s *step) count() int { s.mu.Lock(); defer s.mu.Unlock(); return s.applied }

// A tool is the same program on every machine, so its steps are shared here:
// what one machine's run did, the next sees, as it would in the world. The
// steps' own "was it done" is the world's.
type tool struct{ a, b, c, post *step }

func newTool() *tool {
	return &tool{a: &step{name: "a"}, b: &step{name: "b"}, c: &step{name: "c"}, post: &step{name: "post"}}
}

func (tl *tool) systems(secretStep engine.Step) []cli.System {
	return []cli.System{{Name: "s", Resources: []cli.Resource{{Name: "r", Actions: []cli.Action{
		{Name: "ship", Steps: []engine.Step{engine.Undo(tl.a, &step{name: "un-a", always: true}), engine.Undo(tl.b, &step{name: "un-b", always: true}), tl.c}},
		{Name: "soak", Steps: []engine.Step{tl.a, engine.WaitFor("soak", 1200*time.Millisecond), tl.c}},
		{Name: "promote", Steps: []engine.Step{&engine.Manual{StepName: "promote", Instruction: "Promote the replica in the console."}, tl.post}},
		{Name: "leak", Params: []cli.Param{{Name: "dsn"}}, Build: func(v cli.Values) ([]engine.Step, error) {
			return []engine.Step{&step{name: "leak", failMsg: "connect to " + v["dsn"] + " failed"}}, nil
		}},
	}}}}}
}

// shared is the bucket and the targets file all the machines use.
type shared struct {
	t      *testing.T
	srv    *versitytest.Server
	bucket string
	cfg    string
	tool   *tool
}

func newShared(t *testing.T, targets string) *shared {
	t.Helper()
	srv := versitytest.Start(t)
	bucket := srv.Bucket(t, "team-state")
	// The SDK's own chain: the environment, nothing of the person's.
	t.Setenv("AWS_ACCESS_KEY_ID", versitytest.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", versitytest.SecretKey)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
	s3store.SetTimings(t.Cleanup, 3*time.Second, 500*time.Millisecond, 500*time.Millisecond)
	who.As = func() string { whoMu.Lock(); defer whoMu.Unlock(); return whoNow }
	t.Cleanup(func() { who.As = nil })
	cfg := filepath.Join(t.TempDir(), "targets.json")
	file := fmt.Sprintf(`{"state": {"s3": {"bucket": %q, "prefix": "ops", "region": "us-east-1", "endpoint": %q, "path_style": true}}, "targets": %s}`,
		bucket, srv.Endpoint, targets)
	if err := os.WriteFile(cfg, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	return &shared{t: t, srv: srv, bucket: bucket, cfg: cfg, tool: newTool()}
}

// A machine is someone's computer: their name, and a state directory of their
// own, which must stay empty.
type machine struct {
	sh    *shared
	user  string
	state string
}

func (sh *shared) machine(user string) *machine {
	return &machine{sh: sh, user: user, state: sh.t.TempDir()}
}

// Every machine is this process, so who the program says it is changes with
// the command that starts: a run that is already going has asked by then.
var (
	whoMu  sync.Mutex
	whoNow string
)

func (m *machine) run(args ...string) (string, string, error) {
	return m.runIn(m.sh.t.Context(), nil, args...)
}

func (m *machine) runIn(ctx context.Context, secretStep engine.Step, args ...string) (string, string, error) {
	m.sh.t.Helper()
	root := cli.New("tool", m.sh.tool.systems(secretStep)...)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(append([]string{"--config", m.sh.cfg}, args...))
	whoMu.Lock()
	m.sh.t.Setenv("XDG_STATE_HOME", m.state) // under the lock: machines run side by side
	whoNow = m.user
	whoMu.Unlock()
	err := root.ExecuteContext(ctx)
	return out.String(), errOut.String(), err
}

func (m *machine) mustRun(args ...string) string {
	m.sh.t.Helper()
	out, errOut, err := m.run(args...)
	if err != nil {
		m.sh.t.Fatalf("%s: %v: %v\n%s\n%s", m.user, args, err, out, errOut)
	}
	return out + errOut
}

// mustRunWhenFree is mustRun for a command that needs the lock of a run that has just ended: its
// owner releases the lock in a bounded time (failedTimeout), and one that a busy store made
// late is held until its lease runs out, so the command is tried again, until the lock is free.
func (m *machine) mustRunWhenFree(args ...string) string {
	m.sh.t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		out, errOut, err := m.run(args...)
		if err == nil {
			return out + errOut
		}
		if exitCode(err) != cli.ExitLocked || time.Now().After(end) {
			m.sh.t.Fatalf("%s: %v: %v\n%s\n%s", m.user, args, err, out, errOut)
		}
	}
}

func exitCode(err error) int { return cli.ExitCode(err) }

// noLocalState says the machine kept nothing of its own.
func (m *machine) noLocalState() {
	m.sh.t.Helper()
	var files []string
	filepath.WalkDir(m.state, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if len(files) > 0 {
		m.sh.t.Errorf("%s's machine has local state: %v", m.user, files)
	}
}

// One person's run is seen by another, who resumes it as themself.
func TestRunsSeenAndResumedByAnotherMachine(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	alice, bob := sh.machine("alice"), sh.machine("bob")
	sh.tool.b.failMsg = "disk full"
	_, _, err := alice.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship")
	if exitCode(err) != cli.ExitFailed {
		t.Fatalf("alice's run: %v", err)
	}
	// Bob's machine lists it, shows it, and builds its change record.
	list := bob.mustRun("runs")
	if !strings.Contains(list, "alice") || !strings.Contains(list, "failed at b") {
		t.Errorf("bob's runs:\n%s", list)
	}
	id := firstRunID(t, bob)
	show := bob.mustRun("runs", "show", id)
	if !strings.Contains(show, "disk full") || !strings.Contains(show, "alice") {
		t.Errorf("runs show:\n%s", show)
	}
	if md := bob.mustRun("runs", "show", id, "--output", "markdown"); !strings.Contains(md, "alice") {
		t.Errorf("change record:\n%s", md)
	}
	// Bob resumes it.
	sh.tool.b.failMsg = ""
	aBefore := sh.tool.a.count()
	out := bob.mustRunWhenFree("--target", "prod", "s", "r", "ship", "--resume", "--reason", "CHG-1 ship")
	if !strings.Contains(out, "resumed") || sh.tool.a.count() != aBefore || sh.tool.c.count() != 1 {
		t.Errorf("the resume:\n%s\n(a applied %d times, c %d)", out, sh.tool.a.count(), sh.tool.c.count())
	}
	show = alice.mustRun("runs", "show", id)
	if strings.Count(show, "alice") == 0 || strings.Count(show, "bob") == 0 {
		t.Errorf("the run is by both of them:\n%s", show)
	}
	alice.noLocalState()
	bob.noLocalState()
}

func firstRunID(t *testing.T, m *machine) string {
	t.Helper()
	out := m.mustRun("runs", "--output", "json", "--limit", "1")
	var r struct {
		ID string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &r); err != nil || r.ID == "" {
		t.Fatalf("runs --output json: %v\n%s", err, out)
	}
	return r.ID
}

// Two operators can't run one action on one target at once; the one who
// finds the other's machine gone breaks the lock, and says why.
func TestLockedAcrossMachinesAndUnlocked(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	alice, bob, carol := sh.machine("alice"), sh.machine("bob"), sh.machine("carol")
	started := make(chan struct{})
	sh.tool.b.block = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	var aliceErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, aliceErr = alice.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship", "--undo-on-failure")
	}()
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("alice's run never reached its step")
	}
	// Bob can't run the same action on the same target.
	_, _, err := bob.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-2 ship")
	if exitCode(err) != cli.ExitLocked || !strings.Contains(err.Error(), "in progress") {
		t.Errorf("bob's run: exit %d, %v", exitCode(err), err)
	}
	// Carol, who knows alice's machine is gone, breaks the lock.
	if _, _, err := carol.run("--target", "prod", "s", "r", "ship", "--unlock"); err == nil || !strings.Contains(err.Error(), "needs --reason") {
		t.Errorf("--unlock without a reason: %v", err)
	}
	out := carol.mustRun("--target", "prod", "s", "r", "ship", "--unlock", "--reason", "CHG-3 alice's laptop died")
	if !strings.Contains(out, "unlocked s r ship on prod: it was held by alice@") {
		t.Errorf("unlock:\n%s", out)
	}
	// Alice's run, which wasn't dead after all, stops with the lock lost, and
	// undoes nothing.
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("alice's run didn't stop")
	}
	if exitCode(aliceErr) != cli.ExitLocked || !errors.Is(aliceErr, engine.ErrLockLost) || strings.Contains(aliceErr.Error(), "context canceled") {
		t.Errorf("alice's run: exit %d, %v", exitCode(aliceErr), aliceErr)
	}
	if sh.tool.c.count() != 0 {
		t.Error("alice's run went on to the next step")
	}
	list := bob.mustRun("runs")
	if !strings.Contains(list, "unlocked") || !strings.Contains(list, "carol") || !strings.Contains(list, "CHG-3") {
		t.Errorf("runs:\n%s", list)
	}
	// Now bob can run it.
	sh.tool.b.block = nil
	bob.mustRun("--target", "prod", "s", "r", "ship", "--reason", "CHG-2 ship")
	if sh.tool.c.count() != 1 {
		t.Errorf("bob's run: c applied %d times", sh.tool.c.count())
	}
}

// A plan is applied once, whichever machine it is applied from, and a run
// that a later run changed over can't be reverted by another machine.
func TestPlanAndRevertSeeEveryMachine(t *testing.T) {
	sh := newShared(t, `{"prod": {"require_plan": true}, "staging": {}}`)
	alice, bob, carol, dave := sh.machine("alice"), sh.machine("bob"), sh.machine("carol"), sh.machine("dave")
	for _, s := range []*step{sh.tool.a, sh.tool.b, sh.tool.c} {
		s.always = true
	}
	plan := filepath.Join(t.TempDir(), "plan.json")
	alice.mustRun("--target", "prod", "s", "r", "ship", "--plan", plan, "--reason", "CHG-1 ship")
	bob.mustRun("plan", "approve", plan)
	// Dave has his own copy of the approved plan, which only the bucket can mark.
	data, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	copyOfPlan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(copyOfPlan, data, 0o600); err != nil {
		t.Fatal(err)
	}
	carol.mustRun("apply", plan)
	if sh.tool.c.count() != 1 {
		t.Fatalf("the apply ran c %d times", sh.tool.c.count())
	}
	_, _, err = dave.run("apply", copyOfPlan)
	if err == nil || !strings.Contains(err.Error(), "was applied already, by run ") || !strings.Contains(err.Error(), "(carol)") {
		t.Errorf("the refusal doesn't say by whom: %v", err)
	}
	if exitCode(err) != cli.ExitPlanRefused || sh.tool.c.count() != 1 {
		t.Errorf("a second apply of the same plan, from another machine: exit %d, %v (c ran %d times)", exitCode(err), err, sh.tool.c.count())
	}

	// A run, then another that changed the same things; the first can't be
	// reverted by anyone else.
	alice.mustRun("--target", "staging", "s", "r", "ship")
	first := firstRunID(t, alice)
	bob.mustRun("--target", "staging", "s", "r", "ship")
	_, _, err = carol.run("--target", "staging", "s", "r", "ship", "--revert", first[:8], "--reason", "CHG-5 undo")
	if err == nil || !strings.Contains(err.Error(), "after run") || !strings.Contains(err.Error(), "revert run") {
		t.Errorf("reverting an overtaken run: %v", err)
	}
	for _, m := range []*machine{alice, bob, carol, dave} {
		m.noLocalState()
	}
}

// Secrets stay out of the bucket: not in an error, not in the history, not in
// any object.
func TestNoSecretInAnyObject(t *testing.T) {
	const secret = "s3cr3t-dsn-value-0451"
	sh := newShared(t, `{"prod": {"secrets": {"dsn": "env:S3STORE_TEST_DSN"}}}`)
	t.Setenv("S3STORE_TEST_DSN", secret)
	alice := sh.machine("alice")
	_, errOut, err := alice.run("--target", "prod", "s", "r", "leak", "--reason", "CHG-1 leak")
	if exitCode(err) != cli.ExitFailed {
		t.Fatalf("the run: %v", err)
	}
	if strings.Contains(errOut+fmt.Sprint(err), secret) {
		t.Errorf("the secret is in what the run printed:\n%s\n%v", errOut, err)
	}
	// Every object, as a file of the test server's directory.
	var scanned, withRun int
	err = filepath.WalkDir(sh.srv.Dir(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		scanned++
		if strings.Contains(string(data), "leak") {
			withRun++
		}
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("the secret is in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 3 || withRun == 0 {
		t.Errorf("the scan looked at %d objects, %d about the run: it can't see them", scanned, withRun)
	}
}

// The newest runs of a long history come back without reading it.
func TestRunsOnALongHistory(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	alice := sh.machine("alice")
	st, err := store.Open(t.Context(), "s3", []byte(fmt.Sprintf(`{"bucket": %q, "prefix": "ops", "region": "us-east-1", "endpoint": %q, "path_style": true}`,
		sh.bucket, sh.srv.Endpoint)), "seeder")
	if err != nil {
		t.Fatal(err)
	}
	dir := st.Dir("s/r/ship/target-prod")
	const runs = 300
	base := time.Now().Add(-runs * time.Minute).UTC()
	// One after another, as runs are: an invocation's object is named for when
	// it began.
	for i := range runs {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		at := base.Add(time.Duration(i) * time.Minute)
		ap, err := dir.Audit().Appender(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range []map[string]any{
			{"time": at, "run_id": id, "run": "start", "user": "seed", "target": "prod", "reason": fmt.Sprintf("run %03d", i)},
			{"time": at.Add(time.Second), "run_id": id, "run": "end", "result": "ok"},
		} {
			data, _ := json.Marshal(l)
			if err := ap.Append(data); err != nil {
				t.Fatal(err)
			}
		}
		ap.Close()
	}
	began := time.Now()
	out := alice.mustRun("runs", "--limit", "3")
	for _, want := range []string{"run 299", "run 298", "run 297"} {
		if !strings.Contains(out, want) {
			t.Errorf("runs lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "run 296") {
		t.Errorf("runs shows more than 3:\n%s", out)
	}
	t.Logf("runs --limit 3 over %d runs took %v", runs, time.Since(began))
}

// freeze makes every request of the stores opened from settings hang.
func freeze(t *testing.T) *atomic.Bool {
	var frozen atomic.Bool
	s3store.SetHTTPClient(t.Cleanup, &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if frozen.Load() {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
	return &frozen
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The store freezes while a run is in a step: the tool ends a few seconds after
// the run stops, says which history lines it couldn't write, and does the same
// when the person gives up with Ctrl-C.
func TestFrozenStoreEndsTheTool(t *testing.T) {
	for _, tt := range []struct {
		name    string
		giveUp  bool // Ctrl-C, not the lock lost
		waiting bool // the step fails, so a history line is already waiting when Ctrl-C comes
	}{{"the lock is lost", false, false}, {"Ctrl-C", true, false}, {"Ctrl-C with a history line waiting", true, true}} {
		t.Run(tt.name, func(t *testing.T) {
			sh := newShared(t, `{"prod": {}}`)
			s3store.SetFailureTimeouts(t.Cleanup, time.Minute, time.Second)
			frozen := freeze(t)
			alice := sh.machine("alice")
			started, release := make(chan struct{}), make(chan struct{})
			sh.tool.b.block = func(ctx context.Context) error {
				close(started)
				if tt.waiting {
					<-release // the step ends by itself, not stopped
					return errors.New("boom")
				}
				<-ctx.Done()
				return ctx.Err()
			}
			ctx, ctrlC := context.WithCancel(t.Context())
			defer ctrlC()
			type result struct {
				errOut string
				err    error
				took   time.Duration
			}
			done := make(chan result, 1)
			var froze time.Time
			go func() {
				_, errOut, err := alice.runIn(ctx, nil, "--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship")
				done <- result{errOut, err, time.Since(froze)}
			}()
			select {
			case <-started:
			case <-time.After(30 * time.Second):
				t.Fatal("the run never reached its step")
			}
			froze = time.Now()
			frozen.Store(true)
			if tt.waiting {
				close(release) // its failure line now waits on the frozen store, a minute by the book
			}
			var ctrlCAt time.Time
			if tt.giveUp {
				time.Sleep(600 * time.Millisecond)
				ctrlCAt = time.Now()
				ctrlC()
			}
			var r result
			select {
			case r = <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("the tool didn't end within 30 s of the freeze")
			}
			// The lease lost takes TTL/2 (1.5 s), then each line a third of a
			// second; Ctrl-C needs no wait for the lease.
			// Everything left to write shares one failedTimeout (a second here):
			// each line and the lease's release waiting its own would take two.
			if tt.giveUp && r.took-ctrlCAt.Sub(froze) > 1500*time.Millisecond {
				t.Errorf("the tool ended %v after Ctrl-C, the store being frozen: the waits add up", r.took-ctrlCAt.Sub(froze))
			}
			if r.took > 8*time.Second {
				t.Errorf("the tool ended %v after the store froze", r.took)
			}
			if r.err == nil {
				t.Fatal("the run succeeded")
			}
			if !tt.giveUp && (!errors.Is(r.err, engine.ErrLockLost) || exitCode(r.err) != cli.ExitLocked) {
				t.Errorf("exit %d, %v", exitCode(r.err), r.err)
			}
			if !strings.Contains(r.errOut, "history line for") || !strings.Contains(r.errOut, "couldn't be written") {
				t.Errorf("the lines that couldn't be written aren't said:\n%s", r.errOut)
			}
			t.Logf("%s: ended %v after the freeze", tt.name, r.took)
		})
	}
}

// A setting that isn't one is said once, with what the store takes.
func TestBadSettingsAreSaidOnce(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	data := fmt.Sprintf(`{"state": {"s3": {"bucket": %q, "access_key": "x"}}, "targets": {"prod": {}}}`, sh.bucket)
	if err := os.WriteFile(sh.cfg, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := sh.machine("alice").run("runs")
	if err == nil || strings.Count(err.Error(), "state.s3") != 1 || !strings.Contains(err.Error(), "access_key") || !strings.Contains(err.Error(), "credentials come from") {
		t.Errorf("err = %v", err)
	}
}

// One command on many targets over the shared store: every target's run has
// its own lock and history in the bucket, another machine sees them all, and
// a second machine's fleet finds the targets the first holds locked.
func TestFleetOverTheSharedStore(t *testing.T) {
	sh := newShared(t, `{"prod": {}, "qa": {}, "staging": {}}`)
	for _, s := range []*step{sh.tool.a, sh.tool.b, sh.tool.c} {
		s.always = true // each target's run applies them
	}
	alice, bob := sh.machine("alice"), sh.machine("bob")

	out := alice.mustRun("s", "r", "ship", "--targets", "*", "--concurrency", "3", "--reason", "CHG-7 roll")
	if !strings.Contains(out, "3 of 3 targets succeeded") || sh.tool.a.count() != 3 {
		t.Fatalf("the fleet:\n%s\n(a applied %d times)", out, sh.tool.a.count())
	}
	// Bob's machine lists one run per target, of the same fleet, by alice.
	list := bob.mustRun("runs", "--output", "json")
	fleets, targets := map[string]bool{}, map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(list), "\n") {
		var r struct {
			Fleet  string `json:"fleet"`
			Target string `json:"target"`
			User   string `json:"user"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("runs --output json: %v\n%s", err, list)
		}
		fleets[r.Fleet], targets[r.Target] = true, true
		if r.User != "alice" {
			t.Errorf("a run by %q", r.User)
		}
	}
	if len(fleets) != 1 || fleets[""] || len(targets) != 3 {
		t.Errorf("runs: fleets %v, targets %v\n%s", fleets, targets, list)
	}
	alice.noLocalState()
	bob.noLocalState()

	// While alice's fleet holds the targets, bob's finds them locked, and
	// leaves the one it isn't asked for alone.
	started, release := make(chan struct{}, 3), make(chan struct{})
	sh.tool.b.block = func(ctx context.Context) error {
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := alice.run("s", "r", "ship", "--targets", "*", "--concurrency", "3", "--reason", "CHG-8 again")
		done <- err
	}()
	for range 3 {
		select {
		case <-started:
		case <-time.After(30 * time.Second):
			t.Fatal("alice's targets never all started")
		}
	}
	out, _, err := bob.run("s", "r", "ship", "--targets", "prod,qa", "--reason", "CHG-9 too")
	if exitCode(err) != cli.ExitLocked || strings.Count(out, "locked") < 2 {
		t.Errorf("bob's fleet: exit %d, %v\n%s", exitCode(err), err, out)
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("alice's fleet: %v", err)
	}
}

// Another operator, on another machine, finishes the fleet that stopped: what
// succeeded is left alone, the failed target resumes its run, the one that never
// started starts, all found in the bucket and recorded as the person resuming.
func TestFleetResumedByAnotherMachine(t *testing.T) {
	sh := newShared(t, `{"prod": {}, "qa": {}, "staging": {}}`)
	for _, s := range []*step{sh.tool.a, sh.tool.b, sh.tool.c} {
		s.always = true
	}
	alice, bob := sh.machine("alice"), sh.machine("bob")
	sh.tool.b.failMsg, sh.tool.b.failOn = "the service didn't restart", "qa"
	out, _, err := alice.run("s", "r", "ship", "--targets", "*", "--max-failures", "0", "--reason", "CHG-5 roll")
	if exitCode(err) != cli.ExitFailed || !strings.Contains(out, "1 of 3 targets succeeded (1 failed, 1 not started)") {
		t.Fatalf("alice's fleet: exit %d (%v)\n%s", exitCode(err), err, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	id, ok := strings.CutPrefix(lines[len(lines)-1], "fleet ")
	if !ok {
		t.Fatalf("no fleet ID in:\n%s", out)
	}
	// Bob sees the fleet, and finishes it once the service is fixed.
	if list := bob.mustRun("runs", "--fleet", id[:8]); strings.Count(list, "alice") != 2 {
		t.Errorf("bob's runs --fleet:\n%s", list)
	}
	sh.tool.b.failMsg, sh.tool.b.failOn = "", ""
	out = bob.mustRun("s", "r", "ship", "--targets", "*", "--resume", "--fleet", id, "--reason", "CHG-5 finish")
	if !strings.Contains(out, "3 of 3 targets succeeded") || !strings.Contains(out, "succeeded in this fleet already") || !strings.HasSuffix(strings.TrimSpace(out), "fleet "+id) {
		t.Errorf("bob's resume:\n%s", out)
	}
	// prod was left alone (a ran once for it), qa's run continued after a, and
	// staging started: a ran for prod, qa and staging once each.
	if a, b, c := sh.tool.a.count(), sh.tool.b.count(), sh.tool.c.count(); a != 3 || b != 4 || c != 3 {
		t.Errorf("steps applied a %d, b %d, c %d; want 3, 4, 3", a, b, c)
	}
	list := bob.mustRun("runs", "--fleet", id, "--output", "json")
	if strings.Count(list, `"result":"ok"`) != 3 {
		t.Errorf("the fleet's runs:\n%s", list)
	}
	alice.noLocalState()
	bob.noLocalState()
	// An ID that isn't the bucket's is refused, and starts nothing.
	_, _, err = bob.run("s", "r", "ship", "--targets", "*", "--resume", "--fleet", "00000000")
	if exitCode(err) != cli.ExitUsage || sh.tool.b.count() != 4 {
		t.Errorf("unknown fleet: exit %d (%v)", exitCode(err), err)
	}
}

// The store stops answering while a fleet runs: the target that finds out says
// so, and the others, which share it, aren't started to wait their turn.
func TestFleetEndsWhenTheStoreStopsAnswering(t *testing.T) {
	sh := newShared(t, `{"a": {}, "b": {}, "c": {}, "d": {}, "e": {}}`)
	s3store.SetFailureTimeouts(t.Cleanup, time.Minute, time.Second)
	s3store.SetContactTimeout(t.Cleanup, 2*time.Second)
	frozen := freeze(t)
	var once sync.Once
	sh.tool.b.block = func(context.Context) error {
		once.Do(func() { frozen.Store(true) }) // the first target's run is where it freezes
		return nil
	}
	began := time.Now()
	out, _, err := sh.machine("alice").run("s", "r", "ship", "--targets", "*", "--reason", "CHG-6 roll")
	took := time.Since(began)
	if err == nil {
		t.Fatalf("the fleet succeeded:\n%s", out)
	}
	if !strings.Contains(out, "the rest weren't started: the state store failed for b") {
		t.Errorf("the fleet didn't stop on the store:\n%s", out)
	}
	if strings.Count(out, "not-started") != 3 {
		t.Errorf("targets c, d and e should not have started:\n%s", out)
	}
	// Each target that waited its own contact limit would add two seconds: the
	// four after the first take at least eight; the fleet waits for one.
	if took > 7*time.Second {
		t.Errorf("the fleet took %v: the targets after the store froze each waited", took)
	}
	t.Logf("a fleet of 5 over a store that froze ended after %v", took)
}

// A run that parks in the shared store is resumed by another machine, which
// compares the due time with its own clock: too early is still parked (12), and
// a fresh run over it is refused.
func TestAParkedRunIsResumedByAnotherMachine(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	alice, bob := sh.machine("alice"), sh.machine("bob")
	_, _, err := alice.run("--target", "prod", "s", "r", "soak")
	if exitCode(err) != cli.ExitParked {
		t.Fatalf("alice's run: %v", err)
	}
	if _, _, err := bob.run("--target", "prod", "s", "r", "soak", "--resume"); exitCode(err) != cli.ExitParked || !strings.Contains(err.Error(), "nothing to do yet") {
		t.Fatalf("bob, too early: %v", err)
	}
	if _, _, err := bob.run("--target", "prod", "s", "r", "soak"); exitCode(err) != cli.ExitLocked || !strings.Contains(err.Error(), "--abandon") {
		t.Fatalf("a fresh run: %v", err)
	}
	if list := bob.mustRun("runs"); !strings.Contains(list, "parked at soak until") {
		t.Errorf("bob's runs:\n%s", list)
	}
	time.Sleep(1300 * time.Millisecond)
	out := bob.mustRun("--target", "prod", "s", "r", "soak", "--resume")
	if !strings.Contains(out, "resumed") || sh.tool.c.count() != 1 {
		t.Errorf("the resume:\n%s (c applied %d times)", out, sh.tool.c.count())
	}
	if show := alice.mustRun("runs", "show", firstRunID(t, alice)); strings.Count(show, "alice") == 0 || strings.Count(show, "bob") == 0 {
		t.Errorf("the run is by both of them:\n%s", show)
	}
	alice.noLocalState()
	bob.noLocalState()
}

// One cron line on one machine goes on with a run another machine parked, in
// the shared store; a second machine's line right after finds nothing to do.
func TestResumeDueAcrossMachines(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	alice, bob, carol := sh.machine("alice"), sh.machine("bob"), sh.machine("carol")
	if _, _, err := alice.run("--target", "prod", "s", "r", "soak"); exitCode(err) != cli.ExitParked {
		t.Fatalf("alice's run: %v", err)
	}
	if list := bob.mustRun("runs", "due"); !strings.Contains(list, "s r soak") || !strings.Contains(list, "prod") {
		t.Errorf("bob's list:\n%s", list)
	}
	if out := bob.mustRun("runs", "resume-due"); !strings.Contains(out, "nothing is due") || sh.tool.c.count() != 0 {
		t.Errorf("not due:\n%s", out)
	}
	time.Sleep(1300 * time.Millisecond)
	out := bob.mustRun("runs", "resume-due")
	if !strings.Contains(out, "1 due: 1 resumed") || sh.tool.c.count() != 1 {
		t.Errorf("due:\n%s (c applied %d times)", out, sh.tool.c.count())
	}
	if out := carol.mustRun("runs", "resume-due"); !strings.Contains(out, "nothing is due") || sh.tool.c.count() != 1 {
		t.Errorf("the second machine:\n%s", out)
	}
	if show := alice.mustRun("runs", "show", firstRunID(t, alice)); strings.Count(show, "alice") == 0 || strings.Count(show, "bob") == 0 {
		t.Errorf("the run is by both of them:\n%s", show)
	}
	alice.noLocalState()
	bob.noLocalState()
	carol.noLocalState()
}
