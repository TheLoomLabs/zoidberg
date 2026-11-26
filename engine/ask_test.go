package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/store"
)

// runner returns a Runner with state and audit files in a temp dir.
func runner(t *testing.T, s ...Step) *Runner {
	dir := t.TempDir()
	return &Runner{Steps: s, Options: Options{
		StatePath: filepath.Join(dir, "state.json"),
		AuditPath: filepath.Join(dir, "audit.jsonl"),
	}}
}

// noRead fails the test if anything reads it.
type noRead struct{ t *testing.T }

func (r noRead) Read([]byte) (int, error) {
	r.t.Error("input was read")
	return 0, io.EOF
}

func wantResults(t *testing.T, r *Runner, want ...Result) []auditRecord {
	t.Helper()
	recs := readAudit(t, r.AuditPath)
	if got := results(recs); !slices.Equal(got, want) {
		t.Errorf("audit results = %v, want %v", got, want)
	}
	return recs
}

func TestManualAndGateConfirmed(t *testing.T) {
	after := &fakeStep{name: "after"}
	r := runner(t,
		&Manual{StepName: "rotate", Instruction: "Rotate the key.\n\nThen tell the team."},
		&Gate{StepName: "go", Summary: "Restarts production."},
		after)
	var out bytes.Buffer
	if err := r.Run(t.Context(), &Env{Out: &out, In: strings.NewReader("yes\n Y \n")}); err != nil {
		t.Fatal(err)
	}
	if after.applies != 1 {
		t.Errorf("after applied %d times, want 1", after.applies)
	}
	want := "asking      rotate\n    Rotate the key.\n\n    Then tell the team.\n" +
		"Type yes when this is done; anything else stops the run: confirmed   rotate\n" +
		"asking      go\n    Restarts production.\n" +
		"Proceed? Type yes to go on; anything else stops the run: confirmed   go\n" +
		"applied     after\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	recs := wantResults(t, r, Confirmed, Confirmed, Applied)
	for _, rec := range recs[:2] {
		if rec.User != Operator() || rec.User == "" || rec.Yes {
			t.Errorf("%s: user %q, yes %v; want user %q, no yes", rec.Step, rec.User, rec.Yes, Operator())
		}
	}
	if recs[2].User != "" {
		t.Errorf("an applied step records user %q", recs[2].User)
	}
}

func TestRefuseThenResume(t *testing.T) {
	before, after := &fakeStep{name: "before"}, &fakeStep{name: "after"}
	r := runner(t, before, &Manual{StepName: "by-hand", Instruction: "Do it."}, after)

	err := r.Run(t.Context(), &Env{In: strings.NewReader("not yet\n")})
	stepErr, ok := errors.AsType[*StepError](err)
	if !ok || stepErr.Step != "by-hand" || stepErr.Phase != "ask" || !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want a refused ask of by-hand", err)
	}
	if after.checks != 0 {
		t.Error("the run went on after a refusal")
	}
	recs := wantResults(t, r, Applied, Refused)
	if recs[1].User != Operator() || recs[1].Error == "" {
		t.Errorf("refusal record: %+v", recs[1])
	}
	if strings.Contains(recs[1].Error, "not yet") {
		t.Error("the audit log records the typed answer")
	}

	r.Resume = true
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("yes\n")}); err != nil {
		t.Fatal(err)
	}
	wantResults(t, r, Applied, Refused, Resumed, Confirmed, Applied)
	if before.applies != 1 || after.applies != 1 {
		t.Errorf("applies: before %d, after %d; want 1 each", before.applies, after.applies)
	}
}

func TestManualDoneSkipsAsking(t *testing.T) {
	calls := 0
	r := runner(t, &Manual{StepName: "by-hand", Instruction: "Do it.",
		Done: func(context.Context, *Env) (bool, error) { calls++; return true, nil }})
	if err := r.Run(t.Context(), &Env{In: noRead{t}}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("Done called %d times, want 1", calls)
	}
	wantResults(t, r, Skipped)

	// A failing Done fails the step's check, as any Check does.
	r = runner(t, &Manual{StepName: "by-hand",
		Done: func(context.Context, *Env) (bool, error) { return false, errors.New("boom") }})
	err := r.Run(t.Context(), &Env{In: noRead{t}})
	if stepErr, ok := errors.AsType[*StepError](err); !ok || stepErr.Phase != "check" {
		t.Errorf("err = %v, want a check error", err)
	}
}

