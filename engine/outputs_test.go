package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/store"
)

// outStep sets output "id" when applied, or from Check when already done
// (as a step re-deriving its output should), and reads the outputs named in
// needs in both phases.
type outStep struct {
	name    string
	id      string // the value Apply produces
	done    bool
	needs   [][2]string // step, key
	got     []string    // the values read, in Apply
	applies int
}

func (s *outStep) Name() string { return s.name }

func (s *outStep) read(env *Env) ([]string, error) {
	var vals []string
	for _, n := range s.needs {
		v, err := env.Output(n[0], n[1])
		if err != nil {
			return nil, err
		}
		vals = append(vals, v)
	}
	return vals, nil
}

func (s *outStep) Check(_ context.Context, env *Env) (bool, error) {
	if _, err := s.read(env); err != nil {
		return false, err
	}
	if s.done {
		env.SetOutput("id", s.id)
	}
	return s.done, nil
}

func (s *outStep) Apply(_ context.Context, env *Env) error {
	vals, err := s.read(env)
	if err != nil {
		return err
	}
	s.got, s.applies = vals, s.applies+1
	if s.id != "" {
		env.SetOutput("id", s.id)
	}
	s.done = true
	return nil
}

func TestOutputsPassBetweenSteps(t *testing.T) {
	create := &outStep{name: "create", id: "db-42"}
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	if err := runner(t, create, use).Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if len(use.got) != 1 || use.got[0] != "db-42" {
		t.Errorf("use got %v, want [db-42]", use.got)
	}
}

func TestResumeKeepsOutputs(t *testing.T) {
	create := &outStep{name: "create", id: "db-42"}
	broken := &fakeStep{name: "broken", applyErr: errors.New("boom")}
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	r := runner(t, create, broken, use)
	if err := r.Run(t.Context(), &Env{}); err == nil {
		t.Fatal("want the first run to fail")
	}

	broken.applyErr = nil
	create.id = "a-new-one" // must not be used: create is resumed, not run
	r.Resume = true
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if create.applies != 1 || len(use.got) != 1 || use.got[0] != "db-42" {
		t.Errorf("create applied %d times, use got %v; want 1 and [db-42]", create.applies, use.got)
	}
	wantResults(t, r, Applied, Failed, Resumed, Applied, Applied)
}

// A fresh run skips a done step after its Check, which sets the output again.
func TestSkippedStepReDerivesOutputs(t *testing.T) {
	create := &outStep{name: "create", id: "db-42", done: true}
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	r := runner(t, create, use)
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if create.applies != 0 || len(use.got) != 1 || use.got[0] != "db-42" {
		t.Errorf("create applied %d times, use got %v", create.applies, use.got)
	}
	wantResults(t, r, Skipped, Applied)
}

func TestMissingOutput(t *testing.T) {
	create := &outStep{name: "create"} // sets no output
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	r := runner(t, create, use)
	err := r.Run(t.Context(), &Env{})
	stepErr, ok := errors.AsType[*StepError](err)
	if !ok || stepErr.Step != "use" || stepErr.Phase != "check" || !errors.Is(err, ErrNoOutput) {
		t.Fatalf("err = %v, want use's check to fail for a missing output", err)
	}
	if want := `step "create" has not set output "id"`; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to name the step and key: %s", err, want)
	}
	wantResults(t, r, Applied, Failed)
}

