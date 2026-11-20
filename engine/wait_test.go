package engine

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// stepEvents runs s and returns its step events.
func stepEvents(t *testing.T, ctx context.Context, s Step, env *Env) ([]Event, error) {
	t.Helper()
	var events []Event
	env.Events = func(e Event) {
		if e.Event == "step" {
			events = append(events, e)
		}
	}
	err := (&Runner{Steps: []Step{s}}).Run(ctx, env)
	return events, err
}

// A waiting step checks again every Poll until its check says done, and
// never applies.
func TestWaitDoneAfterPolls(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{}, {}, {done: true}}, applies: []error{nil}}
	s := Limit(f, Limits{Poll: 10 * time.Millisecond, Within: time.Minute})
	recs, err := runLimited(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if f.nChecks != 3 || f.nApplies != 0 {
		t.Errorf("%d checks, %d applies; want 3 and 0", f.nChecks, f.nApplies)
	}
	if len(recs) != 1 || recs[0].Result != Waited || recs[0].Checks != 3 || recs[0].Waited != "0s" {
		t.Errorf("audit = %+v", recs)
	}

	f = &flaky{name: "export", checks: []checkAnswer{{}, {}, {done: true}}, applies: []error{nil}}
	events, err := stepEvents(t, t.Context(), Limit(f, Limits{Poll: 10 * time.Millisecond, Within: time.Minute}), &Env{})
	want := []Event{
		{V: EventVersion, Event: "step", Step: "export", Result: Waiting, Wait: "10ms", Within: "1m"},
		{V: EventVersion, Event: "step", Step: "export", Result: Waited, Checks: 3, Waited: "0s"},
	}
	if err != nil || !reflect.DeepEqual(events, want) {
		t.Errorf("err %v, events = %+v\nwant %+v", err, events, want)
	}
	var out bytes.Buffer
	for _, e := range want {
		writeText(&out, e)
	}
	if got, want := out.String(), "waiting     export (not done; checking every 10ms for up to 1m)\nwaited      export (done after 0s, 3 checks)\n"; got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

// A waiting step whose check says done at once is skipped, with no wait.
func TestWaitDoneAtOnce(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{done: true}}, applies: []error{nil}}
	recs, err := runLimited(t, Limit(f, Limits{Poll: time.Hour, Within: time.Hour}))
	if err != nil || len(recs) != 1 || recs[0].Result != Skipped || recs[0].Checks != 0 {
		t.Errorf("err %v, audit %+v", err, recs)
	}
}

// When Within passes, the step fails, and isn't tried again.
func TestWaitDeadline(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{}}, applies: []error{nil}}
	start := time.Now()
	recs, err := runLimited(t, Limit(f, Limits{Poll: 10 * time.Millisecond, Within: 50 * time.Millisecond, Attempts: 3, Wait: time.Millisecond}))
	elapsed := time.Since(start)
	notDone, ok := errors.AsType[*NotDoneError](err)
	stepErr, _ := errors.AsType[*StepError](err)
	if !ok || notDone.After != 50*time.Millisecond || notDone.Checks != f.nChecks || stepErr.Phase != "wait" {
		t.Fatalf("err = %v", err)
	}
	if want := "step \"export\": wait: not done after 50ms ("; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start %q", err, want)
	}
	if f.nChecks < 3 || f.nChecks > 7 || f.nApplies != 0 || elapsed < 50*time.Millisecond || elapsed > 2*time.Second {
		t.Errorf("%d checks, %d applies in %v", f.nChecks, f.nApplies, elapsed)
	}
	if got, want := attempts(recs), []string{"failed 1"}; !slices.Equal(got, want) || recs[0].Checks != f.nChecks {
		t.Errorf("audit = %v, checks %d", got, recs[0].Checks)
	}
}

// A Poll longer than what is left of Within waits only until Within.
func TestWaitPollPastDeadline(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{}}, applies: []error{nil}}
	start := time.Now()
	_, err := runLimited(t, Limit(f, Limits{Poll: time.Hour, Within: 30 * time.Millisecond}))
	if _, ok := errors.AsType[*NotDoneError](err); !ok || f.nChecks != 2 || time.Since(start) > 2*time.Second {
		t.Errorf("err %v, %d checks after %v", err, f.nChecks, time.Since(start))
	}
}

// A dry run checks once and doesn't wait; the step changes nothing.
func TestWaitDryRun(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{}}, applies: []error{nil}}
	env := &Env{DryRun: true}
	start := time.Now()
	events, err := stepEvents(t, t.Context(), Limit(f, Limits{Poll: time.Hour, Within: 2 * time.Hour}), env)
	want := []Event{{V: EventVersion, Event: "step", Step: "export", Result: WouldWait, Wait: "1h", Within: "2h"}}
	if err != nil || !reflect.DeepEqual(events, want) || f.nChecks != 1 || env.WouldChange != 0 || time.Since(start) > 2*time.Second {
		t.Errorf("err %v, events %+v, %d checks, WouldChange %d", err, events, f.nChecks, env.WouldChange)
	}
	var out bytes.Buffer
	writeText(&out, want[0])
	if got := out.String(); got != "would-wait  export (not done; would check every 1h for up to 2h)\n" {
		t.Errorf("text %q", got)
	}
}

