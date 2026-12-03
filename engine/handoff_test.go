package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"encoding/json/v2"
)

// handoffRun is a run of a manual step that another person answers, in a run
// of its own, and what a test needs to answer it.
type handoffRun struct {
	t      *testing.T
	r      *Runner
	after  *fakeStep
	h      Handoff
	runID  chan string
	accept func(user string, groups []string) string
	out    lockedBuffer
}

// lockedBuffer is what a run writes to while a test, in another goroutine, reads
// what it has said so far.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuffer) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

func (l *lockedBuffer) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Len()
}

// said waits until the run has written all of the words, and reports whether it did
// within the time: what a test waits on instead of a sleep that guesses how long the
// run takes to look.
func (l *lockedBuffer) said(within time.Duration, words ...string) bool {
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(time.Millisecond) {
		out, all := l.String(), true
		for _, w := range words {
			all = all && strings.Contains(out, w)
		}
		if all {
			return true
		}
	}
	return false
}

func newHandoffRun(t *testing.T, gate bool) *handoffRun {
	t.Helper()
	after := &fakeStep{name: "after"}
	var first Step = &Manual{StepName: "promote", Instruction: "Promote the replica in the console."}
	if gate {
		first = &Gate{StepName: "promote", Summary: "Go live."}
	}
	h := &handoffRun{t: t, r: runner(t, first, after), after: after, runID: make(chan string, 4)}
	h.accept = func(user string, _ []string) string {
		if user == Operator() {
			return "that is the person running it"
		}
		return ""
	}
	h.h = Handoff{
		Who:     "group dba, not the person running it",
		Accept:  func(u string, g []string) string { return h.accept(u, g) },
		Command: func(run, step string) string { h.runID <- run; return "tool runs confirm " + run + " " + step },
	}
	h.r.Handoffs = map[string]Handoff{"promote": h.h}
	h.r.ConfirmPoll = 5 * time.Millisecond
	return h
}

// answer appends the line a confirmation or a decline appends.
func (h *handoffRun) answer(run string, rec map[string]any) {
	h.t.Helper()
	rec["run_id"], rec["step"] = run, "promote"
	if rec["via"] == nil {
		rec["via"] = "confirm"
	}
	if rec["process"] == nil {
		rec["process"] = fingerprint(h.r.Version, h.r.Steps)
	}
	rec["time"] = time.Now().UTC()
	line, err := json.Marshal(rec)
	if err != nil {
		h.t.Fatal(err)
	}
	f, err := os.OpenFile(h.r.AuditPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		h.t.Fatal(err)
	}
}

// waiting returns the run's ID once the run is waiting for the answer: it has appended its
// awaiting line and shown what the other person types. The ID is given out earlier, by
// the hook that builds the command, and an answer written before the awaiting line is
// older than it, which a run doesn't read: it is the answer to another ask. A test that
// answers waits here, not for a sleep that guesses how long the run takes to get there.
func (h *handoffRun) waiting() string {
	h.t.Helper()
	run := <-h.runID
	if !h.out.said(10*time.Second, "they type: ") {
		h.t.Error("the run didn't say what to type in 10 s")
	}
	return run
}

func (h *handoffRun) run(ctx context.Context) error {
	return h.r.Run(ctx, &Env{Out: &h.out, Prompt: &h.out, In: noRead{h.t}})
}

func TestHandedOffStepWaitsForAnotherPersonAndGoesOn(t *testing.T) {
	h := newHandoffRun(t, false)
	h.r.ConfirmWait = 10 * time.Second
	h.h.Note = "the state is local"
	h.r.Handoffs = map[string]Handoff{"promote": h.h}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		run := h.waiting()
		h.answer(run, map[string]any{"result": "confirmed", "user": "dana"})
	}()
	if err := h.run(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	wg.Wait()
	if h.after.applies != 1 {
		t.Errorf("after applied %d times", h.after.applies)
	}
	recs := readAudit(t, h.r.AuditPath)
	// awaiting; dana's line; the run's own record naming both; the next step.
	if got := results(recs); !equalResults(got, Awaiting, Confirmed, Confirmed, Applied) {
		t.Fatalf("results %v", got)
	}
	awaiting, mine := recs[0], recs[2]
	if awaiting.Kind != "manual" || awaiting.User != Operator() || !strings.Contains(awaiting.Who, "group dba") {
		t.Errorf("awaiting line: %+v", awaiting)
	}
	if mine.User != Operator() || mine.ConfirmedBy != "dana" || mine.Kind != "manual" {
		t.Errorf("the run's record of it: %+v", mine)
	}
	for _, want := range []string{"awaiting    promote", "Promote the replica in the console.", "waiting for group dba", "they type: tool runs confirm", "note: the state is local", "confirmed by dana"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, h.out.String())
		}
	}
}

