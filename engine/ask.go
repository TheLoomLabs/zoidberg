package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/internal/who"
)

// Manual is a step a person does by hand. The run prints Instruction and
// waits for the operator to type yes; any other answer stops the run as a
// failure, and --resume asks again. --yes doesn't answer it: a manual step
// always needs a person, or a Done that reports the work is done.
//
// Manual steps let a runbook become a process before every step is
// automated: write the steps that can't be automated yet as Manual, and
// replace them one at a time.
type Manual struct {
	StepName string
	// Instruction says what to do. It may span several lines.
	Instruction string
	// Done, if set, reports whether the manual work is already done. When it
	// is, the step is skipped without asking.
	Done func(ctx context.Context, env *Env) (bool, error)
	// Undo, if set, is the step that undoes the work, for a revert: another
	// Manual step that says how to undo it by hand, or an automated one. See
	// Undo.
	Undo Step

	scope *scopeInfo
}

func (m *Manual) Name() string { return m.StepName }

func (m *Manual) Check(ctx context.Context, env *Env) (bool, error) {
	if m.Done == nil {
		return false, nil
	}
	return m.Done(ctx, env)
}

// Apply fails: the Runner asks the operator instead of calling it.
func (m *Manual) Apply(context.Context, *Env) error { return errNotByRunner }

func (m *Manual) question() (string, bool) { return m.Instruction, false }

// Gate asks the operator to confirm before the run goes on, so a run that
// changes something important is never one keystroke away. It shows Summary,
// or when that is empty, the plan of the steps up to the next gate: each
// one's Check, as --dry-run shows it. A run that can't ask fails at the gate
// without building the plan, so no check runs for a question nobody can
// answer. Any answer but yes stops the run as a
// failure. Env.Yes passes every gate without asking.
type Gate struct {
	StepName string
	// Summary says what the following steps will do. It may span several lines.
	Summary string
	// Plan shows the plan after a Summary too.
	Plan bool

	scope *scopeInfo
}

func (g *Gate) Name() string { return g.StepName }

// Check reports not done: a gate asks on every run, except a resumed run
// that already passed it with the same Options.Params.
func (g *Gate) Check(context.Context, *Env) (bool, error) { return false, nil }

// Apply fails: the Runner asks the operator instead of calling it.
func (g *Gate) Apply(context.Context, *Env) error { return errNotByRunner }

func (g *Gate) question() (string, bool) { return g.Summary, true }

// question is a step the Runner answers by asking the operator: a Manual
// step or a Gate. It returns the text to show and whether it is a gate.
type question interface {
	Step
	question() (text string, gate bool)
}

// discarder is an Env.In that can drop input typed before a question.
type discarder interface{ Discard() error }

var errNotByRunner = errors.New("this step asks the operator; only engine.Runner can run it")

// ErrRefused means the operator answered a manual step or a gate with
// something other than yes.
var ErrRefused = errors.New("not confirmed")

// ErrNeedsPerson means a manual step or a gate needed an answer, but the run
// had no way to ask for one: Env.In was nil.
var ErrNeedsPerson = errors.New("needs a person")

// errNoInput explains why a step that needs an answer can't get one. It is
// ErrNeedsPerson.
type errNoInput struct{ gate bool }

func (e errNoInput) Error() string {
	if e.gate {
		return "a gate needs confirmation, but this run can't ask (input is not a terminal, or --non-interactive); rerun with --yes to pass gates"
	}
	return "a manual step needs a person to confirm it, but this run can't ask (input is not a terminal, or --non-interactive)"
}

func (e errNoInput) Is(target error) bool { return target == ErrNeedsPerson }

// answers reads the operator's answers from env.In one line at a time, and
// only while a step is asking: a read left waiting on the terminal would
// take a line typed for a command a later step runs, such as a password.
type answers struct {
	want  chan struct{}
	lines chan answer
}

// maxAnswer is the longest answer line read, in bytes.
const maxAnswer = 4096

type answer struct {
	line string
	err  error
}

func newAnswers(in io.Reader) *answers {
	a := &answers{want: make(chan struct{}), lines: make(chan answer)}
	go func() {
		// The buffer bounds a line, so endless input without a newline
		// can't grow memory.
		r := bufio.NewReaderSize(in, maxAnswer)
		for range a.want {
			line, err := r.ReadSlice('\n')
			switch {
			case errors.Is(err, bufio.ErrBufferFull):
				err = fmt.Errorf("no answer: input has no line end within %d bytes", maxAnswer)
			case len(line) > 0:
				err = nil // a last line without a newline still counts
			}
			a.lines <- answer{string(line), err}
		}
	}()
	return a
}

