package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/store"
)

// fakeStep is done once applied, or from the start when done is set.
type fakeStep struct {
	name     string
	done     bool
	checkErr error
	applyErr error
	checks   int
	applies  int
}

func (f *fakeStep) Name() string { return f.name }

func (f *fakeStep) Check(_ context.Context, _ *Env) (bool, error) {
	f.checks++
	return f.done, f.checkErr
}

func (f *fakeStep) Apply(_ context.Context, _ *Env) error {
	f.applies++
	if f.applyErr != nil {
		return f.applyErr
	}
	f.done = true
	return nil
}

func steps(fs ...*fakeStep) []Step {
	out := make([]Step, len(fs))
	for i, f := range fs {
		out[i] = f
	}
	return out
}

// readAudit returns the step lines of the audit log at path.
func readAudit(t *testing.T, path string) []auditRecord {
	t.Helper()
	var steps []auditRecord
	for _, rec := range readAuditAll(t, path) {
		if rec.Run == "" {
			steps = append(steps, rec)
		}
	}
	return steps
}

// readAuditAll returns every line of the audit log at path.
func readAuditAll(t *testing.T, path string) []auditRecord {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var recs []auditRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec auditRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("audit line %q: %v", sc.Text(), err)
		}
		recs = append(recs, rec)
	}
	return recs
}

func results(recs []auditRecord) []Result {
	var out []Result
	for _, r := range recs {
		out = append(out, r.Result)
	}
	return out
}

func TestRun(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name        string
		steps       []*fakeStep
		dryRun      bool
		wantErr     error  // matched with errors.Is
		wantFailed  string // StepError.Step
		wantAudit   []Result
		wantApplies []int
		wantChecks  []int
	}{
		{
			name:        "skips steps that are done",
			steps:       []*fakeStep{{name: "a", done: true}, {name: "b"}},
			wantAudit:   []Result{Skipped, Applied},
			wantApplies: []int{0, 1},
			wantChecks:  []int{1, 1},
		},
		{
			name:        "stops at apply error",
			steps:       []*fakeStep{{name: "a"}, {name: "b", applyErr: boom}, {name: "c"}},
			wantErr:     boom,
			wantFailed:  "b",
			wantAudit:   []Result{Applied, Failed},
			wantApplies: []int{1, 1, 0},
			wantChecks:  []int{1, 1, 0},
		},
		{
			name:        "stops at check error without applying",
			steps:       []*fakeStep{{name: "a", checkErr: boom}, {name: "b"}},
			wantErr:     boom,
			wantFailed:  "a",
			wantAudit:   []Result{Failed},
			wantApplies: []int{0, 0},
			wantChecks:  []int{1, 0},
		},
		{
			name:        "dry run never applies",
			steps:       []*fakeStep{{name: "a", done: true}, {name: "b"}, {name: "c"}},
			dryRun:      true,
			wantApplies: []int{0, 0, 0},
			wantChecks:  []int{1, 1, 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			r := &Runner{Steps: steps(tt.steps...), Options: Options{
				StatePath: filepath.Join(dir, "state.json"),
				AuditPath: filepath.Join(dir, "audit.jsonl"),
			}}
			var out bytes.Buffer
			err := r.Run(t.Context(), &Env{Out: &out, DryRun: tt.dryRun})

			if tt.wantErr == nil && err != nil {
				t.Fatalf("Run: %v", err)
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Run error = %v, want %v", err, tt.wantErr)
				}
				se, ok := errors.AsType[*StepError](err)
				if !ok || se.Step != tt.wantFailed {
					t.Fatalf("failed step = %+v, want %q", se, tt.wantFailed)
				}
			}
			for i, f := range tt.steps {
				if f.applies != tt.wantApplies[i] || f.checks != tt.wantChecks[i] {
					t.Errorf("step %s: checks=%d applies=%d, want checks=%d applies=%d",
						f.name, f.checks, f.applies, tt.wantChecks[i], tt.wantApplies[i])
				}
			}

			if tt.dryRun {
				for _, p := range []string{r.StatePath, r.AuditPath} {
					if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("dry run wrote %s", filepath.Base(p))
					}
				}
				want := "would-skip  a\nwould-apply b\nwould-apply c\n"
				if out.String() != want {
					t.Errorf("dry run output:\n%s\nwant:\n%s", out.String(), want)
				}
				return
			}
			if got := results(readAudit(t, r.AuditPath)); !slices.Equal(got, tt.wantAudit) {
				t.Errorf("audit = %v, want %v", got, tt.wantAudit)
			}
		})
	}
}

