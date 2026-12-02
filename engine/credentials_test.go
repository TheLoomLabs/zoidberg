package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/cred"
	"github.com/TheLoomLabs/zoidberg/store"
)

// vault is a service that makes credentials and revokes them, as the steps
// of a test see it through the run's credential set.
type vault struct {
	mu        sync.Mutex
	made      int
	revoked   []string
	revokeErr error
	revokeCtx []error // the context error each revoke saw
}

func (v *vault) make(path string) func(context.Context) (*cred.Cred, error) {
	return func(context.Context) (*cred.Cred, error) {
		v.mu.Lock()
		v.made++
		id := path + "/lease-" + string(rune('a'+v.made-1))
		v.mu.Unlock()
		return &cred.Cred{ID: id, Path: path, Expires: time.Now().Add(time.Hour), Data: []byte(`{"username":"u","password":"s3cr3t-pw"}`),
			Revoke: func(ctx context.Context) error { return v.revoke(ctx, id) }}, nil
	}
}

func (v *vault) revoke(ctx context.Context, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.revokeCtx = append(v.revokeCtx, ctx.Err())
	if v.revokeErr != nil {
		return v.revokeErr
	}
	v.revoked = append(v.revoked, id)
	return nil
}

// credStep uses the credential of path twice, as two fields of one are, and
// then does what do says.
type credStep struct {
	name string
	v    *vault
	path string
	do   func(ctx context.Context) error
	got  []string
	// inCheck uses the credential in Check, as a step that connects to see
	// whether it is done does, which a dry run runs.
	inCheck bool
}

func (s *credStep) Name() string { return s.name }
func (s *credStep) Check(ctx context.Context, _ *Env) (bool, error) {
	if s.inCheck {
		return false, s.use(ctx)
	}
	return false, nil
}

func (s *credStep) Apply(ctx context.Context, _ *Env) error {
	if err := s.use(ctx); err != nil {
		return err
	}
	if s.do != nil {
		return s.do(ctx)
	}
	return nil
}

func (s *credStep) use(ctx context.Context) error {
	for range 2 {
		c, err := cred.From(ctx).Get(ctx, s.path, s.v.make(s.path))
		if err != nil {
			return err
		}
		s.got = append(s.got, c.ID)
	}
	return nil
}

func credRun(t *testing.T, v *vault, do func(ctx context.Context) error) (*Runner, *credStep, *bytes.Buffer) {
	t.Helper()
	step := &credStep{name: "connect", v: v, path: "database/creds/app", do: do}
	r := runner(t, step, &fakeStep{name: "after"})
	r.RevokeCredential = v.revoke
	return r, step, &bytes.Buffer{}
}

