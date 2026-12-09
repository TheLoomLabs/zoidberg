package engine

import (
	"fmt"
	"io"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
)

// EventVersion is the version of the Event schema. It changes only when a
// change could break a program reading the events: a field removed,
// renamed or given a new meaning. New fields and event kinds don't change
// it.
const EventVersion = 1

// Event is one thing that happened in a run. Env.Events receives them; the
// cli writes them as JSON lines with --output json. Event says which kind:
//
//	start       the run began: RunID, Process, DryRun, Resume, Params, Target,
//	            Reason, Change, Standard, OutsideWindow, Plan
//	credential  a credential was made for the run, or ended: Result is
//	            credential-made, credential-revoked, credential-not-revoked
//	            (with Error) or credential-expired, with Lease, Path and
//	            Expires. Never what the credential holds
//	step-start  a step is about to be checked: Step
//	ask         a manual step or gate needs the operator's answer: Step,
//	            Kind, Text. It comes before the question, and also when the
//	            run can't ask and the step fails. A gate without a Summary
//	            has the plan of the steps up to the next gate as its Text
//	            A step handed to another person (Options.Handoffs) has
//	            HandedOff, Who and Command instead of a question: the run
//	            waits for them, or stops
//	step        a step's result: Step, Result, and Error when it failed;
//	            Text for a dry run's would-ask; Changes for a would-apply
//	            whose step is a Describer. A step whose Limits allow
//	            several attempts has Attempt, and a "retrying" result,
//	            with Error and Wait, for each attempt that failed but one.
//	            A step with Limits.Poll whose Check says not done has a
//	            "waiting" result, with Wait (how often it checks) and
//	            Within, then "waited" with Checks and Waited, or "failed"
//	            with Checks; a dry run's is "would-wait"
//
// Errors are the same text a person sees, with the same redaction.
type Event struct {
	V       int               `json:"v"`
	Event   string            `json:"event"`
	RunID   string            `json:"run_id,omitempty"`
	Process string            `json:"process,omitempty"`
	DryRun  bool              `json:"dry_run,omitzero"`
	Resume  bool              `json:"resume,omitzero"`
	Params  map[string]string `json:"params,omitempty"`
	// Target is on the start event, and on every event of a run that is one
	// target of a fleet (see Fleet), whose events interleave with the others'.
	Target string `json:"target,omitempty"`
	// Reason is why the run was started, on a start event.
	Reason string `json:"reason,omitempty"`
	// Change is the change ticket the run was made under, on a start event.
	Change string `json:"change,omitempty"`
	// Standard is set on a start event of a run made without a plan, as a
	// standard change of its target.
	Standard bool `json:"standard,omitzero"`
	// OutsideWindow is set on a start event of a run that began outside its
	// target's maintenance window, by an override.
	OutsideWindow bool `json:"outside_window,omitzero"`
	// Plan is set on a start event of a run that carries out an approved
	// plan.
	Plan *PlanRef `json:"plan,omitempty"`
	// Reverts is the run a revert undoes, on a start event.
	Reverts string `json:"reverts,omitempty"`
	// Fleet is the fleet run this run is one target of, on a start event.
	Fleet  string `json:"fleet,omitempty"`
	Step   string `json:"step,omitempty"`
	Result Result `json:"result,omitempty"`
	// Kind is "manual" or "gate", for an ask.
	Kind string `json:"kind,omitempty"`
	// Text is a manual step's instruction or a gate's summary.
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	// HandedOff says the step is answered by another person: Who may, and
	// Command is what they type. On an ask event, and on a dry run's would-ask.
	HandedOff bool   `json:"handed_off,omitzero"`
	Who       string `json:"who,omitempty"`
	Command   string `json:"command,omitempty"`
	// Lease, Path and Expires are on a credential event: the credential's ID,
	// where it was made and when it ends by itself. The result says what
	// happened to it: credential-made, credential-revoked,
	// credential-not-revoked (with Error) or credential-expired. Never what it
	// holds.
	Lease   string    `json:"lease,omitempty"`
	Path    string    `json:"path,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// Changes says what a dry run's would-apply step would change, one
	// change a line, from its Describe.
	Changes string `json:"changes,omitempty"`
	// Attempt numbers the attempts of a step that its Limits let be tried
	// more than once, from 1.
	Attempt int `json:"attempt,omitzero"`
	// Wait is how long the runner waits before the next attempt, such as
	// "10s", on a retrying step result; and how often it checks, on a
	// waiting or would-wait one.
	Wait string `json:"wait,omitempty"`
	// Within is how long a waiting or would-wait step waits at most.
	Within string `json:"within,omitempty"`
	// Due is when a parked step is due, on its parked or would-park result: the
	// run ended there, and --resume goes on once it has come.
	Due time.Time `json:"due,omitzero"`
	// Checks is how many times a step with Limits.Poll was checked, and
	// Waited how long it waited, on its waited result, and Checks on its
	// failed one.
	Checks int    `json:"checks,omitzero"`
	Waited string `json:"waited,omitempty"`
	// Scope is on the events of a step of a process that another uses: the
	// name the outer process gave the use, such as "standby", which the step's
	// name starts with; "outer/inner" when uses nest.
	Scope string `json:"scope,omitempty"`
	// ScopePath is the command path of the process the step is of, such as
	// "db replica rebuild", so a use counts as a run of that process.
	ScopePath string `json:"scope_path,omitempty"`
}

// writeText writes an event as the text a person reads, which is what a
// run prints when Env.Events is nil: one line per step result.
func writeText(out io.Writer, e Event) {
	if e.Event != "step" {
		return
	}
	// A step's name can be made from data, such as a list a server sent.
	step := printable.Line(e.Step)
	switch e.Result {
	case Unknown:
		fmt.Fprintf(out, "%-11s %s (%s)\n", e.Result, step, printable.Line(e.Error))
	case WouldAsk:
		fmt.Fprintf(out, "%-11s %s\n", e.Result, step)
		indent(out, e.Text)
	case WouldApply:
		fmt.Fprintf(out, "%-11s %s\n", e.Result, step)
		indent(out, e.Changes)
	case Waiting:
		fmt.Fprintf(out, "%-11s %s (not done; checking every %s for up to %s)\n", e.Result, step, e.Wait, e.Within)
	case WouldWait:
		fmt.Fprintf(out, "%-11s %s (not done; would check every %s for up to %s)\n", e.Result, step, e.Wait, e.Within)
	case Parked:
		fmt.Fprintf(out, "%-11s %s (until %s)\n", e.Result, step, e.Due.UTC().Format("Mon 2006-01-02 15:04 UTC"))
	case WouldPark:
		fmt.Fprintf(out, "%-11s %s (would park until %s)\n", e.Result, step, e.Due.UTC().Format("Mon 2006-01-02 15:04 UTC"))
	case NotUndone:
		fmt.Fprintf(out, "%-11s %s (it has no undo)\n", e.Result, step)
	case Waited:
		fmt.Fprintf(out, "%-11s %s (done after %s, %d checks)\n", e.Result, step, e.Waited, e.Checks)
	case Retrying:
		fmt.Fprintf(out, "%-11s %s (attempt %d failed: %s; next in %s)\n", e.Result, step, e.Attempt, printable.Line(e.Error), e.Wait)
	default:
		if e.Attempt > 1 {
			fmt.Fprintf(out, "%-11s %s (attempt %d)\n", e.Result, step, e.Attempt)
		} else {
			fmt.Fprintf(out, "%-11s %s\n", e.Result, step)
		}
	}
}