func equalResults(got []Result, want ...Result) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestHandedOffStepStopsWithNeedsPersonAndResumeUsesALaterAnswer(t *testing.T) {
	h := newHandoffRun(t, false) // ConfirmWait 0: stop at once
	var got *StepError
	err := h.run(t.Context())
	if !errors.Is(err, ErrNeedsPerson) || !errors.As(err, &got) || got.Phase != "ask" || !Awaited(err) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "waiting for group dba") || !strings.Contains(err.Error(), "--resume goes on") {
		t.Errorf("err = %v", err)
	}
	run := <-h.runID
	recs := readAudit(t, h.r.AuditPath)
	if !equalResults(results(recs), Awaiting, Failed) || recs[1].Kind != "manual" {
		t.Fatalf("a stop at a handed-off step reads as a manual step that failed: %+v", recs)
	}
	if h.after.applies != 0 {
		t.Error("the step after it ran")
	}
	// Someone answers after the run stopped; --resume finds the answer and goes on.
	h.answer(run, map[string]any{"result": "confirmed", "user": "dana"})
	h.r.Resume = true
	h.out.Reset()
	if err := h.run(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	if h.after.applies != 1 {
		t.Errorf("after applied %d times", h.after.applies)
	}
	if strings.Contains(h.out.String(), "awaiting") {
		t.Errorf("it awaited an answer it had:\n%s", h.out.String())
	}
	last := readAudit(t, h.r.AuditPath)
	if mine := last[len(last)-2]; mine.Result != Confirmed || mine.ConfirmedBy != "dana" || mine.Via != "" {
		t.Errorf("the run's record: %+v", mine)
	}
}

func TestHandedOffStepDeclined(t *testing.T) {
	h := newHandoffRun(t, false)
	h.r.ConfirmWait = 10 * time.Second
	go func() {
		run := h.waiting()
		h.answer(run, map[string]any{"result": "refused", "user": "dana", "error": "the dashboard still shows writes"})
	}()
	err := h.run(t.Context())
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "declined by dana: the dashboard still shows writes") {
		t.Fatalf("err = %v", err)
	}
	if h.after.applies != 0 {
		t.Error("the step after it ran")
	}
	recs := readAudit(t, h.r.AuditPath)
	if got := results(recs); !equalResults(got, Awaiting, Refused, Refused) || recs[2].User != Operator() || recs[2].Kind != "manual" {
		t.Errorf("%+v", recs)
	}
	// --resume asks again: a decline is not an answer to the next ask.
	h.r.Resume, h.r.ConfirmWait = true, 0
	if err := h.run(t.Context()); !Awaited(err) {
		t.Errorf("resume after a decline: %v", err)
	}
}