func lineKinds(recs []auditRecord) []string {
	var out []string
	for _, r := range recs {
		switch {
		case r.Run != "":
			out = append(out, "run:"+r.Run)
		default:
			out = append(out, string(r.Result))
		}
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestACredentialIsMadeOnceForTheRunAndRevokedBeforeTheEndLine(t *testing.T) {
	v := &vault{}
	r, step, out := credRun(t, v, nil)
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if v.made != 1 || len(step.got) != 2 || step.got[0] != step.got[1] {
		t.Fatalf("made %d, uses %v", v.made, step.got)
	}
	if len(v.revoked) != 1 || v.revoked[0] != step.got[0] {
		t.Errorf("revoked %v", v.revoked)
	}
	want := []string{"run:start", "credential-made", "applied", "applied", "credential-revoked", "run:end"}
	if got := lineKinds(readAuditAll(t, r.AuditPath)); !equalStrings(got, want) {
		t.Errorf("audit\n got %v\nwant %v", got, want)
	}
	for _, l := range readAuditAll(t, r.AuditPath) {
		if l.Result == CredentialMade && (l.Lease != step.got[0] || l.Path != "database/creds/app" || l.Expires.IsZero()) {
			t.Errorf("the line of the credential: %+v", l)
		}
	}
	raw, _ := os.ReadFile(r.AuditPath)
	state, _ := os.ReadFile(r.StatePath)
	if strings.Contains(string(raw)+string(state)+out.String(), "s3cr3t-pw") {
		t.Error("the credential's value reached the history, the state or the output")
	}
	if strings.Contains(string(state), "credentials") {
		t.Errorf("the state still notes a credential after it was revoked: %s", state)
	}
	if !strings.Contains(out.String(), "made        credential database/creds/app") || !strings.Contains(out.String(), "revoked     credential database/creds/app") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestACredentialIsNotedInTheStateBeforeAStepGetsItsValue(t *testing.T) {
	v := &vault{}
	var noted string
	r, _, out := credRun(t, v, func(context.Context) error {
		data, _ := os.ReadFile(r0(t).StatePath)
		noted = string(data)
		return nil
	})
	cur := r
	holder = cur
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(noted, `"credentials":[{"id":"database/creds/app/lease-a","path":"database/creds/app"`) {
		t.Errorf("state while the step ran:\n%s", noted)
	}
}

var holder *Runner

func r0(*testing.T) *Runner { return holder }

func TestACredentialIsRevokedWhateverTheOutcome(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(ctx context.Context, cancel context.CancelFunc) error
		want bool // the run fails
	}{
		{"a step fails", func(context.Context, context.CancelFunc) error { return errors.New("boom") }, true},
		{"the run is stopped by a signal", func(ctx context.Context, cancel context.CancelFunc) error { cancel(); return ctx.Err() }, true},
		{"a step panics", func(context.Context, context.CancelFunc) error { panic("boom") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &vault{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, _, out := credRun(t, v, func(c context.Context) error { return tc.do(c, cancel) })
			func() {
				defer func() { _ = recover() }()
				_ = r.Run(ctx, &Env{Out: out, Prompt: out})
			}()
			if len(v.revoked) != 1 {
				t.Fatalf("revoked %v", v.revoked)
			}
			if v.revokeCtx[0] != nil {
				t.Errorf("the revoke was given a stopped context: %v", v.revokeCtx[0])
			}
			if tc.name != "a step panics" {
				if got := lineKinds(readAuditAll(t, r.AuditPath)); got[len(got)-2] != "credential-revoked" || got[len(got)-1] != "run:end" {
					t.Errorf("audit %v", got)
				}
			}
		})
	}
}

func TestARevokeThatFailsIsSaidAndNotedAndTheRunKeepsItsResult(t *testing.T) {
	v := &vault{revokeErr: errors.New("Vault denied the revoke: the token's policy needs path \"sys/leases/revoke/database/creds/app/*\" { capabilities = [\"update\"] }")}
	r, step, out := credRun(t, v, nil)
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatalf("a failed revoke changed the result: %v", err)
	}
	want := []string{"run:start", "credential-made", "applied", "applied", "credential-not-revoked", "run:end"}
	recs := readAuditAll(t, r.AuditPath)
	if got := lineKinds(recs); !equalStrings(got, want) {
		t.Errorf("audit %v", got)
	}
	if last := recs[len(recs)-2]; !strings.Contains(last.Error, "needs path") || last.Lease != step.got[0] {
		t.Errorf("the not-revoked line: %+v", last)
	}
	for _, want := range []string{"warning: the credential database/creds/app (lease " + step.got[0] + ") was not revoked", "needs path", "stays valid until", "the next run"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out.String())
		}
	}
	state, _ := os.ReadFile(r.StatePath)
	if !strings.Contains(string(state), step.got[0]) {
		t.Errorf("the state lost the note of the credential that is still live:\n%s", state)
	}
}

