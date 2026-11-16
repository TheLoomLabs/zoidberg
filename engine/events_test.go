package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// collect returns an Env.Events that appends to *events.
func collect(events *[]Event) func(Event) {
	return func(e Event) { *events = append(*events, e) }
}

// brief drops the fields a test can't predict: the run ID and fingerprint.
func brief(events []Event) []Event {
	out := slices.Clone(events)
	for i := range out {
		out[i].RunID, out[i].Process = "", ""
	}
	return out
}

func TestEvents(t *testing.T) {
	r := runner(t,
		&fakeStep{name: "done", done: true},
		&Gate{StepName: "go", Summary: "Changes things."},
		&fakeStep{name: "change"},
		&fakeStep{name: "broken", applyErr: errors.New("boom")})
	r.Params = map[string]string{"env": "prod"}
	r.Target = "eu"
	var events []Event
	var out bytes.Buffer
	err := r.Run(t.Context(), &Env{Out: &out, Events: collect(&events), In: strings.NewReader("yes\n"), Prompt: &bytes.Buffer{}})
	if err == nil {
		t.Fatal("broken step didn't fail the run")
	}
	if events[0].RunID == "" || events[0].Process == "" {
		t.Errorf("start event has no run ID or process: %+v", events[0])
	}
	want := []Event{
		{V: 1, Event: "start", Params: map[string]string{"env": "prod"}, Target: "eu"},
		{V: 1, Event: "step-start", Step: "done"},
		{V: 1, Event: "step", Step: "done", Result: Skipped},
		{V: 1, Event: "step-start", Step: "go"},
		{V: 1, Event: "ask", Step: "go", Kind: "gate", Text: "Changes things."},
		{V: 1, Event: "step", Step: "go", Result: Confirmed},
		{V: 1, Event: "step-start", Step: "change"},
		{V: 1, Event: "step", Step: "change", Result: Applied},
		{V: 1, Event: "step-start", Step: "broken"},
		{V: 1, Event: "step", Step: "broken", Result: Failed, Error: "boom"},
	}
	if got := brief(events); !reflect.DeepEqual(got, want) {
		t.Errorf("events:\n%+v\nwant:\n%+v", got, want)
	}
	if out.Len() != 0 {
		t.Errorf("results were printed too:\n%s", out.String())
	}
}

func TestEventsDryRun(t *testing.T) {
	r := runner(t,
		&Manual{StepName: "by-hand", Instruction: "Do it."},
		&outputUser{name: "use", from: "earlier"})
	r.Steps = append([]Step{&fakeStep{name: "earlier"}}, r.Steps...)
	var events []Event
	if err := r.Run(t.Context(), &Env{DryRun: true, Events: collect(&events)}); err != nil {
		t.Fatal(err)
	}
	want := []Event{
		{V: 1, Event: "start", DryRun: true},
		{V: 1, Event: "step-start", Step: "earlier"},
		{V: 1, Event: "step", Step: "earlier", Result: WouldApply},
		{V: 1, Event: "step-start", Step: "by-hand"},
		{V: 1, Event: "step", Step: "by-hand", Result: WouldAsk, Text: "Do it."},
		{V: 1, Event: "step-start", Step: "use"},
		{V: 1, Event: "step", Step: "use", Result: Unknown, Error: `step "earlier" has not set output "k" yet`},
	}
	if got := brief(events); !reflect.DeepEqual(got, want) {
		t.Errorf("events:\n%+v\nwant:\n%+v", got, want)
	}
}

// The text a person reads is built from the same events.
func TestEventsAsText(t *testing.T) {
	r := runner(t,
		&fakeStep{name: "earlier"},
		&Manual{StepName: "by-hand", Instruction: "Do it."},
		&outputUser{name: "use", from: "earlier"})
	var out bytes.Buffer
	if err := r.Run(t.Context(), &Env{Out: &out, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	want := "would-apply earlier\n" +
		"would-ask   by-hand\n    Do it.\n" +
		"unknown     use (step \"earlier\" has not set output \"k\" yet)\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// outputUser reads output "k" of step from in its Check.
type outputUser struct{ name, from string }

func (s *outputUser) Name() string { return s.name }
func (s *outputUser) Check(_ context.Context, env *Env) (bool, error) {
	_, err := env.Output(s.from, "k")
	return false, err
}
func (s *outputUser) Apply(context.Context, *Env) error { return nil }

// A run that can't ask still says what the step needed.
func TestEventsAskWithoutInput(t *testing.T) {
	r := runner(t, &Manual{StepName: "by-hand", Instruction: "Do it."})
	var events []Event
	err := r.Run(t.Context(), &Env{Events: collect(&events)})
	if !errors.Is(err, ErrNeedsPerson) {
		t.Fatalf("err = %v, want ErrNeedsPerson", err)
	}
	want := []Event{
		{V: 1, Event: "start"},
		{V: 1, Event: "step-start", Step: "by-hand"},
		{V: 1, Event: "ask", Step: "by-hand", Kind: "manual", Text: "Do it."},
		{V: 1, Event: "step", Step: "by-hand", Result: Failed, Error: errNoInput{}.Error()},
	}
	if got := brief(events); !reflect.DeepEqual(got, want) {
		t.Errorf("events:\n%+v\nwant:\n%+v", got, want)
	}
}

// A gate without a Summary asks with the plan up to the next gate. A run
// that can't ask doesn't build the plan, since it runs checks, which may
// resolve secrets and connect, for a question nobody can answer.
func TestEventsGatePlan(t *testing.T) {
	for _, in := range []io.Reader{nil, strings.NewReader("yes\n")} {
		r := runner(t,
			&Gate{StepName: "go"},
			&fakeStep{name: "change"},
			&fakeStep{name: "done", done: true},
			&Manual{StepName: "by-hand"},
			&Gate{StepName: "again", Summary: "More."},
			&fakeStep{name: "after"})
		var events []Event
		var prompt bytes.Buffer
		r.Run(t.Context(), &Env{In: in, Prompt: &prompt, Events: collect(&events)})
		want := Event{V: 1, Event: "ask", Step: "go", Kind: "gate",
			Text: "would-apply change\nwould-skip  done\nwould-ask   by-hand"}
		if in == nil {
			want.Text = ""
		}
		if len(events) < 3 || !reflect.DeepEqual(events[2], want) {
			t.Errorf("in %v: events %+v, want third %+v", in, events, want)
		}
		if in != nil && !strings.Contains(prompt.String(), "asking      go\n    would-apply change\n    would-skip  done\n    would-ask   by-hand\nProceed?") {
			t.Errorf("prompt:\n%s", prompt.String())
		}
	}
}