// read returns the next line. Cancelling ctx returns at once; the read then
// stays blocked until a line arrives, which only matters to a run that is
// ending anyway.
func (a *answers) read(ctx context.Context) (string, error) {
	select {
	case a.want <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case ans := <-a.lines:
		if errors.Is(ans.err, io.EOF) {
			return "", errors.New("no answer: input ended")
		}
		return ans.line, ans.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// close ends the reader once no read is waiting.
func (a *answers) close() { close(a.want) }

// ask runs a manual step or gate whose Check said not done, and returns the
// audit record of the answer. It writes the question to prompt. rest is the
// steps after it, for a gate's plan.
// An error means the step failed: rec.Result is Refused or Failed.
func ask(ctx context.Context, env *Env, prompt io.Writer, in *answers, q question, rest []Step, emit func(Event)) (auditRecord, error) {
	text, gate := q.question()
	kind := "manual"
	if gate {
		kind = "gate"
	}
	rec := auditRecord{Step: q.Name(), Result: Failed, Kind: kind}
	if gate && env.Yes {
		rec.Result, rec.User, rec.Yes = Confirmed, Operator(), true
		return rec, nil
	}
	// The plan runs the following steps' checks, which may resolve secrets
	// and connect: only for a question someone can answer.
	if gate && in != nil {
		if g, ok := q.(*Gate); ok && g.Plan && text != "" {
			text += "\n\n" + plan(ctx, env, rest)
		} else if text == "" {
			text = plan(ctx, env, rest)
		}
	}
	// Before the check for input, so a script that runs without one still
	// learns what the step needed.
	emit(Event{Event: "ask", Step: q.Name(), Kind: kind, Text: text})
	if in == nil {
		return rec, errNoInput{gate}
	}

	fmt.Fprintf(prompt, "%-11s %s\n", "asking", printable.Line(q.Name()))
	indent(prompt, text)
	question := "Type yes when this is done; anything else stops the run: "
	if gate {
		question = "Proceed? Type yes to go on; anything else stops the run: "
	}
	if d, ok := env.In.(discarder); ok {
		_ = d.Discard() // best effort: if it fails, earlier input may answer
	}
	fmt.Fprint(prompt, question)
	line, err := in.read(ctx)
	if err != nil {
		fmt.Fprintln(prompt)
		return rec, err
	}
	rec.User = Operator()
	if !confirmed(line) {
		rec.Result = Refused
		return rec, ErrRefused
	}
	rec.Result = Confirmed
	return rec, nil
}

// plan says what the steps up to the next gate would do, one line each, as
// --dry-run shows it. A step whose Check fails is shown with the error,
// since it may depend on a step before it that hasn't run yet.
func plan(ctx context.Context, env *Env, rest []Step) string {
	defer func(step, scope string, params map[string]string) {
		env.step, env.scope, env.params = step, scope, params
	}(env.step, env.scope, env.params)
	var out strings.Builder
	for _, s := range rest {
		q, asks := s.(question)
		if asks {
			if _, gate := q.question(); gate {
				break
			}
		}
		env.enter(s)
		done, err := s.Check(ctx, env)
		switch {
		case err != nil:
			fmt.Fprintf(&out, "%-11s %s (check failed: %v)\n", Unknown, s.Name(), err)
		case done:
			fmt.Fprintf(&out, "%-11s %s\n", WouldSkip, s.Name())
		case asks:
			fmt.Fprintf(&out, "%-11s %s\n", WouldAsk, s.Name())
		case LimitsOf(s).Poll > 0:
			l := LimitsOf(s)
			fmt.Fprintf(&out, "%-11s %s (not done; would check every %s for up to %s)\n", WouldWait, s.Name(), short(l.Poll), short(l.Within))
		default:
			fmt.Fprintf(&out, "%-11s %s\n", WouldApply, s.Name())
			if changes := describe(ctx, env, s); changes != "" {
				fmt.Fprintf(&out, "    %s\n", strings.ReplaceAll(changes, "\n", "\n    "))
			}
		}
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// Operator names the OS user running the program, as the audit log
// records who started a run and who answered a question.
func Operator() string {
	if who.As != nil {
		return who.As()
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	return "unknown"
}

// confirmed reports whether an answer is yes.
func confirmed(line string) bool {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// indent writes text with each line indented, so it stands apart from the
// step results around it.
func indent(out io.Writer, text string) {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return
	}
	for line := range strings.SplitSeq(text, "\n") {
		if line == "" {
			fmt.Fprintln(out)
		} else {
			// Text from a check or a remote server can hold escape
			// sequences; they must not reach the terminal as such.
			fmt.Fprintf(out, "    %s\n", printable.Text(line))
		}
	}
}