func TestTheNextRunRevokesWhatAnEarlierOneLeftAndCarriesWhatItCouldNot(t *testing.T) {
	v := &vault{revokeErr: errors.New("Vault is down")}
	r, step, out := credRun(t, v, nil)
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	left := step.got[0]
	// A fresh run (not --resume) replaces the state, and the note comes with it: Vault is
	// still down, the note is kept again.
	r2 := &Runner{Steps: []Step{&fakeStep{name: "x"}}, Options: Options{StatePath: r.StatePath, AuditPath: r.AuditPath, RevokeCredential: v.revoke}}
	out.Reset()
	if err := r2.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	state, _ := os.ReadFile(r.StatePath)
	if !strings.Contains(string(state), left) || !strings.Contains(out.String(), "was not revoked") {
		t.Fatalf("the note was lost with the old state: %s\n%s", state, out.String())
	}
	// Vault is back: the third run revokes it, says so, and the note goes.
	v.revokeErr = nil
	out.Reset()
	if err := r2.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if len(v.revoked) != 1 || v.revoked[0] != left {
		t.Fatalf("revoked %v", v.revoked)
	}
	state, _ = os.ReadFile(r.StatePath)
	if strings.Contains(string(state), left) || !strings.Contains(out.String(), "revoked     credential database/creds/app (lease "+left+"), left by an earlier run") {
		t.Errorf("state %s\noutput:\n%s", state, out.String())
	}
	kinds := lineKinds(readAuditAll(t, r.AuditPath))
	if !strings.Contains(strings.Join(kinds, " "), "credential-revoked") || strings.Count(strings.Join(kinds, " "), "credential-not-revoked") != 2 {
		t.Errorf("audit %v", kinds)
	}
}

func TestACredentialPastItsTimeIsNotRevokedAgainAndAToolThatCantRevokeSaysSo(t *testing.T) {
	v := &vault{revokeErr: errors.New("down")}
	r, step, out := credRun(t, v, nil)
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	// A tool with no way to revoke: it says the credential was left behind, and keeps the note.
	r2 := &Runner{Steps: []Step{&fakeStep{name: "x"}}, Options: Options{StatePath: r.StatePath, AuditPath: r.AuditPath}}
	out.Reset()
	if err := r2.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "was left behind, and this tool can't revoke it") {
		t.Errorf("output:\n%s", out.String())
	}
	// When its time has passed it ended by itself: the note goes without a call.
	r2.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	v.revokeErr = nil
	before := len(v.revokeCtx)
	r2.RevokeCredential = v.revoke
	out.Reset()
	if err := r2.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	state, _ := os.ReadFile(r.StatePath)
	if len(v.revokeCtx) != before || strings.Contains(string(state), step.got[0]) {
		t.Errorf("an expired credential was revoked again, or its note stayed: %s", state)
	}
	if !strings.Contains(strings.Join(lineKinds(readAuditAll(t, r.AuditPath)), " "), "credential-expired") {
		t.Error("no credential-expired line")
	}
}

func TestADryRunThatMakesACredentialWritesItsLinesAndNothingElse(t *testing.T) {
	v := &vault{}
	r, step, out := credRun(t, v, nil)
	step.inCheck = true
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if len(v.revoked) != 1 {
		t.Errorf("revoked %v", v.revoked)
	}
	recs := readAuditAll(t, r.AuditPath)
	want := []string{"run:start", "credential-made", "credential-revoked", "run:end"}
	if got := lineKinds(recs); !equalStrings(got, want) {
		t.Fatalf("audit %v, want %v", got, want)
	}
	if !recs[0].DryRun || recs[3].Result != "dry-run" {
		t.Errorf("start %+v, end %+v", recs[0], recs[3])
	}
	if _, err := os.Stat(r.StatePath); err == nil {
		t.Error("a dry run wrote a state file")
	}
	// One that makes none writes nothing.
	r2 := runner(t, &fakeStep{name: "a"})
	if err := r2.Run(t.Context(), &Env{Out: out, Prompt: out, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r2.AuditPath); err == nil {
		t.Error("a dry run that made no credential wrote an audit log")
	}
}

func TestAResumedRunMakesANewCredential(t *testing.T) {
	v := &vault{}
	n := 0
	r, _, out := credRun(t, v, func(context.Context) error {
		n++
		if n == 1 {
			return errors.New("boom")
		}
		return nil
	})
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err == nil {
		t.Fatal("no failure")
	}
	r.Resume = true
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if v.made != 2 || len(v.revoked) != 2 || v.revoked[0] == v.revoked[1] {
		t.Errorf("made %d, revoked %v", v.made, v.revoked)
	}
}

func TestACredentialEventSaysWhatHappenedToIt(t *testing.T) {
	v := &vault{}
	r, _, out := credRun(t, v, nil)
	var events []Event
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out, Events: func(e Event) { events = append(events, e) }}); err != nil {
		t.Fatal(err)
	}
	var got []Result
	for _, e := range events {
		if e.Event == "credential" {
			got = append(got, e.Result)
			if e.Lease == "" || e.Path != "database/creds/app" {
				t.Errorf("event %+v", e)
			}
		}
	}
	if len(got) != 2 || got[0] != CredentialMade || got[1] != CredentialRevoked {
		t.Errorf("credential events %v", got)
	}
}

