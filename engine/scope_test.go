package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// paramStep records the Params and the Target it saw when applied.
type paramStep struct {
	name   string
	params map[string]string
	target string
	done   bool
}

func (p *paramStep) Name() string { return p.name }
func (p *paramStep) Check(context.Context, *Env) (bool, error) {
	return p.done, nil
}
func (p *paramStep) Apply(_ context.Context, env *Env) error {
	p.params, p.target, p.done = env.Params(), env.Target(), true
	return nil
}

func stepNames(ss []Step) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name())
	}
	return out
}

// Scope renames the steps, and a scoped list runs, resumes and skips like any.
func TestScopeRenamesAndRuns(t *testing.T) {
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b"}
	inner := Scope("standby", "db replica rebuild", "1", nil, steps(a, b))
	if got := stepNames(inner); !slices.Equal(got, []string{"standby/a", "standby/b"}) {
		t.Fatalf("names are %v", got)
	}
	first := &fakeStep{name: "first"}
	r := runner(t, append([]Step{first}, inner...)...)
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if a.applies != 1 || b.applies != 1 {
		t.Errorf("applies %d %d", a.applies, b.applies)
	}
	// A second run finds everything done.
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if a.applies != 1 || b.applies != 1 {
		t.Errorf("a rerun applied again: %d %d", a.applies, b.applies)
	}
}

// A failure inside the inner process is continued by a resume of the outer one,
// from the step that failed.
func TestScopeResumeContinuesInsideTheInner(t *testing.T) {
	a, b := &fakeStep{name: "a"}, &fakeStep{name: "b", applyErr: errors.New("boom")}
	r := runner(t, Scope("standby", "p", "1", nil, steps(a, b))...)
	err := r.Run(t.Context(), &Env{})
	var se *StepError
	if !errors.As(err, &se) || se.Step != "standby/b" {
		t.Fatalf("err = %v", err)
	}
	b.applyErr = nil
	r.Resume = true
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if a.checks != 1 || a.applies != 1 || b.applies != 2 { // a is resumed, not checked again
		t.Errorf("a checks %d applies %d, b applies %d", a.checks, a.applies, b.applies)
	}
}

// A step reads an earlier step of its own process by the name it knows, and a
// step outside the scope can't see it by that name.
func TestScopeOutputsUseTheProcessNames(t *testing.T) {
	create := &outStep{name: "create", id: "db-42"}
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	if err := runner(t, Scope("standby", "p", "1", nil, []Step{create, use})...).Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if len(use.got) != 1 || use.got[0] != "db-42" {
		t.Errorf("use got %v", use.got)
	}
	// Outside the scope the full name is the name.
	outside := &outStep{name: "outside", needs: [][2]string{{"create", "id"}}}
	create2 := &outStep{name: "create", id: "x"}
	err := runner(t, append(Scope("standby", "p", "1", nil, []Step{create2}), outside)...).Run(t.Context(), &Env{})
	if !errors.Is(err, ErrNoOutput) {
		t.Errorf("a step outside the scope read the inner's output by its short name: %v", err)
	}
	reader := &outStep{name: "reader", needs: [][2]string{{"standby/create", "id"}}}
	create3 := &outStep{name: "create", id: "y"}
	if err := runner(t, append(Scope("standby", "p", "1", nil, []Step{create3}), reader)...).Run(t.Context(), &Env{}); err != nil || reader.got[0] != "y" {
		t.Errorf("by its full name: %v %v", err, reader.got)
	}
}

// Inside a scope Params are the values the inner process was given; the target
// is the run's.
func TestScopeParamsAndTarget(t *testing.T) {
	in := &paramStep{name: "in"}
	out := &paramStep{name: "out"}
	r := runner(t, append(Scope("standby", "p", "1", map[string]string{"host": "db2"}, []Step{in}), out)...)
	r.Params, r.Target = map[string]string{"standby": "db2", "region": "eu"}, "prod"
	if err := r.Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if in.params["host"] != "db2" || len(in.params) != 1 || in.target != "prod" {
		t.Errorf("the inner saw %v on %q", in.params, in.target)
	}
	if out.params["region"] != "eu" {
		t.Errorf("a step outside saw %v", out.params)
	}
}