// Output values go to the state file while a resume may need them, and
// nowhere else: not the audit log, not the output. A run that finishes
// drops them, which is also why they must never be secret values.
func TestOutputsInStateUntilSuccess(t *testing.T) {
	create := &outStep{name: "create", id: "value-xyzzy"}
	broken := &fakeStep{name: "broken", applyErr: errors.New("boom")}
	r := runner(t, create, broken)
	var out bytes.Buffer
	if err := r.Run(t.Context(), &Env{Out: &out}); err == nil {
		t.Fatal("want the first run to fail")
	}
	if stateFile := readFile(t, r.StatePath); !strings.Contains(stateFile, `{"step":"create","key":"id","value":"value-xyzzy"}`) {
		t.Errorf("a failed run's state lacks the output:\n%s", stateFile)
	}

	broken.applyErr = nil
	r.Resume = true
	if err := r.Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if stateFile := readFile(t, r.StatePath); strings.Contains(stateFile, "xyzzy") || strings.Contains(stateFile, "outputs") {
		t.Errorf("a finished run's state keeps outputs:\n%s", stateFile)
	}
	if strings.Contains(readFile(t, r.AuditPath), "xyzzy") || strings.Contains(out.String(), "xyzzy") {
		t.Errorf("an output value leaked:\naudit:\n%s\noutput:\n%s", readFile(t, r.AuditPath), out.String())
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Any string round-trips through the state file, such as a Linux file name
// that isn't valid UTF-8, in a key or a value.
func TestOutputsAnyBytes(t *testing.T) {
	values := map[string]string{
		"name":       "bad\xff\xfebytes.txt",
		"bad\xffkey": "fine",
		"nul":        "a\x00b",
		"lines":      "one\ntwo",
		"empty":      "",
		"separator":  "a\u2028b",
	}
	set := &setAll{values: values}
	broken := &fakeStep{name: "broken", applyErr: errors.New("boom")}
	check := &readAll{keys: values}
	r := runner(t, set, broken, check)
	if err := r.Run(t.Context(), &Env{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want broken to fail (the state save must not)", err)
	}
	wantResults(t, r, Applied, Failed)

	broken.applyErr = nil
	r.Resume = true
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if set.applies != 1 {
		t.Errorf("set applied %d times, want 1", set.applies)
	}
	for k, want := range values {
		if got := check.got[k]; got != want {
			t.Errorf("output %q = %q, want %q", k, got, want)
		}
	}
}

type setAll struct {
	values  map[string]string
	applies int
}

func (*setAll) Name() string                              { return "set" }
func (*setAll) Check(context.Context, *Env) (bool, error) { return false, nil }
func (s *setAll) Apply(_ context.Context, env *Env) error {
	s.applies++
	for k, v := range s.values {
		env.SetOutput(k, v)
	}
	return nil
}

type readAll struct {
	keys map[string]string
	got  map[string]string
}

func (*readAll) Name() string                              { return "read" }
func (*readAll) Check(context.Context, *Env) (bool, error) { return false, nil }
func (s *readAll) Apply(_ context.Context, env *Env) error {
	s.got = map[string]string{}
	for k := range s.keys {
		v, err := env.Output("set", k)
		if err != nil {
			return err
		}
		s.got[k] = v
	}
	return nil
}

// A crash during a state write leaves a temporary copy, which can hold
// outputs; the next run removes it.
func TestStaleStateTempsRemoved(t *testing.T) {
	r := runner(t, &fakeStep{name: "only"})
	stale := r.StatePath + ".tmp123456"
	if err := os.WriteFile(stale, []byte(`{"outputs":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(r.StatePath), "unrelated.tmp1")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale temp file still there: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("an unrelated file was removed: %v", err)
	}
}

func TestOutputsOnNilEnv(t *testing.T) {
	var env *Env
	env.SetOutput("k", "v") // no panic
	if _, err := env.Output("s", "k"); !errors.Is(err, ErrNoOutput) {
		t.Errorf("err = %v, want ErrNoOutput", err)
	}
}

// A step that ran but didn't set the output gets a hint, which points at
// the usual cause: a Check that reports done without setting it.
func TestMissingOutputOfStepThatRan(t *testing.T) {
	setter := &outStep{name: "setter", done: true} // sets only "id"
	use := &outStep{name: "use", needs: [][2]string{{"setter", "other"}}}
	err := runner(t, setter, use).Run(t.Context(), &Env{})
	if err == nil || !strings.Contains(err.Error(), "it ran, so") {
		t.Errorf("err = %v, want the hint", err)
	}
	// The same after a resume, for a step it skips.
	broken := &fakeStep{name: "broken", applyErr: errors.New("boom")}
	r := runner(t, &outStep{name: "setter", id: "x"}, broken, &outStep{name: "use", needs: [][2]string{{"setter", "other"}}})
	if err := r.Run(t.Context(), &Env{}); err == nil {
		t.Fatal("want the first run to fail")
	}
	broken.applyErr, r.Resume = nil, true
	if err := r.Run(t.Context(), &Env{}); err == nil || !strings.Contains(err.Error(), "it ran, so") {
		t.Errorf("after resume: err = %v, want the hint", err)
	}

	use = &outStep{name: "use", needs: [][2]string{{"later", "id"}}}
	err = runner(t, use, &outStep{name: "later", id: "x"}).Run(t.Context(), &Env{})
	if err == nil || strings.Contains(err.Error(), "it ran") {
		t.Errorf("err = %v, want no hint for a step that hasn't run", err)
	}
}

func TestStepNameMustBeUTF8(t *testing.T) {
	err := runner(t, &fakeStep{name: "bad\xff"}).Run(t.Context(), &Env{})
	if err == nil || !strings.Contains(err.Error(), "not valid UTF-8") {
		t.Errorf("err = %v", err)
	}
}

func TestDryRunOutputs(t *testing.T) {
	done := &outStep{name: "existing", id: "db-1", done: true}
	create := &outStep{name: "create", id: "db-42"}
	useDone := &outStep{name: "use-existing", needs: [][2]string{{"existing", "id"}}}
	useNew := &outStep{name: "use-new", needs: [][2]string{{"create", "id"}}}
	last := &fakeStep{name: "last"}
	var out bytes.Buffer
	env := &Env{Out: &out, DryRun: true}
	if err := runner(t, done, create, useDone, useNew, last).Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	// The unknown counts: it can't be known not to change anything.
	if env.WouldChange != 4 {
		t.Errorf("WouldChange = %d, want 4", env.WouldChange)
	}
	want := "would-skip  existing\n" +
		"would-apply create\n" +
		"would-apply use-existing\n" +
		`unknown     use-new (step "create" has not set output "id" yet)` + "\n" +
		"would-apply last\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// A gate's plan checks later steps as themselves, so their outputs and
// reads work as in the run.
func TestGatePlanSeesOutputs(t *testing.T) {
	create := &outStep{name: "create", id: "db-42", done: true}
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	var prompt bytes.Buffer
	r := runner(t, create, &Gate{StepName: "go"}, use)
	if err := r.Run(t.Context(), &Env{Prompt: &prompt, In: strings.NewReader("yes\n")}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt.String(), "would-apply use") || len(use.got) != 1 {
		t.Errorf("prompt:\n%s\nuse got %v", prompt.String(), use.got)
	}
}

func TestResumeAfterProcessChange(t *testing.T) {
	first, broken := &fakeStep{name: "first"}, &fakeStep{name: "broken", applyErr: errors.New("boom")}
	r := runner(t, first, broken)
	r.Version = "1"
	if err := r.Run(t.Context(), &Env{}); err == nil {
		t.Fatal("want the first run to fail")
	}
	broken.applyErr = nil
	recs := readAudit(t, r.AuditPath)
	started := recs[0].Process
	if started == "" || recs[1].Process != started {
		t.Fatalf("audit process fields: %q, %q", recs[0].Process, recs[1].Process)
	}

	// Unchanged: resumes.
	r.Resume = true
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string]func(*Runner){
		"a step added":    func(r *Runner) { r.Steps = append(r.Steps, &fakeStep{name: "new"}) },
		"steps reordered": func(r *Runner) { r.Steps[0], r.Steps[1] = r.Steps[1], r.Steps[0] },
		"version changed": func(r *Runner) { r.Version = "2" },
		"a step renamed":  func(r *Runner) { r.Steps[1] = &fakeStep{name: "fixed"} },
	} {
		t.Run(name, func(t *testing.T) {
			first, broken := &fakeStep{name: "first"}, &fakeStep{name: "broken", applyErr: errors.New("boom")}
			r := runner(t, first, broken)
			r.Version = "1"
			if err := r.Run(t.Context(), &Env{}); err == nil {
				t.Fatal("want the first run to fail")
			}
			broken.applyErr = nil
			change(r)
			r.Resume = true
			err := r.Run(t.Context(), &Env{})
			changed, ok := errors.AsType[*ChangedError](err)
			if !ok || !errors.Is(err, ErrChanged) || changed.Started == changed.Now || changed.Started == "" {
				t.Fatalf("err = %v, want a *ChangedError with both fingerprints", err)
			}
			if first.checks != 1 {
				t.Error("a refused resume checked a step")
			}

			var prompt bytes.Buffer
			r.AllowChanged = true
			if err := r.Run(t.Context(), &Env{Prompt: &prompt}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(prompt.String(), "warning: the process changed") {
				t.Errorf("no warning:\n%s", prompt.String())
			}
			recs := readAudit(t, r.AuditPath)
			if last := recs[len(recs)-1]; last.Process == recs[0].Process {
				t.Error("the audit records the old process after the change")
			}
		})
	}
}

// A run started before fingerprints were recorded resumes with a warning.
func TestResumeWithoutRecordedProcess(t *testing.T) {
	r := runner(t, &fakeStep{name: "first"})
	if err := saveState(t.Context(), store.Files(r.StatePath, ""), state{RunID: "old", Completed: []string{}}); err != nil {
		t.Fatal(err)
	}
	r.Resume = true
	var prompt bytes.Buffer
	if err := r.Run(t.Context(), &Env{Prompt: &prompt}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt.String(), "didn't record its process") {
		t.Errorf("no warning:\n%s", prompt.String())
	}
}

// In a gate's plan, an output a step's Check sets is that step's, so a
// later step in the plan can read it.
func TestGatePlanPassesOutputs(t *testing.T) {
	existing := &outStep{name: "existing", id: "db-1", done: true}
	use := &outStep{name: "use", needs: [][2]string{{"existing", "id"}}}
	var prompt bytes.Buffer
	r := runner(t, &Gate{StepName: "go"}, existing, use)
	if err := r.Run(t.Context(), &Env{Prompt: &prompt, In: strings.NewReader("no\n")}); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v", err)
	}
	if want := "    would-skip  existing\n    would-apply use\n"; !strings.Contains(prompt.String(), want) {
		t.Errorf("plan:\n%s\nwant it to contain:\n%s", prompt.String(), want)
	}
}

// After a resume allowed past a change, the run belongs to the new
// process: resuming it again needs no --allow-changed.
func TestAllowedChangeIsRecorded(t *testing.T) {
	broken := &fakeStep{name: "broken", applyErr: errors.New("boom")}
	r := runner(t, &fakeStep{name: "first"}, broken)
	r.Version = "1"
	if err := r.Run(t.Context(), &Env{}); err == nil {
		t.Fatal("want the first run to fail")
	}
	r.Version, r.Resume, r.AllowChanged = "2", true, true
	if err := r.Run(t.Context(), &Env{}); err == nil {
		t.Fatal("want the step to fail again")
	}
	r.AllowChanged = false
	broken.applyErr = nil
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatalf("resume after an allowed change: %v", err)
	}
}

// An error or a param with bytes that aren't valid UTF-8 still gets its
// audit line, with U+FFFD in their place.
func TestAuditKeepsInvalidUTF8(t *testing.T) {
	r := runner(t, &fakeStep{name: "s", applyErr: &os.PathError{Op: "open", Path: "bad\xffname", Err: os.ErrNotExist}})
	r.Params = map[string]string{"file": "x\xfey"}
	err := r.Run(t.Context(), &Env{})
	if err == nil || strings.Contains(err.Error(), "jsontext") {
		t.Fatalf("err = %v, want only the step's error", err)
	}
	recs := wantResults(t, r, Failed)
	if !strings.Contains(recs[0].Error, "bad\ufffdname") || recs[0].Params["file"] != "x\ufffdy" {
		t.Errorf("audit record: %+v", recs[0])
	}
	if !strings.Contains(readFile(t, r.StatePath), "x\ufffdy") {
		t.Errorf("state: %s", readFile(t, r.StatePath))
	}
}

func TestOutputsAndParamsCopies(t *testing.T) {
	var seen map[string]map[string]string
	var params map[string]string
	peek := &peekStep{f: func(env *Env) {
		seen, params = env.Outputs(), env.Params()
		seen["create"]["id"] = "changed"
		params["name"] = "changed"
	}}
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	r := runner(t, &outStep{name: "create", id: "db-42"}, peek, use)
	r.Params = map[string]string{"name": "acme"}
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if seen["create"]["id"] != "changed" || params["name"] != "changed" {
		t.Fatal("peek didn't run")
	}
	if len(use.got) != 1 || use.got[0] != "db-42" {
		t.Errorf("use got %v: changing Outputs' copy changed the run's outputs", use.got)
	}
	if r.Params["name"] != "acme" {
		t.Error("changing Params' copy changed the run's params")
	}
	var nilEnv *Env
	if len(nilEnv.Outputs()) != 0 || len(nilEnv.Params()) != 0 {
		t.Error("nil Env has outputs or params")
	}
}

// peekStep calls f in Apply.
type peekStep struct{ f func(*Env) }

func (*peekStep) Name() string                              { return "peek" }
func (*peekStep) Check(context.Context, *Env) (bool, error) { return false, nil }
func (p *peekStep) Apply(_ context.Context, env *Env) error {
	p.f(env)
	return nil
}