func TestWhatTheServiceSaysOfARevokeNeverHoldsTheCredential(t *testing.T) {
	v := &vault{revokeErr: errors.New(`ERROR: role "u" can't be dropped (connection postgres://u:s3cr3t-pw@db.internal:5432/app)`)}
	r, _, out := credRun(t, v, nil)
	var events []Event
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out, Events: func(e Event) { events = append(events, e) }}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(r.AuditPath)
	state, _ := os.ReadFile(r.StatePath)
	all := string(raw) + string(state) + out.String()
	for _, e := range events {
		all += e.Error
	}
	if strings.Contains(all, "s3cr3t-pw") {
		t.Errorf("the credential reached the history, the state, the events or the output:\n%s", all)
	}
	if !strings.Contains(out.String(), "[redacted]") || !strings.Contains(out.String(), "can't be dropped") {
		t.Errorf("the warning should still say what happened:\n%s", out.String())
	}
}

func TestARunInsideARunSharesItsCredentialsAndTheOuterOneRevokes(t *testing.T) {
	v := &vault{}
	inner := runner(t, &credStep{name: "inner", v: v, path: "database/creds/app"})
	inner.RevokeCredential = v.revoke
	var revokedByInner int
	r, step, out := credRun(t, v, func(ctx context.Context) error {
		if err := inner.Run(ctx, &Env{Out: out0(), Prompt: out0()}); err != nil {
			return err
		}
		revokedByInner = len(v.revoked)
		return nil
	})
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if v.made != 1 || revokedByInner != 0 || len(v.revoked) != 1 || v.revoked[0] != step.got[0] {
		t.Errorf("made %d, revoked by the inner run %d, revoked at the end %v", v.made, revokedByInner, v.revoked)
	}
}

func out0() *bytes.Buffer { return &bytes.Buffer{} }

func TestCredentialsAreRevokedInTheReverseOfTheOrderTheyWereMade(t *testing.T) {
	v := &vault{}
	step := &twoCreds{v: v}
	r := runner(t, step)
	r.RevokeCredential = v.revoke
	out := &bytes.Buffer{}
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	want := []string{"database/creds/b/lease-b", "database/creds/a/lease-a"}
	if !equalStrings(v.revoked, want) {
		t.Errorf("revoked %v, want %v", v.revoked, want)
	}
}

// twoCreds makes a credential at database/creds/a and then one at database/creds/b.
type twoCreds struct{ v *vault }