// Manual steps and gates inside a scope still ask, under their new names, and
// limits, purposes and undos are kept.
func TestScopeKeepsWhatAStepIs(t *testing.T) {
	m := &Manual{StepName: "page", Instruction: "page the team"}
	g := &Gate{StepName: "go", Summary: "go?"}
	lim := Limit(&fakeStep{name: "slow"}, Limits{Attempts: 3})
	u := Undo(&fakeStep{name: "u"}, &fakeStep{name: "undo-u", done: true})
	sc := Scope("x", "p", "1", nil, []Step{m, g, lim, Purpose(u, "why")})
	if _, ok := sc[0].(question); !ok || sc[0].Name() != "x/page" {
		t.Errorf("the manual step: %T %s", sc[0], sc[0].Name())
	}
	if q, ok := sc[1].(question); !ok {
		t.Errorf("the gate: %T", sc[1])
	} else if _, gate := q.question(); !gate {
		t.Error("the gate is not a gate")
	}
	if LimitsOf(sc[2]).Attempts != 3 {
		t.Errorf("limits lost: %+v", LimitsOf(sc[2]))
	}
	if PurposeOf(sc[3]) != "why" || UndoOf(sc[3]) == nil {
		t.Errorf("purpose %q undo %v", PurposeOf(sc[3]), UndoOf(sc[3]))
	}
	for _, s := range sc {
		if ScopeOf(s) != "x" {
			t.Errorf("%s has scope %q", s.Name(), ScopeOf(s))
		}
	}
	// Asked inside the run.
	r := runner(t, sc[0], sc[1])
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("yes\nyes\n")}); err != nil {
		t.Fatal(err)
	}
}

// The fingerprint of a process that uses no other is what it always was; a
// change of the used process's Version, command path or steps changes it.
func TestScopeFingerprint(t *testing.T) {
	plain := []Step{&fakeStep{name: "a"}, &fakeStep{name: "b"}}
	base := fingerprint("1", Scope("x", "p", "1", nil, plain))
	for name, other := range map[string][]Step{
		"version": Scope("x", "p", "2", nil, plain),
		"path":    Scope("x", "q", "1", nil, plain),
		"as":      Scope("y", "p", "1", nil, plain),
		"steps":   Scope("x", "p", "1", nil, plain[:1]),
	} {
		if fingerprint("1", other) == base {
			t.Errorf("a change of the %s keeps the fingerprint", name)
		}
	}
	if fingerprint("1", Scope("x", "p", "1", map[string]string{"host": "db1"}, plain)) != base {
		t.Error("the values the process was given are not part of the fingerprint (a resume is held to the same values another way)")
	}
	// Byte for byte what it was before scopes: steps without one hash their
	// names and nothing else.
	// (sha256 of "1:v1:a1:b", computed apart from the code.)
	if got := fingerprint("v", plain); got != "7859388b862809e8" {
		t.Errorf("the fingerprint of a process with no scope changed: %s", got)
	}
}

// Events and audit lines of a scoped step name the scope and the process, and
// the first line of a scope has the values it was given.
func TestScopeInEventsAndAudit(t *testing.T) {
	in1, in2 := &fakeStep{name: "a"}, &fakeStep{name: "b"}
	out := &fakeStep{name: "out"}
	r := runner(t, append(Scope("standby", "db replica rebuild", "1", map[string]string{"host": "db2"}, steps(in1, in2)), out)...)
	var evs []Event
	if err := r.Run(t.Context(), &Env{Events: func(e Event) { evs = append(evs, e) }}); err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Event != "step" && e.Event != "step-start" {
			continue
		}
		want := e.Step != "out"
		if (e.Scope == "standby") != want || (e.ScopePath == "db replica rebuild") != want {
			t.Errorf("event %+v", e)
		}
	}
	recs := readAudit(t, r.AuditPath)
	var withParams []string
	for _, rec := range recs {
		if rec.ScopeParams != nil {
			withParams = append(withParams, rec.Step)
			if rec.ScopeParams["host"] != "db2" {
				t.Errorf("scope params %v", rec.ScopeParams)
			}
		}
		if (rec.Scope == "standby") != strings.HasPrefix(rec.Step, "standby/") {
			t.Errorf("record %+v", rec)
		}
	}
	if !slices.Equal(withParams, []string{"standby/a"}) {
		t.Errorf("the values are on the lines of %v, not only the first of the scope", withParams)
	}
}