func TestResumeAfterFailure(t *testing.T) {
	dir := t.TempDir()
	a, b, c := &fakeStep{name: "a"}, &fakeStep{name: "b", applyErr: errors.New("boom")}, &fakeStep{name: "c"}
	opts := Options{StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl")}

	r := &Runner{Steps: steps(a, b, c), Options: opts}
	if err := r.Run(t.Context(), &Env{}); err == nil {
		t.Fatal("first run: want error")
	}

	// Simulate an outside change that makes a look undone again: resume must
	// trust the state file and not re-check or re-apply a.
	a.done = false
	b.applyErr = nil
	opts.Resume = true
	r = &Runner{Steps: steps(a, b, c), Options: opts}

	// A dry-run resume shows the resume plan and touches nothing.
	var out bytes.Buffer
	if err := r.Run(t.Context(), &Env{Out: &out, DryRun: true}); err != nil {
		t.Fatalf("dry-run resume: %v", err)
	}
	if want := "resumed     a\nwould-apply b\nwould-apply c\n"; out.String() != want {
		t.Errorf("dry-run resume output:\n%s\nwant:\n%s", out.String(), want)
	}
	if b.applies != 1 || c.applies != 0 {
		t.Fatal("dry-run resume applied a step")
	}
	b.checks, c.checks = 0, 0

	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatalf("resume: %v", err)
	}

	if a.checks != 1 || a.applies != 1 {
		t.Errorf("a: checks=%d applies=%d, want 1/1 (resumed, not rerun)", a.checks, a.applies)
	}
	if b.applies != 2 || c.applies != 1 {
		t.Errorf("b applies=%d c applies=%d, want 2/1", b.applies, c.applies)
	}

	recs := readAudit(t, opts.AuditPath)
	want := []Result{Applied, Failed, Resumed, Applied, Applied}
	if got := results(recs); !slices.Equal(got, want) {
		t.Fatalf("audit = %v, want %v", got, want)
	}
	if recs[0].RunID != recs[4].RunID {
		t.Errorf("resume changed run id: %s -> %s", recs[0].RunID, recs[4].RunID)
	}

	st, err := loadState(t.Context(), store.Files(opts.StatePath, ""))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Completed, []string{"a", "b", "c"}) {
		t.Errorf("state completed = %v", st.Completed)
	}
}

func TestFreshRunResetsState(t *testing.T) {
	dir := t.TempDir()
	opts := Options{StatePath: filepath.Join(dir, "state.json")}
	a := &fakeStep{name: "a"}
	if err := (&Runner{Steps: steps(a), Options: opts}).Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	// Without Resume, a is checked again rather than trusted from state.
	if err := (&Runner{Steps: steps(a), Options: opts}).Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if a.checks != 2 || a.applies != 1 {
		t.Errorf("a: checks=%d applies=%d, want 2/1", a.checks, a.applies)
	}
}

func TestAuditLogIsAppendOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	prior := []byte(`{"note":"written by someone else"}` + "\n")
	if err := os.WriteFile(path, prior, 0o644); err != nil {
		t.Fatal(err)
	}

	fixed := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	var snapshots [][]byte
	for range 2 {
		r := &Runner{Steps: steps(&fakeStep{name: "a"}, &fakeStep{name: "b", done: true}),
			Options: Options{AuditPath: path}, now: func() time.Time { return fixed }}
		if err := r.Run(t.Context(), &Env{}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, data)
	}

	if !bytes.HasPrefix(snapshots[0], prior) {
		t.Fatal("first run rewrote existing audit content")
	}
	if !bytes.HasPrefix(snapshots[1], snapshots[0]) {
		t.Fatal("second run rewrote earlier audit content")
	}
	if n := strings.Count(string(snapshots[1]), "\n"); n != 9 {
		t.Errorf("audit lines = %d, want 9 (1 prior + start, 2 steps and end per run)", n)
	}
	var rec auditRecord
	last := bytes.TrimSpace(snapshots[1][len(snapshots[0]):])
	lines := bytes.Split(last, []byte("\n"))
	if err := json.Unmarshal(lines[1], &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Step != "a" || rec.Result != Applied || !rec.Time.Equal(fixed) || rec.RunID == "" {
		t.Errorf("audit record = %+v", rec)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name string
		r    Runner
		want string
	}{
		{"duplicate names", Runner{Steps: steps(&fakeStep{name: "a"}, &fakeStep{name: "a"})}, "duplicate step name"},
		{"empty name", Runner{Steps: steps(&fakeStep{})}, "empty name"},
		{"resume without state", Runner{Options: Options{Resume: true}}, "state file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.r.Run(t.Context(), nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestRunStopsOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a := &fakeStep{name: "a"}
	if err := (&Runner{Steps: steps(a)}).Run(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if a.checks != 0 {
		t.Error("step ran after cancel")
	}
}

func TestResumeWithoutState(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		r := &Runner{Steps: steps(&fakeStep{name: "a"}),
			Options: Options{StatePath: filepath.Join(t.TempDir(), "state.json"), Resume: true}}
		if err := r.Run(t.Context(), &Env{DryRun: dryRun}); !errors.Is(err, ErrNoPreviousRun) {
			t.Errorf("dryRun=%v: err = %v, want ErrNoPreviousRun", dryRun, err)
		}
	}
}

// blockingStep signals started from Apply and waits for release.
type blockingStep struct {
	started, release chan struct{}
}

func (*blockingStep) Name() string                              { return "block" }
func (*blockingStep) Check(context.Context, *Env) (bool, error) { return false, nil }
func (b *blockingStep) Apply(context.Context, *Env) error {
	close(b.started)
	<-b.release
	return nil
}

func TestConcurrentRunIsLocked(t *testing.T) {
	opts := Options{StatePath: filepath.Join(t.TempDir(), "state.json")}
	b := &blockingStep{started: make(chan struct{}), release: make(chan struct{})}
	first := make(chan error, 1)
	go func() { first <- (&Runner{Steps: []Step{b}, Options: opts}).Run(t.Context(), nil) }()
	<-b.started

	a := &fakeStep{name: "a"}
	if err := (&Runner{Steps: steps(a), Options: opts}).Run(t.Context(), nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("second run: err = %v, want ErrLocked", err)
	}
	if a.checks != 0 {
		t.Error("locked-out run checked a step")
	}
	// A dry run only reads, so it doesn't need the lock.
	if err := (&Runner{Steps: steps(a), Options: opts}).Run(t.Context(), &Env{DryRun: true}); err != nil {
		t.Fatalf("dry run during a run: %v", err)
	}

	close(b.release)
	if err := <-first; err != nil {
		t.Fatalf("first run: %v", err)
	}
	if err := (&Runner{Steps: steps(a), Options: opts}).Run(t.Context(), nil); err != nil {
		t.Fatalf("run after release: %v", err)
	}
}

func TestAuditRecordsParams(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	params := map[string]string{"name": "alice", "role": "app"}
	r := &Runner{Steps: steps(&fakeStep{name: "a"}), Options: Options{AuditPath: path, Params: params}}
	if err := r.Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	r = &Runner{Steps: steps(&fakeStep{name: "b"}), Options: Options{AuditPath: path}}
	if err := r.Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	recs := readAudit(t, path)
	if !maps.Equal(recs[0].Params, params) {
		t.Errorf("params = %v, want %v", recs[0].Params, params)
	}
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	// Each run writes a start line, its step and an end line.
	if !strings.Contains(lines[1], `"params":{"name":"alice","role":"app"}`) {
		t.Errorf("params not written in sorted key order: %s", lines[1])
	}
	if strings.Contains(lines[4], "params") {
		t.Errorf("run without params wrote a params field: %s", lines[4])
	}
}

func TestTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	var seen string
	step := &peekStep{f: func(env *Env) { seen = env.Target() }}
	r := &Runner{Steps: []Step{step}, Options: Options{AuditPath: path, Target: "prod"}}
	if err := r.Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if seen != "prod" {
		t.Errorf("env.Target() = %q in a step", seen)
	}
	r = &Runner{Steps: steps(&fakeStep{name: "b"}), Options: Options{AuditPath: path}}
	if err := r.Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	recs := readAudit(t, path)
	if recs[0].Target != "prod" || recs[1].Target != "" {
		t.Errorf("targets = %q, %q; want prod, none", recs[0].Target, recs[1].Target)
	}
	if (*Env)(nil).Target() != "" {
		t.Error("nil Env has a target")
	}
}

// Each invocation of a run writes a start line, with who started it, and
// an end line, with how it ended; a resume keeps the run's ID. A dry run
// writes neither.
func TestAuditStartAndEnd(t *testing.T) {
	broken := &fakeStep{name: "b", applyErr: errors.New("boom")}
	r := runner(t, &fakeStep{name: "a"}, broken)
	if err := r.Run(t.Context(), &Env{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(t.Context(), nil); err == nil {
		t.Fatal("want a failure")
	}
	broken.applyErr = nil
	r.Resume = true
	if err := r.Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	var got []string
	recs := readAuditAll(t, r.AuditPath)
	for _, rec := range recs {
		got = append(got, fmt.Sprintf("%s%s:%s:%v:%q", rec.Run, rec.Step, rec.Result, rec.Resume, rec.Error))
		if rec.RunID != recs[0].RunID {
			t.Errorf("run IDs differ: %s, %s", rec.RunID, recs[0].RunID)
		}
	}
	want := []string{
		`start::false:""`, `a:applied:false:""`, `b:failed:false:"boom"`, `end:failed:false:"step \"b\": apply: boom"`,
		`start::true:""`, `a:resumed:false:""`, `b:applied:false:""`, `end:ok:false:""`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if recs[0].User == "" || recs[0].User != Operator() {
		t.Errorf("start line user %q, want %q", recs[0].User, Operator())
	}
}

// Started is called once a run holds its lock, and not by a run that
// finds the lock held.
func TestStarted(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	var started int
	r := &Runner{Steps: []Step{&fakeStep{name: "x"}}, Options: Options{StatePath: state, Started: func() { started++ }}}
	if err := r.Run(t.Context(), &Env{}); err != nil || started != 1 {
		t.Fatalf("err %v, started %d times", err, started)
	}
	lock, err := LockState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := r.Run(t.Context(), &Env{}); !errors.Is(err, ErrLocked) || started != 1 {
		t.Errorf("locked: err %v, started %d times", err, started)
	}
}
