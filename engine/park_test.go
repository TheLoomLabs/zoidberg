package engine

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/store"
)

// parkRig runs steps over one state and audit log, on a clock the test moves.
type parkRig struct {
	t     *testing.T
	state string
	audit string
	clock time.Time
	steps []Step
}

func newParkRig(t *testing.T, steps ...Step) *parkRig {
	dir := t.TempDir()
	return &parkRig{t: t, state: filepath.Join(dir, "state.json"), audit: filepath.Join(dir, "audit.jsonl"),
		clock: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC), steps: steps}
}

func (p *parkRig) run(resume bool, env *Env) error {
	p.t.Helper()
	if env == nil {
		env = &Env{}
	}
	r := &Runner{Steps: p.steps, Options: Options{StatePath: p.state, AuditPath: p.audit, Resume: resume}, now: func() time.Time { return p.clock }}
	return r.Run(p.t.Context(), env)
}

func (p *parkRig) results() []string {
	var out []string
	for _, rec := range readAuditAll(p.t, p.audit) {
		switch {
		case rec.Run != "":
			out = append(out, rec.Run+" "+string(rec.Result))
		default:
			out = append(out, rec.Step+" "+string(rec.Result))
		}
	}
	return out
}

type mark struct {
	name string
	ran  int
}

func (m *mark) Name() string                                  { return m.name }
func (m *mark) Check(_ context.Context, _ *Env) (bool, error) { return m.ran > 0, nil }
func (m *mark) Apply(_ context.Context, _ *Env) error         { m.ran++; return nil }

// A step that waits for a duration parks the run: nothing runs after it, the
// state says when it is due, and a resume before then does nothing and says so.
func TestParkForADuration(t *testing.T) {
	before, after := &mark{name: "before"}, &mark{name: "after"}
	p := newParkRig(t, before, WaitFor("soak", 24*time.Hour), after)
	err := p.run(false, nil)
	parked, ok := errors.AsType[*ParkedError](err)
	if !errors.Is(err, ErrParked) || !ok || parked.Step != "soak" || !parked.Due.Equal(p.clock.Add(24*time.Hour)) || parked.Still || parked.Fresh {
		t.Fatalf("err = %v", err)
	}
	if before.ran != 1 || after.ran != 0 {
		t.Errorf("before ran %d, after ran %d", before.ran, after.ran)
	}
	want := []string{"start ", "before applied", "soak parked", "end parked"}
	if got := p.results(); !slices.Equal(got, want) {
		t.Errorf("audit = %q, want %q", got, want)
	}
	// Too early: still parked, no step runs, the state is what it was.
	p.clock = p.clock.Add(23 * time.Hour)
	err = p.run(true, nil)
	if still, ok := errors.AsType[*ParkedError](err); !ok || !still.Still || !still.Due.Equal(parked.Due) {
		t.Fatalf("early resume: %v", err)
	}
	if after.ran != 0 {
		t.Error("a resume before it is due ran a step")
	}
	// Due: the run goes on, the step is done (Waited), the park is over.
	p.clock = p.clock.Add(2 * time.Hour)
	if err := p.run(true, nil); err != nil {
		t.Fatal(err)
	}
	if after.ran != 1 || before.ran != 1 {
		t.Errorf("before ran %d, after ran %d", before.ran, after.ran)
	}
	st, err := loadState(t.Context(), store.Files(p.state, ""))
	if err != nil || st.Parked != nil {
		t.Errorf("state after the park: %+v, %v", st.Parked, err)
	}
	last := p.results()[len(p.results())-4:]
	if !slices.Equal(last, []string{"before resumed", "soak waited", "after applied", "end ok"}) && !slices.Contains(last, "soak waited") {
		t.Errorf("audit tail = %q", last)
	}
}

// A time is a time: a resume at or after it goes on, one before it doesn't.
func TestParkUntilATime(t *testing.T) {
	p := newParkRig(t, WaitUntil("freeze", time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC).Add(30*time.Minute)), &mark{name: "deploy"})
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatalf("%v", err)
	}
	p.clock = p.clock.Add(29*time.Minute + 59*time.Second)
	if err := p.run(true, nil); !errors.Is(err, ErrParked) {
		t.Fatalf("a second early: %v", err)
	}
	p.clock = p.clock.Add(time.Second)
	if err := p.run(true, nil); err != nil {
		t.Fatalf("on time: %v", err)
	}
}