// Scopes nest: the names, the scope and the outputs follow.
func TestScopeNests(t *testing.T) {
	create := &outStep{name: "create", id: "z"}
	use := &outStep{name: "use", needs: [][2]string{{"create", "id"}}}
	innerSteps := Scope("inner", "a b", "1", map[string]string{"k": "1"}, []Step{create, use})
	outer := Scope("outer", "c d", "2", map[string]string{"k": "2"}, innerSteps)
	if got := stepNames(outer); !slices.Equal(got, []string{"outer/inner/create", "outer/inner/use"}) {
		t.Fatalf("names %v", got)
	}
	if ScopeOf(outer[0]) != "outer/inner" {
		t.Errorf("scope %q", ScopeOf(outer[0]))
	}
	if p, v := ScopeProcess(outer[0]); p != "a b" || v != "1" {
		t.Errorf("process %q %q", p, v)
	}
	if err := runner(t, outer...).Run(t.Context(), &Env{}); err != nil || use.got[0] != "z" {
		t.Errorf("%v %v", err, use.got)
	}
}

// A revert of a scoped step keeps the scope its undo is written in.
func TestScopeRevertKeepsTheScope(t *testing.T) {
	u := &outStep{name: "undo-a", needs: nil}
	a := Undo(&fakeStep{name: "a"}, u)
	sc := Scope("x", "p", "1", map[string]string{"h": "1"}, []Step{a})
	rev := Revert(sc, []string{"x/a"})
	if len(rev) != 1 || rev[0].Name() != "undo x/a" || ScopeOf(rev[0]) != "x" {
		t.Errorf("revert steps: %v scope %q", stepNames(rev), ScopeOf(rev[0]))
	}
}

func TestScopeRefusesABadName(t *testing.T) {
	for _, as := range []string{"", "a/b"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Scope accepted the name %q", as)
				}
			}()
			Scope(as, "p", "1", nil, nil)
		}()
	}
}

// Outputs, which a step passes on to a script, are the process's own inside a
// scope, under the names it knows, and all of them outside one.
func TestScopeOutputsAreTheProcessesOwn(t *testing.T) {
	var inside, outside map[string]map[string]string
	before := &outStep{name: "before", id: "1"}
	create := &outStep{name: "create", id: "2"}
	grab := &grabOutputs{name: "grab", into: &inside}
	last := &grabOutputs{name: "last", into: &outside}
	steps := append([]Step{before}, Scope("x", "p", "1", nil, []Step{create, grab})...)
	if err := runner(t, append(steps, last)...).Run(t.Context(), &Env{}); err != nil {
		t.Fatal(err)
	}
	if len(inside) != 1 || inside["create"]["id"] != "2" {
		t.Errorf("inside the scope: %v", inside)
	}
	if outside["before"]["id"] != "1" || outside["x/create"]["id"] != "2" {
		t.Errorf("outside it: %v", outside)
	}
}

type grabOutputs struct {
	name string
	into *map[string]map[string]string
}

func (g *grabOutputs) Name() string                              { return g.name }
func (g *grabOutputs) Check(context.Context, *Env) (bool, error) { return false, nil }
func (g *grabOutputs) Apply(_ context.Context, env *Env) error {
	*g.into = env.Outputs()
	return nil
}