// Ctrl-C or SIGTERM while waiting stops the run at once.
func TestWaitSignal(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{}}, applies: []error{nil}}
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	ctx, cancel := context.WithCancelCause(t.Context())
	r := &Runner{Steps: []Step{Limit(f, Limits{Poll: time.Hour, Within: 2 * time.Hour})}, Options: Options{AuditPath: audit}}
	env := &Env{Events: func(e Event) {
		if e.Result == Waiting {
			cancel(stopSignal{})
		}
	}}
	start := time.Now()
	err := r.Run(ctx, env)
	if time.Since(start) > 2*time.Second || !errors.Is(err, stopSignal{}) || !strings.Contains(err.Error(), "wait: stopped before check 2: interrupt") {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
	if recs := readAudit(t, audit); len(recs) != 1 || recs[0].Result != Failed || recs[0].Checks != 1 {
		t.Errorf("audit = %+v", recs)
	}
}

// A check that fails while waiting is an attempt, retried as Limits say;
// waiting isn't. The check that answers after it starts the count again.
func TestWaitCheckFails(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{}, {}, {err: errBlip}, {}, {done: true}}, applies: []error{nil}}
	recs, err := runLimited(t, Limit(f, Limits{Poll: 5 * time.Millisecond, Within: time.Minute, Attempts: 2, Wait: 5 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := attempts(recs), []string{"retrying 1", "waited 1"}; !slices.Equal(got, want) || recs[1].Checks != 5 {
		t.Errorf("audit = %v, %+v", got, recs)
	}
	// Without Attempts, it fails the step.
	f = &flaky{name: "export", checks: []checkAnswer{{}, {err: errBlip}}, applies: []error{nil}}
	if _, err := runLimited(t, Limit(f, Limits{Poll: 5 * time.Millisecond, Within: time.Minute})); !errors.Is(err, errBlip) || f.nChecks != 2 {
		t.Errorf("err %v after %d checks", err, f.nChecks)
	}
}

// An error marked with RetryAfter sets the wait before the next attempt,
// up to an hour, and no later than Within allows.
func TestRetryAfter(t *testing.T) {
	for _, c := range []struct {
		after  time.Duration
		limits Limits
		want   string // the retrying event's Wait
	}{
		{20 * time.Millisecond, Limits{Attempts: 2, Wait: time.Hour}, "20ms"},
		{0, Limits{Attempts: 2, Wait: time.Hour}, "0s"},
		{-time.Second, Limits{Attempts: 2, Wait: time.Hour}, "0s"},
		{3 * time.Hour, Limits{Attempts: 2, Wait: time.Second}, "1h"},
		{3 * time.Hour, Limits{Attempts: 2, Wait: time.Second, Poll: time.Second, Within: 30 * time.Minute}, "29m59"},
	} {
		f := &flaky{name: "call", checks: []checkAnswer{{}}, applies: []error{RetryAfter(errBlip, c.after), nil}}
		if c.limits.Poll > 0 { // a waiting step: its check gets the answer
			f.checks = []checkAnswer{{err: RetryAfter(errBlip, c.after)}, {done: true}}
		}
		ctx, cancel := context.WithCancelCause(t.Context())
		var waits []string
		env := &Env{Events: func(e Event) {
			if e.Result == Retrying {
				waits = append(waits, e.Wait)
				if c.after > time.Minute {
					cancel(stopSignal{}) // don't wait it out
				}
			}
		}}
		start := time.Now()
		err := (&Runner{Steps: []Step{Limit(f, c.limits)}}).Run(ctx, env)
		cancel(nil)
		if len(waits) != 1 || !strings.HasPrefix(waits[0], c.want) || time.Since(start) > 2*time.Second {
			t.Errorf("RetryAfter %v, %+v: waits %v, err %v, after %v", c.after, c.limits, waits, err, time.Since(start))
		}
		if c.after <= time.Minute && (err != nil || f.nApplies != 2) {
			t.Errorf("RetryAfter %v: err %v, %d applies", c.after, err, f.nApplies)
		}
	}
	e := RetryAfter(errBlip, time.Second)
	if !errors.Is(e, errBlip) || e.Error() != errBlip.Error() || RetryAfter(nil, time.Second) != nil {
		t.Errorf("RetryAfter: %v", e)
	}
}

func TestWaitLimits(t *testing.T) {
	l := Limits{Poll: 10 * time.Second, Within: 15 * time.Minute, Attempts: 3, Wait: 5 * time.Second}
	if got, want := l.String(), "waits up to 15m for its check to say done, checking every 10s; tried up to 3 times, 5s apart, doubling"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	for _, bad := range []Limits{{Poll: time.Second}, {Within: time.Second}, {Poll: -time.Second, Within: time.Second}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Limit(%+v) didn't panic", bad)
				}
			}()
			Limit(&fakeStep{name: "x"}, bad)
		}()
	}
}

// A gate's plan shows a waiting step as a dry run does.
func TestWaitInGatePlan(t *testing.T) {
	f := &flaky{name: "export", checks: []checkAnswer{{}}, applies: []error{nil}}
	got := plan(t.Context(), &Env{}, []Step{Limit(f, Limits{Poll: 10 * time.Second, Within: 30 * time.Minute})})
	if want := "would-wait  export (not done; would check every 10s for up to 30m)"; got != want || f.nChecks != 1 {
		t.Errorf("plan = %q, want %q", got, want)
	}
}
