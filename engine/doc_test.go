package engine

import (
	"strings"
	"testing"
	"time"
)

// documentedStep is a step with a Doc.
type documentedStep struct {
	describedStep
	doc string
}

func (d *documentedStep) Doc() string { return d.doc }

func TestPurpose(t *testing.T) {
	f := &documentedStep{describedStep: describedStep{fakeStep: fakeStep{name: "x"}, text: "change x"}, doc: "apply: touch x"}
	if got := PurposeOf(f); got != "" {
		t.Errorf("PurposeOf a plain step = %q", got)
	}

	// Purpose and Limit keep what the other gave, in either order, and
	// never wrap the wrapper.
	l := Limits{Timeout: time.Minute, Attempts: 2}
	for _, s := range []Step{
		Purpose(Limit(f, l), "why"),
		Limit(Purpose(f, "why"), l),
		Purpose(Limit(Purpose(f, "old"), l), "why"),
	} {
		if PurposeOf(s) != "why" || LimitsOf(s) != l {
			t.Errorf("purpose %q, limits %+v; want %q, %+v", PurposeOf(s), LimitsOf(s), "why", l)
		}
		if s.(*wrapped).Step != Step(f) {
			t.Error("wrapped the wrapper")
		}
		if got := s.(Documented).Doc(); got != "apply: touch x" {
			t.Errorf("Doc through the wrapper = %q", got)
		}
		if got, _ := s.(Describer).Describe(t.Context(), nil); got != "change x" {
			t.Errorf("Describe through the wrapper = %q", got)
		}
	}

	// Purpose on the result of Limit doesn't change the step Limit returned.
	limited := Limit(f, l)
	Purpose(limited, "why")
	if PurposeOf(limited) != "" {
		t.Error("Purpose changed the step it was given")
	}

	// A step without a Doc has none through the wrapper.
	if got := Purpose(&fakeStep{name: "y"}, "why").(Documented).Doc(); got != "" {
		t.Errorf("Doc of a step without one = %q", got)
	}
}

func TestPurposeRefuses(t *testing.T) {
	for _, c := range []struct {
		s       Step
		purpose string
		panic   string
	}{
		{&Manual{StepName: "m"}, "why", "answered by a person, so it can't have a purpose"},
		{&Gate{StepName: "g"}, "why", "answered by a person, so it can't have a purpose"},
		{&fakeStep{name: "x"}, "two\nlines", "a purpose is one line"},
		{&fakeStep{name: "x"}, "cr\r", "a purpose is one line"},
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), c.panic) {
					t.Errorf("Purpose(%s, %q) recovered %v, want a panic with %q", c.s.Name(), c.purpose, r, c.panic)
				}
			}()
			Purpose(c.s, c.purpose)
		}()
	}
}

// A step given a purpose runs as before.
func TestPurposeRuns(t *testing.T) {
	f := &fakeStep{name: "x"}
	var out strings.Builder
	if err := (&Runner{Steps: []Step{Purpose(f, "why")}}).Run(t.Context(), &Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if f.applies != 1 || out.String() != "applied     x\n" {
		t.Errorf("applies %d, output %q", f.applies, out.String())
	}
}