func (*twoCreds) Name() string                              { return "two" }
func (*twoCreds) Check(context.Context, *Env) (bool, error) { return false, nil }
func (s *twoCreds) Apply(ctx context.Context, _ *Env) error {
	for _, k := range []string{"a", "b"} {
		path := "database/creds/" + k
		_, err := cred.From(ctx).Get(ctx, path, func(context.Context) (*cred.Cred, error) {
			id := path + "/lease-" + k
			return &cred.Cred{ID: id, Path: path, Expires: time.Now().Add(time.Hour), Data: []byte(`{}`), Revoke: func(ctx context.Context) error { return s.v.revoke(ctx, id) }}, nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func TestAWarningAboutACredentialIsShownBeforeAStepUsesIt(t *testing.T) {
	v := &vault{}
	make := v.make("database/creds/app")
	warned := func(ctx context.Context) (*cred.Cred, error) {
		c, err := make(ctx)
		c.Warning = "this token can't revoke the credential database/creds/app"
		return c, err
	}
	out := &bytes.Buffer{}
	var at string
	r := runner(t, &warnStep{make: warned, do: func() { at = out.String() }})
	r.RevokeCredential = v.revoke
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(at, "warning: this token can't revoke the credential database/creds/app") {
		t.Errorf("what had been shown when the step ran:\n%s", at)
	}
}

type warnStep struct {
	make func(context.Context) (*cred.Cred, error)
	do   func()
}

func (*warnStep) Name() string                              { return "warn" }
func (*warnStep) Check(context.Context, *Env) (bool, error) { return false, nil }
func (s *warnStep) Apply(ctx context.Context, _ *Env) error {
	if _, err := cred.From(ctx).Get(ctx, "k", s.make); err != nil {
		return err
	}
	s.do()
	return nil
}

func TestAFreshRunThatCantReadTheEarlierStateSaysSoBecauseItCantRevokeWhatItLeft(t *testing.T) {
	v := &vault{}
	r, _, out := credRun(t, v, nil)
	if err := os.WriteFile(r.StatePath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "warning: the state of an earlier run couldn't be read") || !strings.Contains(out.String(), "can't revoke a credential it may have left") {
		t.Errorf("output:\n%s", out.String())
	}
	// No earlier state at all is not a problem to say.
	r, _, out = credRun(t, &vault{}, nil)
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "couldn't be read") {
		t.Errorf("a first run warned:\n%s", out.String())
	}
}

var errConnect = errors.New("connect failed")

// leaky is a step that quotes the credential's password in its error and in what
// it prints, as a step that echoes its connection string does.
type leaky struct {
	v          *vault
	inCheck    bool // fail in Check, not in Apply
	printsToo  bool
	noCredUsed bool
}

func (*leaky) Name() string { return "leak" }
func (s *leaky) use(ctx context.Context) error {
	if s.noCredUsed {
		return nil
	}
	_, err := cred.From(ctx).Get(ctx, "database/creds/app", s.v.make("database/creds/app"))
	return err
}
func (s *leaky) Check(ctx context.Context, _ *Env) (bool, error) {
	if err := s.use(ctx); err != nil {
		return false, err
	}
	if s.inCheck {
		return false, fmt.Errorf("%w: postgres://u:s3cr3t-pw@db/app", errConnect)
	}
	return false, nil
}
func (s *leaky) Apply(ctx context.Context, env *Env) error {
	if s.printsToo {
		fmt.Fprintln(env.Out, "connecting with s3cr3t-pw")
		fmt.Fprintln(env.Prompt, "and s3cr3t-pw")
	}
	return fmt.Errorf("%w: postgres://u:s3cr3t-pw@db/app", errConnect)
}

func TestWhatAStepSaysOfItsOwnFailureOrPrintsNeverHoldsTheCredential(t *testing.T) {
	for _, tc := range []struct {
		name string
		step *leaky
	}{
		{"an apply that fails", &leaky{printsToo: true}},
		{"a check that fails", &leaky{inCheck: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &vault{}
			tc.step.v = v
			r := runner(t, tc.step)
			r.RevokeCredential = v.revoke
			out := &bytes.Buffer{}
			var events []Event
			env := &Env{Out: out, Prompt: out, Events: func(e Event) { events = append(events, e) }}
			err := r.Run(t.Context(), env)
			if !errors.Is(err, errConnect) {
				t.Fatalf("the error lost its identity: %v", err)
			}
			raw, _ := os.ReadFile(r.AuditPath)
			state, _ := os.ReadFile(r.StatePath)
			all := err.Error() + string(raw) + string(state) + out.String()
			for _, e := range events {
				all += e.Error
			}
			if strings.Contains(all, "s3cr3t-pw") {
				t.Errorf("the password is in the error, the history, the state, an event or the output:\\n%s", all)
			}
			if !strings.Contains(err.Error(), "postgres://u:[redacted]@db/app") {
				t.Errorf("the error should still say what failed, without the password: %v", err)
			}
			if env.Out != io.Writer(out) || env.Prompt != io.Writer(out) {
				t.Error("the run left its own writers on the Env")
			}
		})
	}
	// A run that made no credential changes nothing about what a step says.
	r := runner(t, &leaky{noCredUsed: true, printsToo: true})
	out := &bytes.Buffer{}
	err := r.Run(t.Context(), &Env{Out: out, Prompt: out})
	if err == nil || !strings.Contains(err.Error(), "s3cr3t-pw") || !strings.Contains(out.String(), "s3cr3t-pw") {
		t.Errorf("without a credential nothing is scrubbed: %v\\n%s", err, out.String())
	}
}

// A credential the history can't record is not used: the step gets an error, and
// what was made is revoked.
func TestACredentialTheHistoryCantRecordIsRevokedAndNotUsed(t *testing.T) {
	v := &vault{}
	step := &credStep{name: "connect", v: v, path: "database/creds/app"}
	d := &failingAfter{memDir: &memDir{}, after: 1} // the start line is written, the credential's isn't
	r := &Runner{Steps: []Step{step}, Options: Options{Dir: d, RevokeCredential: v.revoke}}
	out := &bytes.Buffer{}
	err := r.Run(t.Context(), &Env{Out: out, Prompt: out})
	if err == nil || !strings.Contains(err.Error(), "the history couldn't record it") {
		t.Fatalf("err = %v", err)
	}
	if len(step.got) != 0 {
		t.Errorf("the step got the credential: %v", step.got)
	}
	if v.made != 1 || len(v.revoked) != 1 {
		t.Errorf("made %d, revoked %v", v.made, v.revoked)
	}
}

// failingSave is a Dir whose lease saves the state ok times and then fails.
type failingSave struct {
	*memDir
	ok *int
}

func (f failingSave) Lock(ctx context.Context) (store.Lease, error) {
	l, err := f.memDir.Lock(ctx)
	return &failSaveLease{Lease: l, ok: f.ok}, err
}

type failSaveLease struct {
	store.Lease
	ok *int
}

func (l *failSaveLease) SaveState(ctx context.Context, data []byte) error {
	if *l.ok <= 0 {
		return errors.New("the store isn't answering")
	}
	*l.ok--
	return l.Lease.SaveState(ctx, data)
}

// The same when the state can't say the credential exists.
func TestACredentialTheStateCantRecordIsRevokedAndNotUsed(t *testing.T) {
	v := &vault{}
	step := &credStep{name: "connect", v: v, path: "database/creds/app"}
	ok := 1 // the run's own first save; the note of the credential is the second
	r := &Runner{Steps: []Step{step}, Options: Options{Dir: failingSave{&memDir{}, &ok}, RevokeCredential: v.revoke}}
	out := &bytes.Buffer{}
	err := r.Run(t.Context(), &Env{Out: out, Prompt: out})
	if err == nil || !strings.Contains(err.Error(), "the state couldn't record it") {
		t.Fatalf("err = %v", err)
	}
	if len(step.got) != 0 || v.made != 1 || len(v.revoked) != 1 {
		t.Errorf("the step got %v; made %d, revoked %v", step.got, v.made, v.revoked)
	}
}

// laterStep is a step after a gate whose check fails, or that would change
// something, with a message that quotes the credential the run made before it.
type laterStep struct {
	checkErr string
	describe string
}

func (*laterStep) Name() string { return "migrate" }
func (s *laterStep) Check(context.Context, *Env) (bool, error) {
	if s.checkErr != "" {
		return false, errors.New(s.checkErr)
	}
	return false, nil
}
func (*laterStep) Apply(context.Context, *Env) error { return nil }
func (s *laterStep) Describe(context.Context, *Env) (string, error) {
	return s.describe, nil
}

// The plan a gate prints, the events and the history are outlets of their own:
// none of them may show what a later step's check or description says with the
// credential in it.
func TestEveryOutletOfTheRunKeepsTheCredentialOut(t *testing.T) {
	for _, tc := range []struct {
		name string
		step *laterStep
		want string // what the screen should still say
	}{
		{"a check that fails", &laterStep{checkErr: "dial postgres://u:s3cr3t-pw@db/app: refused"}, "check failed: dial postgres://u:[redacted]@db/app: refused"},
		{"a description of the change", &laterStep{describe: "set password to s3cr3t-pw"}, "set password to [redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &vault{}
			connect := &credStep{name: "connect", v: v, path: "database/creds/app"}
			r := runner(t, connect, &Gate{StepName: "go"}, tc.step)
			r.RevokeCredential = v.revoke
			out := &bytes.Buffer{}
			var events []Event
			err := r.Run(t.Context(), &Env{Out: out, Prompt: out, In: strings.NewReader("no\n"), Events: func(e Event) { events = append(events, e) }})
			if err == nil {
				t.Fatal("the gate was declined and the run went on")
			}
			raw, _ := os.ReadFile(r.AuditPath)
			state, _ := os.ReadFile(r.StatePath)
			all := err.Error() + string(raw) + string(state) + out.String()
			asked := false
			for _, e := range events {
				all += e.Text + e.Error + e.Changes
				asked = asked || (e.Event == "ask" && strings.Contains(e.Text, "[redacted]"))
			}
			if strings.Contains(all, "s3cr3t-pw") {
				t.Errorf("the password is in the error, the history, the state, an event or the screen:\\n%s", all)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("the screen should still say what is wrong, without the password (%q):\\n%s", tc.want, out.String())
			}
			if !asked {
				t.Errorf("the ask event should carry the plan, scrubbed: %+v", events)
			}
		})
	}
}

// A dry run's would-apply changes come from the same description.
func TestADryRunsChangesNeverHoldTheCredential(t *testing.T) {
	v := &vault{}
	step := &credStep{name: "connect", v: v, path: "database/creds/app", inCheck: true}
	r := runner(t, step, &laterStep{describe: "set password to s3cr3t-pw"})
	r.RevokeCredential = v.revoke
	out := &bytes.Buffer{}
	var events []Event
	if err := r.Run(t.Context(), &Env{Out: out, Prompt: out, DryRun: true, Events: func(e Event) { events = append(events, e) }}); err != nil {
		t.Fatal(err)
	}
	all := out.String()
	changes := false
	for _, e := range events {
		all += e.Changes + e.Text + e.Error
		changes = changes || strings.Contains(e.Changes, "set password to [redacted]")
	}
	if strings.Contains(all, "s3cr3t-pw") || !changes {
		t.Errorf("changes scrubbed: %v\\n%s", changes, all)
	}
}

// twoSecrets makes two credentials, each with a password of its own, and fails
// quoting the first one after the second was made.
type twoSecrets struct{}

func (twoSecrets) Name() string                              { return "two-secrets" }
func (twoSecrets) Check(context.Context, *Env) (bool, error) { return false, nil }
func (twoSecrets) Apply(ctx context.Context, _ *Env) error {
	for _, k := range []string{"a", "b"} {
		path := "database/creds/" + k
		_, err := cred.From(ctx).Get(ctx, path, func(context.Context) (*cred.Cred, error) {
			return &cred.Cred{ID: path + "/1", Path: path, Expires: time.Now().Add(time.Hour), Data: []byte(`{"password":"pw-` + k + `-1111"}`), Revoke: func(context.Context) error { return nil }}, nil
		})
		if err != nil {
			return err
		}
	}
	return errors.New("failed with pw-a-1111 and pw-b-1111")
}

func TestEveryCredentialOfTheRunIsScrubbedNotOnlyTheLatest(t *testing.T) {
	r := runner(t, twoSecrets{})
	out := &bytes.Buffer{}
	err := r.Run(t.Context(), &Env{Out: out, Prompt: out})
	raw, _ := os.ReadFile(r.AuditPath)
	all := fmt.Sprint(err) + string(raw) + out.String()
	if err == nil || strings.Contains(all, "pw-a-1111") || strings.Contains(all, "pw-b-1111") || !strings.Contains(all, "failed with [redacted] and [redacted]") {
		t.Errorf("err = %v\n%s", err, all)
	}
}

// A program that embeds the engine reads the StepError of a failed run: what it
// holds must not carry the credential either.
func TestTheStepErrorOfAFailedRunDoesNotCarryTheCredential(t *testing.T) {
	v := &vault{}
	r := runner(t, &leaky{v: v, inCheck: true})
	r.RevokeCredential = v.revoke
	out := &bytes.Buffer{}
	err := r.Run(t.Context(), &Env{Out: out, Prompt: out})
	se, ok := errors.AsType[*StepError](err)
	if !ok {
		t.Fatalf("no StepError in %v", err)
	}
	if strings.Contains(se.Err.Error(), "s3cr3t-pw") || strings.Contains(se.Error(), "s3cr3t-pw") || !errors.Is(se, errConnect) {
		t.Errorf("StepError.Err = %v", se.Err)
	}
}