func TestYesPassesGatesNotManualSteps(t *testing.T) {
	after := &fakeStep{name: "after"}
	r := runner(t, &Gate{StepName: "go"}, &Manual{StepName: "by-hand"}, after)
	var out bytes.Buffer
	err := r.Run(t.Context(), &Env{Out: &out, Yes: true})
	if stepErr, ok := errors.AsType[*StepError](err); !ok || stepErr.Step != "by-hand" || !strings.Contains(err.Error(), "not a terminal") {
		t.Fatalf("err = %v, want by-hand to fail for lack of input", err)
	}
	recs := wantResults(t, r, Confirmed, Failed)
	if !recs[0].Yes || recs[0].User != Operator() {
		t.Errorf("gate record: %+v, want yes and the user", recs[0])
	}
	if strings.Contains(out.String(), "asking") {
		t.Errorf("--yes asked:\n%s", out.String())
	}

	// With someone at the terminal, --yes still leaves the manual step to them.
	r = runner(t, &Gate{StepName: "go"}, &Manual{StepName: "by-hand"}, after)
	if err := r.Run(t.Context(), &Env{Yes: true, In: strings.NewReader("yes\n")}); err != nil {
		t.Fatal(err)
	}
	recs = wantResults(t, r, Confirmed, Confirmed, Applied)
	if !recs[0].Yes || recs[1].Yes {
		t.Errorf("yes flags: gate %v, manual %v; want true, false", recs[0].Yes, recs[1].Yes)
	}
}

func TestDryRunNeverAsks(t *testing.T) {
	var out bytes.Buffer
	r := runner(t,
		&Gate{StepName: "go", Summary: "Restarts production."},
		&Manual{StepName: "by-hand", Instruction: "Line one.\nLine two."},
		&Manual{StepName: "checked", Done: func(context.Context, *Env) (bool, error) { return true, nil }})
	if err := r.Run(t.Context(), &Env{Out: &out, DryRun: true, In: noRead{t}}); err != nil {
		t.Fatal(err)
	}
	want := "would-ask   go\n    Restarts production.\n" +
		"would-ask   by-hand\n    Line one.\n    Line two.\n" +
		"would-skip  checked\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestNoInputFailsFast(t *testing.T) {
	for _, s := range []Step{&Gate{StepName: "go"}, &Manual{StepName: "by-hand"}} {
		r := runner(t, s)
		err := r.Run(t.Context(), &Env{})
		if _, ok := errors.AsType[*StepError](err); !ok || !strings.Contains(err.Error(), "not a terminal") || !errors.Is(err, ErrNeedsPerson) {
			t.Errorf("%s: err = %v, want a StepError that is ErrNeedsPerson", s.Name(), err)
		}
		wantResults(t, r, Failed)
	}
	if err := runner(t, &Gate{StepName: "go"}).Run(t.Context(), &Env{}); !strings.Contains(err.Error(), "--yes") {
		t.Errorf("a gate's error doesn't mention --yes: %v", err)
	}

	r := runner(t, &Manual{StepName: "by-hand"})
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("")}); err == nil || !strings.Contains(err.Error(), "input ended") {
		t.Errorf("empty input: err = %v", err)
	}
	wantResults(t, r, Failed)
}

// cancelOnQuestion cancels shortly after the run has written its question,
// so the cancel comes while the run waits for the answer. A timer started
// with the test can fire before a loaded machine has started the run, and a
// run cancelled before its first step writes no step line; and a cancel from
// inside Write would come before the run starts to read, never testing that
// a read in progress stops.
type cancelOnQuestion struct{ cancel func() }

func (c cancelOnQuestion) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "stops the run: ") {
		time.AfterFunc(20*time.Millisecond, c.cancel)
	}
	return len(p), nil
}

