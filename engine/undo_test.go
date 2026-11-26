package engine

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/store"
)

func names(ss []Step) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name())
	}
	return out
}

func TestUndoOf(t *testing.T) {
	a, ua := &fakeStep{name: "a"}, &fakeStep{name: "un-a"}
	s := Undo(a, ua)
	if UndoOf(s) != Step(ua) {
		t.Error("Undo didn't keep the undo")
	}
	if UndoOf(a) != nil {
		t.Error("a step with no undo has one")
	}
	// Limits and purpose, in either order, keep it, and it keeps them.
	l := Limit(Purpose(s, "why"), Limits{Attempts: 2})
	if UndoOf(l) != Step(ua) || PurposeOf(l) != "why" || LimitsOf(l).Attempts != 2 {
		t.Errorf("wrapping lost something: undo %v purpose %q limits %+v", UndoOf(l), PurposeOf(l), LimitsOf(l))
	}
	l2 := Undo(Limit(a, Limits{Attempts: 3}), ua)
	if LimitsOf(l2).Attempts != 3 || UndoOf(l2) != Step(ua) {
		t.Error("Undo lost the limits")
	}
	// A Manual step carries its own.
	m := &Manual{StepName: "m", Instruction: "do it", Undo: ua}
	if UndoOf(m) != Step(ua) {
		t.Error("a Manual step's Undo isn't seen")
	}
	for name, f := range map[string]func(){
		"no undo":         func() { Undo(a, nil) },
		"a Manual step":   func() { Undo(m, ua) },
		"a Gate":          func() { Undo(&Gate{StepName: "g"}, ua) },
		"a nil undo, too": func() { Undo(s, nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

func TestRevertSteps(t *testing.T) {
	a := Undo(&fakeStep{name: "a"}, &fakeStep{name: "x"})
	b := &fakeStep{name: "b"}
	c := Undo(&fakeStep{name: "c"}, &fakeStep{name: "y"})
	d := Undo(&fakeStep{name: "d"}, &fakeStep{name: "z"})
	undo := Revert([]Step{a, b, c, d}, []string{"a", "b", "c"})
	// Reverse order, only what changed, every name starts with "undo ".
	if got := names(undo); !slices.Equal(got, []string{"undo c", "undo b", "undo a"}) {
		t.Errorf("names = %q", got)
	}
	if _, ok := undo[1].(notUndoneStep); !ok {
		t.Errorf("b has no undo, so its place is a notUndone, not %T", undo[1])
	}
	// The run's order decides, not the process's: steps reordered since the
	// run are undone in the reverse of what the run did.
	if got := names(Revert([]Step{c, b, a}, []string{"a", "b", "c"})); !slices.Equal(got, []string{"undo c", "undo b", "undo a"}) {
		t.Errorf("a reordered process: %q", got)
	}
	// A step the process no longer has is a place that says "not undone".
	gone := Revert([]Step{a}, []string{"a", "gone"})
	if got := names(gone); !slices.Equal(got, []string{"undo gone", "undo a"}) {
		t.Errorf("a step the process lost: %q", got)
	}
	if _, ok := gone[0].(notUndoneStep); !ok {
		t.Errorf("the lost step is %T, not a notUndone", gone[0])
	}
	// A Manual undo keeps asking, and a Gate too.
	m := &Manual{StepName: "tell", Instruction: "tell them"}
	undo = Revert([]Step{Undo(&fakeStep{name: "e"}, m)}, []string{"e"})
	if q, ok := undo[0].(question); !ok || undo[0].Name() != "undo e" {
		t.Errorf("the manual undo is %T named %q", undo[0], undo[0].Name())
	} else if text, gate := q.question(); text != "tell them" || gate {
		t.Errorf("question = %q, %v", text, gate)
	}
	if m.StepName != "tell" {
		t.Error("renaming changed the original")
	}
}

func TestRevertRun(t *testing.T) {
	dir := t.TempDir()
	statePath, auditPath := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	a, b, c := &fakeStep{name: "a"}, &fakeStep{name: "b", done: true}, &fakeStep{name: "c"}
	ua := &fakeStep{name: "ua"}
	process := []Step{Undo(a, ua), Undo(b, &fakeStep{name: "ub"}), c}

	// A run: a and c change something, b was found done, and c has no undo.
	var out bytes.Buffer
	r := &Runner{Steps: process, Options: Options{StatePath: statePath, AuditPath: auditPath}}
	if err := r.Run(context.Background(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	var runID string
	for _, rec := range readAuditAll(t, auditPath) {
		runID = rec.RunID
	}
	ch, err := changesOf(t, auditPath, runID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ch.Changed, []string{"a", "c"}) || len(ch.Failed) != 0 || ch.Reverts != "" {
		t.Fatalf("changes = %+v", ch)
	}
	if _, err := changesOf(t, auditPath, "nope"); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("an unknown run: %v", err)
	}
	if _, err := changesOf(t, filepath.Join(dir, "none.jsonl"), runID); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("no audit log: %v", err)
	}

	// The revert: c has no undo, a is undone, b is left alone.
	undo := Revert(process, ch.Changed)
	// A dry run changes nothing and says what it would undo.
	out.Reset()
	denv := &Env{Out: &out, DryRun: true}
	if err := (&Runner{Steps: undo, Options: Options{Reverts: runID}}).Run(context.Background(), denv); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "not-undone  undo c (it has no undo)") || !strings.Contains(got, "would-apply undo a") || denv.NotUndone != 1 || ua.applies != 0 {
		t.Errorf("dry run (not undone %d):\n%s", denv.NotUndone, got)
	}

	out.Reset()
	env := &Env{Out: &out}
	rv := &Runner{Steps: undo, Options: Options{StatePath: statePath, AuditPath: auditPath, Reverts: runID}}
	if err := rv.Run(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "not-undone  undo c") || !strings.Contains(got, "applied     undo a") || env.NotUndone != 1 {
		t.Errorf("revert:\n%s", got)
	}
	if ua.applies != 1 || ua.checks != 2 { // the dry run checked it too
		t.Errorf("a's undo: %d checks, %d applies", ua.checks, ua.applies)
	}
	// The revert is a run of its own: its start line says what it reverts,
	// and what it undid is its own changes.
	var start auditRecord
	for _, rec := range readAuditAll(t, auditPath) {
		if rec.Run == "start" && rec.Reverts != "" {
			start = rec
		}
	}
	if start.Reverts != runID || start.RunID == runID {
		t.Errorf("start line of the revert: %+v", start)
	}
	rch, err := changesOf(t, auditPath, start.RunID)
	if err != nil || rch.Reverts != runID || !slices.Equal(rch.Changed, []string{"undo a"}) {
		t.Errorf("the revert's changes: %+v, %v", rch, err)
	}
	// The original run's changes are as they were.
	if ch2, _ := changesOf(t, auditPath, runID); !slices.Equal(ch2.Changed, []string{"a", "c"}) {
		t.Errorf("the run's changes after the revert: %+v", ch2)
	}

	// Reverting again finds a undone already: a revert can be repeated.
	out.Reset()
	if err := rv.Run(context.Background(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "skipped     undo a") || ua.applies != 1 {
		t.Errorf("second revert:\n%s", out.String())
	}
}

func TestRevertResume(t *testing.T) {
	dir := t.TempDir()
	statePath, auditPath := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	u1, u2 := &fakeStep{name: "u1"}, &fakeStep{name: "u2", applyErr: errors.New("boom")}
	s1, s2 := Undo(&fakeStep{name: "s1"}, u1), Undo(&fakeStep{name: "s2"}, u2)
	undo := Revert([]Step{s1, s2}, []string{"s1", "s2"})
	opts := Options{StatePath: statePath, AuditPath: auditPath, Reverts: "run-1"}
	err := (&Runner{Steps: undo, Options: opts}).Run(context.Background(), &Env{})
	var se *StepError
	if !errors.As(err, &se) || se.Step != "undo s2" {
		t.Fatalf("the revert should fail at undo s2: %v", err)
	}
	// Resumed: the step that was undone isn't undone again.
	u2.applyErr = nil
	opts.Resume = true
	var out bytes.Buffer
	if err := (&Runner{Steps: undo, Options: opts}).Run(context.Background(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "applied     undo s1") && !strings.Contains(out.String(), "resumed     undo s1") || u1.applies != 1 || u2.applies != 2 {
		t.Errorf("resume:\n%s", out.String())
	}
	// Not as a run, and not as another revert's.
	for name, reverts := range map[string]string{"as a run": "", "as another revert": "run-2"} {
		o := opts
		o.Reverts = reverts
		err := (&Runner{Steps: undo, Options: o}).Run(context.Background(), &Env{})
		var mm *RevertMismatchError
		if !errors.As(err, &mm) {
			t.Errorf("resume %s: %v", name, err)
		}
	}
}

func TestChangesOfCases(t *testing.T) {
	dir := t.TempDir()
	statePath, auditPath := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b", applyErr: errors.New("boom")}
	m := &Manual{StepName: "tell", Instruction: "tell them"}
	g := &Gate{StepName: "confirm", Summary: "go"}
	// A gate and a manual step confirmed, a step applied, a step that fails.
	process := []Step{g, m, a, b}
	env := &Env{In: strings.NewReader("yes\nyes\n")}
	opts := Options{StatePath: statePath, AuditPath: auditPath}
	_ = (&Runner{Steps: process, Options: opts}).Run(context.Background(), env)
	var runID string
	for _, rec := range readAuditAll(t, auditPath) {
		runID = rec.RunID
	}
	ch, err := changesOf(t, auditPath, runID)
	if err != nil {
		t.Fatal(err)
	}
	// The manual step is something a person did; the gate changes nothing;
	// the failed step may have changed something, and isn't undone.
	if !slices.Equal(ch.Changed, []string{"tell", "a"}) || !slices.Equal(ch.Failed, []string{"b"}) {
		t.Errorf("changes = %+v", ch)
	}
	if ch.Result != "failed" {
		t.Errorf("result = %q, want failed", ch.Result)
	}
	// A resume that applies the failed step moves it to what changed, and the
	// steps of the first invocation stay.
	b.applyErr = nil
	opts.Resume = true
	if err := (&Runner{Steps: process, Options: opts}).Run(context.Background(), &Env{}); err != nil {
		t.Fatal(err)
	}
	ch, _ = changesOf(t, auditPath, runID)
	if !slices.Equal(ch.Changed, []string{"tell", "a", "b"}) || len(ch.Failed) != 0 {
		t.Errorf("after the resume: %+v", ch)
	}
	if ch.Result != "ok" {
		t.Errorf("result after the resume = %q, want ok", ch.Result)
	}
}

func TestChangesOfLaterRuns(t *testing.T) {
	dir := t.TempDir()
	statePath, auditPath := filepath.Join(dir, "state.json"), filepath.Join(dir, "audit.jsonl")
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b"}
	process := []Step{a, b}
	run := func() string {
		if err := (&Runner{Steps: process, Options: Options{StatePath: statePath, AuditPath: auditPath}}).Run(context.Background(), &Env{}); err != nil {
			t.Fatal(err)
		}
		var id string
		for _, rec := range readAuditAll(t, auditPath) {
			id = rec.RunID
		}
		return id
	}
	r1 := run() // changes a and b
	r2 := run() // finds both done: changes nothing
	a.done = false
	r3 := run() // changes a again
	ch, err := changesOf(t, auditPath, r1)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Later) != 1 || ch.Later[0].ID != r3 || !slices.Equal(ch.Later[0].Steps, []string{"a"}) {
		t.Errorf("later runs of the first: %+v (the second, %s, changed nothing)", ch.Later, r2)
	}
	if ch, _ := changesOf(t, auditPath, r3); len(ch.Later) != 0 {
		t.Errorf("the last run has later runs: %+v", ch.Later)
	}
	if ch, _ := changesOf(t, auditPath, r2); len(ch.Later) != 0 || len(ch.Changed) != 0 {
		t.Errorf("the second run: %+v", ch)
	}
}

// changesOf reads the audit log file at path.
func changesOf(t *testing.T, path, runID string) (*RunChanges, error) {
	t.Helper()
	return ChangesOf(t.Context(), store.Files("", path).Audit(), runID)
}
