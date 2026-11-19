package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// describedStep is a step whose Describe returns text, or err.
type describedStep struct {
	fakeStep
	text string
	err  error
}

func (d *describedStep) Describe(context.Context, *Env) (string, error) { return d.text, d.err }

func TestDryRunDescribes(t *testing.T) {
	steps := []Step{
		&describedStep{fakeStep: fakeStep{name: "motd"}, text: "change /etc/motd\n-old\n+new\x1b[2J\n"},
		&describedStep{fakeStep: fakeStep{name: "done", done: true}, text: "never shown"},
		&fakeStep{name: "plain"},
		&describedStep{fakeStep: fakeStep{name: "quiet"}},
		&describedStep{fakeStep: fakeStep{name: "broken"}, err: errors.New("permission denied")},
	}
	var out bytes.Buffer
	env := &Env{Out: &out, DryRun: true}
	if err := (&Runner{Steps: steps}).Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	want := `would-apply motd
    change /etc/motd
    -old
    +new\x1b[2J
would-skip  done
would-apply plain
would-apply quiet
would-apply broken
    can't say what would change: permission denied
`
	if out.String() != want {
		t.Errorf("dry run:\n%s\nwant:\n%s", out.String(), want)
	}
	if env.WouldChange != 4 {
		t.Errorf("WouldChange = %d, want 4", env.WouldChange)
	}

	// JSON keeps the text exact; a step without a description has none.
	var events []Event
	env = &Env{DryRun: true, Events: func(e Event) { events = append(events, e) }}
	if err := (&Runner{Steps: steps}).Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	changes := map[string]string{}
	for _, e := range events {
		if e.Event == "step" {
			changes[e.Step] = e.Changes
		}
	}
	if changes["motd"] != "change /etc/motd\n-old\n+new\x1b[2J" || changes["plain"] != "" || changes["done"] != "" {
		t.Errorf("changes: %q", changes)
	}
}

// A long description is cut, with a note of how much more there was.
func TestDescriptionCut(t *testing.T) {
	var long strings.Builder
	for i := range 100 {
		fmt.Fprintf(&long, "+line %d\n", i)
	}
	long.WriteString(strings.Repeat("x", 500))
	text := describe(t.Context(), &Env{}, &describedStep{text: long.String()})
	lines := strings.Split(text, "\n")
	if len(lines) != maxChangeLines || lines[maxChangeLines-1] != "[72 more lines not shown]" || lines[0] != "+line 0" {
		t.Errorf("%d lines, last %q", len(lines), lines[len(lines)-1])
	}
	text = describe(t.Context(), &Env{}, &describedStep{text: strings.Repeat("é", 300)})
	if len(text) > maxChangeLine+len(" [...]") || !strings.HasSuffix(text, " [...]") || !strings.HasPrefix(text, "éé") {
		t.Errorf("long line cut to %q", text)
	}
}

// A gate's plan shows what each step would change.
func TestGatePlanDescribes(t *testing.T) {
	steps := []Step{
		&Gate{StepName: "go-live"},
		&describedStep{fakeStep: fakeStep{name: "motd"}, text: "change /etc/motd\n+new"},
		&fakeStep{name: "plain"},
	}
	var prompt bytes.Buffer
	env := &Env{Prompt: &prompt, In: strings.NewReader("no\n")}
	err := (&Runner{Steps: steps}).Run(t.Context(), env)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v", err)
	}
	want := "    would-apply motd\n        change /etc/motd\n        +new\n    would-apply plain\n"
	if !strings.Contains(prompt.String(), want) {
		t.Errorf("gate plan:\n%s\nwant it to hold:\n%s", prompt.String(), want)
	}
}

// What counts as a change in a dry run: a would-apply and an unknown, not a
// would-skip, a gate or a manual step.
func TestWouldChange(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps []Step
		want  int
	}{
		{"nothing to do", []Step{&fakeStep{name: "a", done: true}}, 0},
		{"gate and manual step", []Step{&Gate{StepName: "g"}, &Manual{StepName: "m", Instruction: "do it"}, &fakeStep{name: "a", done: true}}, 0},
		{"one to apply", []Step{&Gate{StepName: "g"}, &fakeStep{name: "a"}, &fakeStep{name: "b", done: true}}, 1},
	} {
		env := &Env{DryRun: true}
		if err := (&Runner{Steps: c.steps}).Run(t.Context(), env); err != nil {
			t.Fatal(err)
		}
		if env.WouldChange != c.want {
			t.Errorf("%s: WouldChange = %d, want %d", c.name, env.WouldChange, c.want)
		}
	}
}

// A step given Limits keeps its description, and its Describe gets the
// timeout.
func TestLimitedDescribes(t *testing.T) {
	slow := &slowDescriber{fakeStep: fakeStep{name: "slow"}}
	steps := []Step{
		Limit(&describedStep{fakeStep: fakeStep{name: "motd"}, text: "change /etc/motd"}, Limits{Timeout: time.Minute, Attempts: 3}),
		Limit(&fakeStep{name: "plain"}, Limits{Timeout: time.Minute}),
		Limit(slow, Limits{Timeout: time.Millisecond}),
	}
	var out bytes.Buffer
	if err := (&Runner{Steps: steps}).Run(t.Context(), &Env{Out: &out, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	want := `would-apply motd
    change /etc/motd
would-apply plain
would-apply slow
    can't say what would change: timed out after 1ms
`
	if out.String() != want {
		t.Errorf("dry run:\n%s\nwant:\n%s", out.String(), want)
	}
}

// slowDescriber's Describe waits for its context to end, or says it
// had no timeout.
type slowDescriber struct{ fakeStep }

func (s *slowDescriber) Describe(ctx context.Context, _ *Env) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(10 * time.Second):
		return "no timeout", nil
	}
}