func TestCancelWhileAsking(t *testing.T) {
	pr, pw := io.Pipe() // never written: the answer never comes
	defer pw.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := runner(t, &Manual{StepName: "by-hand"})
	done := make(chan error)
	go func() { done <- r.Run(ctx, &Env{In: pr, Prompt: cancelOnQuestion{cancel}}) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return after cancel")
	}
	wantResults(t, r, Failed)
}

func TestGatePlan(t *testing.T) {
	var out bytes.Buffer
	r := runner(t,
		&Gate{StepName: "go"},
		&fakeStep{name: "done", done: true},
		&fakeStep{name: "todo"},
		&Manual{StepName: "by-hand"},
		&fakeStep{name: "broken", checkErr: errors.New("no db yet")},
		&Gate{StepName: "next-gate"},
		&fakeStep{name: "later"})
	err := r.Run(t.Context(), &Env{Out: &out, In: strings.NewReader("no\n")})
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v", err)
	}
	want := "asking      go\n" +
		"    would-skip  done\n" +
		"    would-apply todo\n" +
		"    would-ask   by-hand\n" +
		"    unknown     broken (check failed: no db yet)\n" +
		"Proceed? Type yes to go on; anything else stops the run: refused     go\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// readsAfterPrompt records how much output there was at each read.
type readsAfterPrompt struct {
	out   *bytes.Buffer
	at    []int
	input *strings.Reader
}

func (r *readsAfterPrompt) Read(p []byte) (int, error) {
	r.at = append(r.at, r.out.Len())
	return r.input.Read(p)
}

func TestInputReadOnlyWhileAsking(t *testing.T) {
	var out bytes.Buffer
	in := &readsAfterPrompt{out: &out, input: strings.NewReader("yes\n")}
	r := runner(t, &fakeStep{name: "first"}, &Manual{StepName: "by-hand"}, &fakeStep{name: "last"})
	if err := r.Run(t.Context(), &Env{Out: &out, In: in}); err != nil {
		t.Fatal(err)
	}
	prompt := strings.Index(out.String(), "anything else stops the run: ") + len("anything else stops the run: ")
	if len(in.at) != 1 || in.at[0] != prompt {
		t.Errorf("reads at output offsets %v, want one read at %d (after the prompt)", in.at, prompt)
	}

	// No step asks: nothing is read.
	if err := runner(t, &fakeStep{name: "only"}).Run(t.Context(), &Env{In: noRead{t}}); err != nil {
		t.Fatal(err)
	}
}

// With Prompt set, everything the operator reads before answering goes
// there, and Out gets only the step results.
func TestPromptSeparateFromOut(t *testing.T) {
	var out, prompt bytes.Buffer
	r := runner(t,
		&Gate{StepName: "go"},
		&Manual{StepName: "by-hand", Instruction: "Do it."},
		&fakeStep{name: "after"})
	if err := r.Run(t.Context(), &Env{Out: &out, Prompt: &prompt, In: strings.NewReader("yes\nyes\n")}); err != nil {
		t.Fatal(err)
	}
	if want := "confirmed   go\nconfirmed   by-hand\napplied     after\n"; out.String() != want {
		t.Errorf("out:\n%s\nwant:\n%s", out.String(), want)
	}
	want := "asking      go\n" +
		"    would-ask   by-hand\n" +
		"    would-apply after\n" +
		"Proceed? Type yes to go on; anything else stops the run: " +
		"asking      by-hand\n    Do it.\n" +
		"Type yes when this is done; anything else stops the run: "
	if prompt.String() != want {
		t.Errorf("prompt:\n%s\nwant:\n%s", prompt.String(), want)
	}
}

// zeros is endless input without a line end, like /dev/zero.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestEndlessAnswerIsCut(t *testing.T) {
	r := runner(t, &Gate{StepName: "go"})
	err := r.Run(t.Context(), &Env{In: zeros{}})
	if err == nil || !strings.Contains(err.Error(), "no line end within 4096 bytes") {
		t.Fatalf("err = %v", err)
	}
	wantResults(t, r, Failed)

	// A line longer than the limit fails the same way, even with a line end.
	r = runner(t, &Gate{StepName: "go"})
	err = r.Run(t.Context(), &Env{In: strings.NewReader(strings.Repeat("y", 5000) + "\n")})
	if err == nil || errors.Is(err, ErrRefused) {
		t.Errorf("a 5000-byte answer: err = %v, want a failure", err)
	}
}