func TestHandedOffStepIgnoresAnswersTheRunDoesNotAccept(t *testing.T) {
	h := newHandoffRun(t, false)
	h.r.ConfirmWait = 10 * time.Second
	go func() {
		run := h.waiting()
		h.answer(run, map[string]any{"result": "confirmed", "user": Operator()})                    // the runner
		h.answer(run, map[string]any{"result": "confirmed", "user": "mallory", "process": "other"}) // another version of the steps
		h.answer(run, map[string]any{"result": "confirmed", "user": "dana", "via": "typed"})        // not by the command
		// The run reads the newest answer first and stops at the one it accepts, so
		// erin's comes only once it has looked at the three above and said why it
		// ignored them: a sleep would guess how soon its first look is.
		h.out.said(10*time.Second, "ignored the confirmed of step promote by "+Operator(), "by mallory: it was made against another version of the steps")
		h.answer(run, map[string]any{"result": "confirmed", "user": "erin"})
	}()
	if err := h.run(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	recs := readAudit(t, h.r.AuditPath)
	var mine auditRecord
	for _, r := range recs {
		if r.Via == "" && r.Result == Confirmed {
			mine = r
		}
	}
	if mine.ConfirmedBy != "erin" {
		t.Errorf("confirmed by %q, want erin: %+v", mine.ConfirmedBy, recs)
	}
	out := h.out.String()
	for _, want := range []string{"ignored the confirmed of step promote by " + Operator() + ": that is the person running it", "by mallory: it was made against another version of the steps"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "ignored") != 2 {
		t.Errorf("each ignored line is said once:\n%s", out)
	}
}

func TestHandedOffGateIsNotPassedByYes(t *testing.T) {
	h := newHandoffRun(t, true)
	err := h.r.Run(t.Context(), &Env{Out: &h.out, Prompt: &h.out, Yes: true})
	if !Awaited(err) {
		t.Fatalf("a gate with --yes: %v", err)
	}
	recs := readAudit(t, h.r.AuditPath)
	if recs[0].Kind != "gate" || recs[0].Result != Awaiting || recs[0].Yes {
		t.Errorf("%+v", recs[0])
	}
}

func TestHandedOffStepDoneIsSkippedAndStoppedByTheContext(t *testing.T) {
	// A step whose Done says it is done isn't asked of anyone.
	h := newHandoffRun(t, false)
	h.r.Steps[0] = &Manual{StepName: "promote", Instruction: "x", Done: func(context.Context, *Env) (bool, error) { return true, nil }}
	if err := h.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if recs := readAudit(t, h.r.AuditPath); !equalResults(results(recs), Skipped, Applied) {
		t.Errorf("%+v", recs)
	}
	// Stopped while it waits: the context's cause, and the awaiting line stays.
	h = newHandoffRun(t, false)
	h.r.ConfirmWait = time.Minute
	ctx, cancel := context.WithCancelCause(t.Context())
	go func() { h.waiting(); cancel(errors.New("stopped by test")) }()
	if err := h.run(ctx); err == nil || !strings.Contains(err.Error(), "stopped by test") {
		t.Errorf("err = %v", err)
	}
}

func TestFindAnswerStopsWhereTheAnswerIsUsedUp(t *testing.T) {
	h := newHandoffRun(t, false)
	lines := []map[string]any{
		{"result": "awaiting"},
		{"result": "confirmed", "user": "dana"},
		{"result": "confirmed", "user": Operator(), "via": "", "confirmed_by": "dana"}, // the run took it
		{"result": "awaiting"}, // asked again, as a gate is when its values change
	}
	for _, l := range lines {
		h.answer("run-1", l)
	}
	// Lines of another run, and of another step, between do not matter.
	got, err := findAnswer(t.Context(), h.r.backingAudit(), "run-1", "promote", fingerprint(h.r.Version, h.r.Steps), h.h, &h.out, map[string]bool{})
	if err != nil || got != nil {
		t.Fatalf("a used-up answer was found again: %+v %v", got, err)
	}
	h.answer("run-1", map[string]any{"result": "confirmed", "user": "erin"})
	got, err = findAnswer(t.Context(), h.r.backingAudit(), "run-1", "promote", fingerprint(h.r.Version, h.r.Steps), h.h, &h.out, map[string]bool{})
	if err != nil || got == nil || got.User != "erin" {
		t.Fatalf("the newest answer: %+v %v", got, err)
	}
	// An answer of another run, or of another step, isn't this step's.
	h3 := newHandoffRun(t, false)
	h3.answer("run-1", map[string]any{"result": "awaiting"})
	h3.answer("run-2", map[string]any{"result": "confirmed", "user": "dana"})
	line, _ := json.Marshal(map[string]any{"run_id": "run-1", "step": "elsewhere", "result": "confirmed", "user": "dana", "via": "confirm", "time": time.Now().UTC()})
	f, _ := os.OpenFile(h3.r.AuditPath, os.O_APPEND|os.O_WRONLY, 0o644)
	f.Write(append(line, '\n'))
	f.Close()
	if got, err := findAnswer(t.Context(), h3.r.backingAudit(), "run-1", "promote", fingerprint(h3.r.Version, h3.r.Steps), h3.h, &h3.out, map[string]bool{}); err != nil || got != nil {
		t.Fatalf("an answer of another run or step: %+v %v", got, err)
	}
	// An answer of an earlier ask isn't one of a later ask, even when the run
	// never recorded taking it.
	h2 := newHandoffRun(t, false)
	for _, l := range []map[string]any{{"result": "awaiting"}, {"result": "confirmed", "user": "dana"}, {"result": "awaiting"}} {
		h2.answer("run-3", l)
	}
	if got, err := findAnswer(t.Context(), h2.r.backingAudit(), "run-3", "promote", fingerprint(h2.r.Version, h2.r.Steps), h2.h, &h2.out, map[string]bool{}); err != nil || got != nil {
		t.Fatalf("the answer of an earlier ask: %+v %v", got, err)
	}
	if other, _ := findAnswer(t.Context(), h.r.backingAudit(), "run-2", "promote", "", h.h, &h.out, map[string]bool{}); other != nil {
		t.Errorf("another run's answer: %+v", other)
	}
}

func TestHandoffNeedsAnAuditLogAndDryRunSaysWhoWouldBeAsked(t *testing.T) {
	r := &Runner{Steps: []Step{&Manual{StepName: "promote", Instruction: "x"}}, Options: Options{Handoffs: map[string]Handoff{"promote": {Who: "group dba"}}}}
	if err := r.Run(t.Context(), &Env{}); err == nil || !strings.Contains(err.Error(), "audit log") {
		t.Errorf("err = %v", err)
	}
	h := newHandoffRun(t, false)
	var events []Event
	env := &Env{Out: &h.out, DryRun: true, Events: func(e Event) { events = append(events, e) }}
	if err := h.r.Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Result == WouldAsk && e.HandedOff && strings.Contains(e.Who, "group dba") {
			found = true
		}
	}
	if !found {
		t.Errorf("events %+v", events)
	}
}

func TestAwaitingIsToldToTheCaller(t *testing.T) {
	h := newHandoffRun(t, false)
	var told []string
	h.r.Awaiting = func(step, who, command string) { told = append(told, step+"|"+who+"|"+command) }
	_ = h.run(t.Context())
	if len(told) != 1 || !strings.HasPrefix(told[0], "promote|group dba") || !strings.Contains(told[0], "tool runs confirm") {
		t.Errorf("told %v", told)
	}
}