// A WaitFor counts from the first time the run reached it, not from each resume.
func TestWaitForCountsFromTheFirstTime(t *testing.T) {
	p := newParkRig(t, WaitFor("soak", time.Hour))
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	p.clock = p.clock.Add(59 * time.Minute)
	if err := p.run(true, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	p.clock = p.clock.Add(time.Minute)
	if err := p.run(true, nil); err != nil {
		t.Fatalf("an hour after the first time: %v", err)
	}
}

// A check parks: early is still parked, after it checks again and parks again
// until the check says done; past the limit it checks once more, then fails.
func TestParkOnACheck(t *testing.T) {
	f := &flaky{name: "backfill", checks: []checkAnswer{{}, {}, {done: true}}, applies: []error{nil}}
	next := &mark{name: "verify"}
	p := newParkRig(t, Limit(f, Limits{Poll: time.Hour, Within: 6 * time.Hour, Park: true}), next)
	err := p.run(false, nil)
	parked, _ := errors.AsType[*ParkedError](err)
	if parked == nil || !parked.Due.Equal(p.clock.Add(time.Hour)) || f.nChecks != 1 || f.nApplies != 0 {
		t.Fatalf("err %v, %d checks, %d applies", err, f.nChecks, f.nApplies)
	}
	// Early: not even a check.
	p.clock = p.clock.Add(30 * time.Minute)
	if err := p.run(true, nil); !errors.Is(err, ErrParked) || f.nChecks != 1 {
		t.Fatalf("early: %v, %d checks", err, f.nChecks)
	}
	// Due: it checks, is not done, and parks again, an hour on.
	p.clock = p.clock.Add(30 * time.Minute)
	err = p.run(true, nil)
	parked, _ = errors.AsType[*ParkedError](err)
	if parked == nil || parked.Still || !parked.Due.Equal(p.clock.Add(time.Hour)) || f.nChecks != 2 {
		t.Fatalf("due: %v, %d checks", err, f.nChecks)
	}
	// Done at the next: it goes on, and never applied.
	p.clock = p.clock.Add(time.Hour)
	if err := p.run(true, nil); err != nil || next.ran != 1 || f.nApplies != 0 {
		t.Fatalf("done: %v, next ran %d, %d applies", err, next.ran, f.nApplies)
	}
}

// The limit counts from the first park. A resume that comes after it checks
// once: done goes on; not done fails as a step that waited in the process does.
func TestParkPastTheLimit(t *testing.T) {
	for _, tt := range []struct {
		name   string
		answer checkAnswer
		fails  bool
	}{{"done by now", checkAnswer{done: true}, false}, {"still not done", checkAnswer{}, true}} {
		t.Run(tt.name, func(t *testing.T) {
			f := &flaky{name: "backfill", checks: []checkAnswer{{}, tt.answer}, applies: []error{nil}}
			p := newParkRig(t, Limit(f, Limits{Poll: time.Hour, Within: 6 * time.Hour, Park: true}))
			if err := p.run(false, nil); !errors.Is(err, ErrParked) {
				t.Fatal(err)
			}
			p.clock = p.clock.Add(7 * time.Hour) // the cron line was late
			err := p.run(true, nil)
			if _, notDone := errors.AsType[*NotDoneError](err); tt.fails != notDone || (err != nil) != tt.fails || f.nChecks != 2 {
				t.Fatalf("err %v after %d checks", err, f.nChecks)
			}
			if tt.fails {
				// A failed run is not a parked one: a new run may start.
				st, _ := loadState(t.Context(), store.Files(p.state, ""))
				if st.Parked != nil {
					t.Errorf("the state still says parked: %+v", st.Parked)
				}
			}
		})
	}
}

// A run that isn't a resume is refused while the state is parked: it would
// replace the run that waits. Nothing changes.
func TestAFreshRunIsRefusedOverAParkedOne(t *testing.T) {
	first := &mark{name: "first"}
	p := newParkRig(t, first, WaitFor("soak", time.Hour))
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	before := p.results()
	err := p.run(false, nil)
	refused, ok := errors.AsType[*ParkedError](err)
	if !ok || !refused.Fresh || refused.Step != "soak" || first.ran != 1 {
		t.Fatalf("err = %v, first ran %d", err, first.ran)
	}
	if got := p.results(); !reflect.DeepEqual(got, before) {
		t.Errorf("the refusal wrote history: %q", got)
	}
	// And the parked run is still there to resume.
	p.clock = p.clock.Add(time.Hour)
	if err := p.run(true, nil); err != nil {
		t.Fatal(err)
	}
}

// A dry run says it would park, and changes nothing.
func TestDryRunWouldPark(t *testing.T) {
	p := newParkRig(t, WaitFor("soak", time.Hour), Limit(&flaky{name: "j", checks: []checkAnswer{{}}, applies: []error{nil}}, Limits{Poll: time.Minute, Within: time.Hour, Park: true}))
	var got []Event
	if err := p.run(false, &Env{DryRun: true, Events: func(e Event) {
		if e.Event == "step" {
			got = append(got, e)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Result != WouldPark || !got[0].Due.Equal(p.clock.Add(time.Hour)) || got[1].Result != WouldPark || !got[1].Due.Equal(p.clock.Add(time.Minute)) {
		t.Errorf("events = %+v", got)
	}
}

func TestParkNeedsPollAndWithin(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Park without Poll didn't panic")
		}
	}()
	Limit(&mark{name: "x"}, Limits{Park: true})
}

// A parked run's credentials end with the process: the state of a parked run
// never holds one.
func TestParkedStateHoldsNoCredential(t *testing.T) {
	p := newParkRig(t, WaitFor("soak", time.Hour))
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	st, err := loadState(t.Context(), store.Files(p.state, ""))
	if err != nil || len(st.Credentials) != 0 || st.Parked == nil {
		t.Errorf("%+v, %v", st, err)
	}
}

// Abandon takes the lock: it refuses while a process holds it, and only ends a
// run that is parked.
func TestAbandon(t *testing.T) {
	p := newParkRig(t, WaitFor("soak", time.Hour))
	dir := store.Files(p.state, p.audit)
	if _, err := Abandon(t.Context(), dir); !errors.Is(err, ErrNoPreviousRun) {
		t.Fatalf("no run: %v", err)
	}
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	l, err := dir.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Abandon(t.Context(), dir); !errors.Is(err, ErrLocked) {
		t.Errorf("while a process holds the lock: %v", err)
	}
	l.Close()
	done, err := Abandon(t.Context(), dir)
	if err != nil || done.Step != "soak" || done.RunID == "" {
		t.Fatalf("abandon: %+v, %v", done, err)
	}
	if _, err := Abandon(t.Context(), dir); !errors.Is(err, ErrNotParked) {
		t.Errorf("twice: %v", err)
	}
	if err := p.run(true, nil); !errors.Is(err, ErrAbandoned) {
		t.Errorf("resume: %v", err)
	}
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Errorf("a new run parks: %v", err)
	}
}

// A parked run's process ends, and so do its credentials: they are revoked when
// it parks (before the end line), and a resume makes new ones.
func TestAParkRevokesTheCredentialsAndAResumeMakesNewOnes(t *testing.T) {
	v := &vault{}
	step := &credStep{name: "connect", v: v, path: "database/creds/app"}
	after := &credStep{name: "connect-again", v: v, path: "database/creds/app"}
	p := newParkRig(t, step, WaitFor("soak", time.Hour), after)
	run := func(resume bool) error {
		r := &Runner{Steps: p.steps, Options: Options{StatePath: p.state, AuditPath: p.audit, Resume: resume, RevokeCredential: v.revoke}, now: func() time.Time { return p.clock }}
		out := out0()
		return r.Run(t.Context(), &Env{Out: out, Prompt: out})
	}
	if err := run(false); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	if v.made != 1 || len(v.revoked) != 1 {
		t.Fatalf("at the park: made %d, revoked %v", v.made, v.revoked)
	}
	// In the history, the revoke comes before the run's end line.
	kinds := lineKinds(readAuditAll(t, p.audit))
	if i, j := slices.Index(kinds, string(CredentialRevoked)), slices.Index(kinds, "run:end"); i < 0 || j < i {
		t.Errorf("audit = %q", kinds)
	}
	// Too early: nothing is made.
	p.clock = p.clock.Add(30 * time.Minute)
	if err := run(true); !errors.Is(err, ErrParked) || v.made != 1 {
		t.Fatalf("early: %v, made %d", err, v.made)
	}
	p.clock = p.clock.Add(time.Hour)
	if err := run(true); err != nil {
		t.Fatal(err)
	}
	if v.made != 2 || len(v.revoked) != 2 || v.revoked[0] == v.revoked[1] {
		t.Errorf("after the resume: made %d, revoked %v", v.made, v.revoked)
	}
}

// A signal that stops the run before the park leaves nothing parked: a resume
// reaches the wait and parks there.
func TestASignalBeforeThePark(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	stop := &mark{name: "stop"}
	stopper := &funcStep{name: "stop", apply: func() { cancel(); stop.ran++ }}
	p := newParkRig(t, stopper, WaitFor("soak", time.Hour))
	r := &Runner{Steps: p.steps, Options: Options{StatePath: p.state, AuditPath: p.audit}, now: func() time.Time { return p.clock }}
	if err := r.Run(ctx, &Env{}); err == nil || errors.Is(err, ErrParked) {
		t.Fatalf("a stopped run: %v", err)
	}
	st, err := loadState(t.Context(), store.Files(p.state, ""))
	if err != nil || st.Parked != nil {
		t.Fatalf("state: %+v, %v", st.Parked, err)
	}
	stopper.apply = nil
	if err := p.run(true, nil); !errors.Is(err, ErrParked) {
		t.Fatalf("the resume: %v", err)
	}
}

type funcStep struct {
	name  string
	apply func()
	done  bool
}

func (f *funcStep) Name() string                              { return f.name }
func (f *funcStep) Check(context.Context, *Env) (bool, error) { return f.done, nil }
func (f *funcStep) Apply(context.Context, *Env) error {
	if f.apply != nil {
		f.apply()
	}
	f.done = true
	return nil
}

// The last park is due at the limit, not a whole Poll after it.
func TestTheLastParkIsDueAtTheLimit(t *testing.T) {
	f := &flaky{name: "backfill", checks: []checkAnswer{{}}, applies: []error{nil}}
	p := newParkRig(t, Limit(f, Limits{Poll: 4 * time.Hour, Within: 6 * time.Hour, Park: true}))
	first := p.clock
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	p.clock = p.clock.Add(4 * time.Hour)
	err := p.run(true, nil)
	parked, ok := errors.AsType[*ParkedError](err)
	if !ok || !parked.Due.Equal(first.Add(6*time.Hour)) {
		t.Fatalf("err = %v, want due at %s", err, first.Add(6*time.Hour))
	}
}

// A wait inside an action that another uses parks the run too: the name the use
// gives it, and the limits or undo around it, don't hide it.
func TestAWaitInsideAUsedActionParks(t *testing.T) {
	for _, tt := range []struct {
		name string
		wait Step
	}{
		{"scoped", WaitFor("cool", time.Hour)},
		{"scoped, with limits", Limit(WaitFor("cool", time.Hour), Limits{Timeout: time.Minute})},
		{"scoped, with an undo", Undo(WaitFor("cool", time.Hour), &mark{name: "un"})},
	} {
		t.Run(tt.name, func(t *testing.T) {
			post := &mark{name: "post"}
			steps := append(Scope("x", "w r inner", "1", nil, []Step{tt.wait, &mark{name: "innerpost"}}), post)
			p := newParkRig(t, steps...)
			err := p.run(false, nil)
			if parked, ok := errors.AsType[*ParkedError](err); !ok || parked.Step != "x/cool" || post.ran != 0 {
				t.Fatalf("err = %v (post ran %d)", err, post.ran)
			}
			if err := p.run(true, nil); !errors.Is(err, ErrParked) {
				t.Fatalf("early: %v", err)
			}
			p.clock = p.clock.Add(time.Hour)
			if err := p.run(true, nil); err != nil || post.ran != 1 {
				t.Fatalf("due: %v (post ran %d)", err, post.ran)
			}
			// A dry run says it would park.
			var got []Result
			p2 := newParkRig(t, steps...)
			if err := p2.run(false, &Env{DryRun: true, Events: func(e Event) {
				if e.Event == "step" {
					got = append(got, e.Result)
				}
			}}); err != nil || got[0] != WouldPark {
				t.Errorf("dry run: %v, %v", err, got)
			}
		})
	}
}

// A wait that a runner can't see is not skipped: its Apply fails.
func TestAHiddenWaitFailsInsteadOfBeingSkipped(t *testing.T) {
	if err := WaitFor("w", time.Hour).Apply(t.Context(), &Env{}); err == nil {
		t.Error("a wait applied without parking")
	}
}

// The checks of a step that parks are counted across the resumes.
func TestParkedChecksAreCountedAcrossResumes(t *testing.T) {
	f := &flaky{name: "backfill", checks: []checkAnswer{{}}, applies: []error{nil}}
	p := newParkRig(t, Limit(f, Limits{Poll: time.Hour, Within: 3 * time.Hour, Park: true}))
	for range 3 {
		if err := p.run(p.clock.After(time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)), nil); !errors.Is(err, ErrParked) {
			t.Fatal(err)
		}
		p.clock = p.clock.Add(time.Hour)
	}
	err := p.run(true, nil)
	notDone, ok := errors.AsType[*NotDoneError](err)
	if !ok || notDone.Checks != 4 {
		t.Fatalf("err = %v, want 4 checks", err)
	}
}

// Only the revert of the parked run itself may start over it: a revert of another
// run is a fresh run, and is refused like one.
func TestARevertOfAnotherRunIsRefusedOverAParkedOne(t *testing.T) {
	p := newParkRig(t, WaitFor("soak", time.Hour))
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	r := &Runner{Steps: p.steps, Options: Options{StatePath: p.state, AuditPath: p.audit, Reverts: "some-other-run"}, now: func() time.Time { return p.clock }}
	err := r.Run(t.Context(), &Env{})
	if refused, ok := errors.AsType[*ParkedError](err); !ok || !refused.Fresh {
		t.Fatalf("err = %v", err)
	}
}

// A revert of a parked run that is declined at the target's gate leaves the run
// parked and resumable, though a Check after the gate made a credential (and
// saved a note of it) before the answer; the park ends only once the revert goes
// on past the gate.
func TestARevertDeclinedAtTheGateLeavesTheParkWhateverIsSavedBefore(t *testing.T) {
	v := &vault{}
	p := newParkRig(t, WaitFor("soak", time.Hour))
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	st, err := loadState(t.Context(), store.Files(p.state, ""))
	if err != nil || st.Parked == nil {
		t.Fatal(err)
	}
	ended := false
	revert := func(answer string) error {
		// The gate shows the plan of the steps after it, which checks the one that
		// makes a credential.
		r := &Runner{
			Steps:   []Step{&Gate{StepName: "target prod"}, &credStep{name: "undo", v: v, path: "database/creds/app", inCheck: true}},
			Options: Options{StatePath: p.state, AuditPath: p.audit, Reverts: st.RunID, RevokeCredential: v.revoke, ParkEnded: func(Abandoned) { ended = true }},
			now:     func() time.Time { return p.clock },
		}
		out := out0()
		return r.Run(t.Context(), &Env{Out: out, Prompt: out, In: strings.NewReader(answer)})
	}
	if err := revert("no\n"); err == nil || ended || v.made == 0 {
		t.Fatalf("declined: %v (park ended %v, %d credentials made)", err, ended, v.made)
	}
	// Still parked, and resumable once it is due.
	left, err := loadState(t.Context(), store.Files(p.state, ""))
	if err != nil || left.Parked == nil || left.RunID != st.RunID {
		t.Fatalf("the parked state was replaced: %+v, %v", left.Parked, err)
	}
	// A credential that the declined revert made and couldn't revoke is noted in
	// the parked state: the next run revokes it.
	v.revokeErr = errors.New("vault is down")
	if err := revert("no\n"); err == nil || ended {
		t.Fatalf("declined again: %v (park ended %v)", err, ended)
	}
	left, err = loadState(t.Context(), store.Files(p.state, ""))
	if err != nil || left.Parked == nil || len(left.Credentials) != 1 {
		t.Fatalf("the note of the credential that wasn't revoked: parked %v, %d notes, %v", left.Parked != nil, len(left.Credentials), err)
	}
	v.revokeErr = nil
	p.clock = p.clock.Add(2 * time.Hour)
	if err := p.run(true, nil); err != nil {
		t.Fatalf("resume: %v", err)
	}
}

// A note of a credential that could not be revoked, in the parked run's state,
// is kept when a revert is declined at the gate.
func TestAParkedRunsCredentialNoteIsKeptWhenARevertIsDeclined(t *testing.T) {
	v := &vault{revokeErr: errors.New("vault is down")}
	p := newParkRig(t, &credStep{name: "connect", v: v, path: "database/creds/app"}, WaitFor("soak", time.Hour))
	run := func(steps []Step, reverts string, resume bool, in string) error {
		r := &Runner{Steps: steps, Options: Options{StatePath: p.state, AuditPath: p.audit, Resume: resume, Reverts: reverts, RevokeCredential: v.revoke}, now: func() time.Time { return p.clock }}
		out := out0()
		return r.Run(t.Context(), &Env{Out: out, Prompt: out, In: strings.NewReader(in)})
	}
	if err := run(p.steps, "", false, ""); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	st, _ := loadState(t.Context(), store.Files(p.state, ""))
	if len(st.Credentials) != 1 || st.Parked == nil {
		t.Fatalf("the park should hold a note of the credential it couldn't revoke: %+v", st)
	}
	if err := run([]Step{&Gate{StepName: "target prod"}, &mark{name: "undo"}}, st.RunID, false, "no\n"); err == nil {
		t.Fatal("declined, and it went on")
	}
	left, err := loadState(t.Context(), store.Files(p.state, ""))
	if err != nil || left.Parked == nil || len(left.Credentials) != 1 {
		t.Errorf("after a declined revert: parked %v, %d notes, %v", left.Parked != nil, len(left.Credentials), err)
	}
}

// A resume that must find the run parked fails, writing nothing, when it
// isn't: another caller finished it, or ended it, since it was listed.
func TestResumeParkedOnlyResumesAParkedRun(t *testing.T) {
	p := newParkRig(t, WaitFor("soak", time.Hour), &mark{name: "after"})
	resumeParked := func() error {
		r := &Runner{Steps: p.steps, Options: Options{StatePath: p.state, AuditPath: p.audit, Resume: true, ResumeParked: true}, now: func() time.Time { return p.clock }}
		return r.Run(t.Context(), &Env{})
	}
	if err := p.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	if err := resumeParked(); !errors.Is(err, ErrParked) { // too early: as any resume
		t.Fatalf("early: %v", err)
	}
	p.clock = p.clock.Add(time.Hour)
	if err := resumeParked(); err != nil {
		t.Fatalf("due: %v", err)
	}
	// Finished: a plain resume re-reports it and writes; this one fails and writes nothing.
	before := p.results()
	if err := resumeParked(); !errors.Is(err, ErrNotParked) {
		t.Fatalf("finished: %v", err)
	}
	if got := p.results(); !slices.Equal(got, before) {
		t.Errorf("the refused resume wrote history: %q", got)
	}
	// Abandoned: refused as before.
	p2 := newParkRig(t, WaitFor("soak", time.Hour))
	if err := p2.run(false, nil); !errors.Is(err, ErrParked) {
		t.Fatal(err)
	}
	if _, err := Abandon(t.Context(), store.Files(p2.state, "")); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Steps: p2.steps, Options: Options{StatePath: p2.state, AuditPath: p2.audit, Resume: true, ResumeParked: true}, now: func() time.Time { return p2.clock }}
	if err := r.Run(t.Context(), &Env{}); !errors.Is(err, ErrNotParked) {
		t.Errorf("abandoned: %v", err)
	}
}