// discarding records what had been shown when Discard was called.
type discarding struct {
	io.Reader
	prompt *bytes.Buffer
	at     []string
}

func (d *discarding) Discard() error {
	d.at = append(d.at, d.prompt.String())
	return nil
}

// Input typed earlier is dropped just before each question: after the
// instruction and the plan, before the question itself, so an answer to
// the question is never dropped.
func TestDiscardBeforeQuestion(t *testing.T) {
	var prompt bytes.Buffer
	in := &discarding{Reader: strings.NewReader("yes\nyes\n"), prompt: &prompt}
	r := runner(t, &Gate{StepName: "go"}, &Manual{StepName: "by-hand", Instruction: "Do it."})
	if err := r.Run(t.Context(), &Env{Prompt: &prompt, In: in}); err != nil {
		t.Fatal(err)
	}
	if len(in.at) != 2 {
		t.Fatalf("Discard called %d times, want 2", len(in.at))
	}
	if first := in.at[0]; !strings.HasSuffix(first, "    would-ask   by-hand\n") {
		t.Errorf("first Discard after %q, want it right after the plan", first)
	}
	if second := in.at[1]; !strings.HasSuffix(second, "    Do it.\n") {
		t.Errorf("second Discard after %q, want it right after the instruction", second)
	}
}

// A gate passed with some parameter values asks again when the run is
// resumed with others: the plan the person confirmed may have shown the old
// ones. A manual step already done stays done, and a resume with the
// values the gate was passed with skips it as before.
func TestGateAsksAgainWhenParamsChange(t *testing.T) {
	r := runner(t,
		&fakeStep{name: "build"},
		&Gate{StepName: "go-live", Summary: "Go live."},
		&Manual{StepName: "warn", Instruction: "Warn the users."},
		&Manual{StepName: "announce", Instruction: "Announce it."},
		&fakeStep{name: "switch"},
	)
	r.Params = map[string]string{"version": "1.4.0", "notice": "5"}
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("yes\nyes\nno\n")}); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want a refusal", err)
	}

	// Without a person to ask, the gate needs one again.
	r.Resume = true
	r.Params = map[string]string{"version": "1.4.0", "notice": "60"}
	var prompt strings.Builder
	if err := r.Run(t.Context(), &Env{Prompt: &prompt}); !errors.Is(err, ErrNeedsPerson) {
		t.Fatalf("err = %v, want ErrNeedsPerson at the gate", err)
	}
	if want := "gate go-live was passed with other parameter values; asking again\n"; !strings.Contains(prompt.String(), want) {
		t.Errorf("prompt lacks %q:\n%s", want, prompt.String())
	}

	// A person confirms it for the new values; the done manual step isn't
	// asked again.
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("yes\nyes\n")}); err != nil {
		t.Fatal(err)
	}
	recs := wantResults(t, r,
		Applied, Confirmed, Confirmed, Refused, // notice 5
		Resumed, Failed, // notice 60, no one to ask
		Resumed, Confirmed, Resumed, Confirmed, Applied) // notice 60, asked
	if recs[7].Step != "go-live" || recs[8].Step != "warn" {
		t.Errorf("records 7, 8: %s, %s; want go-live asked, warn resumed", recs[7].Step, recs[8].Step)
	}

	// The same values again: the gate passed with them stays passed.
	st, err := loadState(t.Context(), store.Files(r.StatePath, ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := st.GateParams["go-live"]["notice"]; got != "60" {
		t.Errorf("gate passed with notice %q, want 60", got)
	}
	st.Completed = slices.DeleteFunc(st.Completed, func(s string) bool { return s == "switch" })
	if err := saveState(t.Context(), store.Files(r.StatePath, ""), st); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(t.Context(), &Env{In: noRead{t}}); err != nil {
		t.Fatal(err)
	}
}

// A gate with Plan shows its Summary, then the plan.
func TestGateSummaryAndPlan(t *testing.T) {
	r := runner(t, &Gate{StepName: "go", Summary: "Run against prod.", Plan: true}, &fakeStep{name: "change"})
	var events []Event
	if err := r.Run(t.Context(), &Env{Events: collect(&events), In: strings.NewReader("yes\n"), Prompt: io.Discard}); err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, e := range events {
		if e.Event == "ask" {
			asked++
			if e.Text != "Run against prod.\n\nwould-apply change" {
				t.Errorf("ask text = %q", e.Text)
			}
		}
	}
	if asked != 1 {
		t.Errorf("%d ask events", asked)
	}
}

// A gate's plan can hold a check's error, which can hold a remote server's
// text: the prompt shows its control characters as escapes, and the ask
// event keeps the text exact.
func TestPlanEscapesControlCharacters(t *testing.T) {
	r := runner(t, &Gate{StepName: "go"}, &fakeStep{name: "probe", checkErr: errors.New("bad \x1b]0;pwned\x07")})
	var prompt bytes.Buffer
	var events []Event
	r.Run(t.Context(), &Env{In: strings.NewReader("no\n"), Prompt: &prompt, Events: collect(&events)})
	if strings.ContainsAny(prompt.String(), "\x1b\x07") || !strings.Contains(prompt.String(), `bad \x1b]0;pwned\x07`) {
		t.Errorf("prompt:\n%q", prompt.String())
	}
	if len(events) < 3 || !strings.Contains(events[2].Text, "bad \x1b]0;pwned\x07") {
		t.Errorf("ask event: %+v", events)
	}
}

// A manual step and a gate say which they are in the audit log, so a report
// can tell the steps worth automating from the gates; a step whose Done says
// it is done never asked and says nothing.
func TestAuditKind(t *testing.T) {
	r := runner(t,
		&Manual{StepName: "by-hand"},
		&Gate{StepName: "go"},
		&Gate{StepName: "go-yes"},
		&Manual{StepName: "already", Done: func(context.Context, *Env) (bool, error) { return true, nil }},
	)
	// The first gate is answered; --yes passes only gates, so the same
	// run is run twice: once to the first gate, then resumed with --yes.
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("yes\nyes\nno\n")}); err == nil {
		t.Fatal("the third answer should refuse")
	}
	r.Resume = true
	if err := r.Run(t.Context(), &Env{Yes: true}); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, rec := range readAudit(t, r.AuditPath) {
		got[rec.Step+" "+string(rec.Result)] = rec.Kind
	}
	want := map[string]string{
		"by-hand confirmed": "manual", "go confirmed": "gate", "go-yes refused": "gate", "go-yes confirmed": "gate",
		"already skipped": "", "by-hand resumed": "", "go resumed": "",
	}
	if !maps.Equal(got, want) {
		t.Errorf("kinds = %v, want %v", got, want)
	}
}

// A gate's name, which can come from data, is escaped in the line that says it
// asks again.
func TestGateAsksAgainNameEscaped(t *testing.T) {
	const name = "go\x1b[31m-live\u202e"
	r := runner(t, &Gate{StepName: name, Summary: "Go live."})
	r.Params = map[string]string{"notice": "5"}
	if err := r.Run(t.Context(), &Env{In: strings.NewReader("yes\n")}); err != nil {
		t.Fatal(err)
	}
	r.Resume = true
	r.Params = map[string]string{"notice": "60"}
	var prompt strings.Builder
	if err := r.Run(t.Context(), &Env{Prompt: &prompt}); !errors.Is(err, ErrNeedsPerson) {
		t.Fatalf("err = %v, want ErrNeedsPerson", err)
	}
	if want := `gate go\x1b[31m-live\u202e was passed with other parameter values; asking again` + "\n"; !strings.Contains(prompt.String(), want) {
		t.Errorf("prompt lacks %q:\n%q", want, prompt.String())
	}
	if strings.ContainsAny(prompt.String(), "\x1b\u202e") {
		t.Errorf("prompt has a raw control character: %q", prompt.String())
	}
}
