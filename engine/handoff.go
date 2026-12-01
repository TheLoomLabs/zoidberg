package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// Handoff makes a manual step or gate one that another person answers, from
// their own terminal, instead of the operator who runs the process. The run
// writes an awaiting line to its audit log, shows who must answer and how, and
// waits for a line in the log that answers it: a confirmation, or a decline.
// The log is shared by everyone who uses the store, so the other person may be
// on another machine, with a store that is shared. The person who answers
// appends their line and takes no lock.
//
// It is a guard rail for people who trust each other, like the rules that
// use it: the line says who wrote it, and nothing proves it.
type Handoff struct {
	// Who says who may answer, for the message: "group dba, not the person
	// running it".
	Who string
	// Accept returns why the user who wrote an answer may not answer, or "".
	// groups are the groups the line says its writer was in where they wrote
	// it, which may be a machine that this one doesn't know them on. The run
	// asks it of every answer it reads, so a line by someone the rules don't
	// allow is ignored.
	Accept func(user string, groups []string) string
	// Command is what the other person types to answer, for the message.
	Command func(runID, step string) string
	// Note, if set, is a line the run adds to the message, such as a limit of
	// where the other person can be.
	Note string
}

// defaultConfirmPoll is how often a run looks for the answer to a handed-off
// step.
const defaultConfirmPoll = 3 * time.Second

// errAwaiting is why a run stopped at a handed-off step nobody answered. It is
// ErrNeedsPerson.
type errAwaiting struct {
	who, command string
	waited       time.Duration
}

func (e errAwaiting) Error() string {
	text := "waiting for " + e.who
	if e.waited > 0 {
		text = fmt.Sprintf("not confirmed within %s: waiting for %s", short(e.waited), e.who)
	}
	if e.command != "" {
		text += "; they confirm it with: " + e.command + "; then --resume goes on"
	}
	return text
}

func (e errAwaiting) Is(target error) bool { return target == ErrNeedsPerson }

// answerLine is what the run reads of a line that answers a handed-off step.
type answerLine struct {
	RunID   string   `json:"run_id"`
	Step    string   `json:"step"`
	Result  Result   `json:"result"`
	User    string   `json:"user"`
	Via     string   `json:"via"`
	Groups  []string `json:"groups"`
	Process string   `json:"process"`
	Error   string   `json:"error"`
	Run     string   `json:"run"`
	Resume  bool     `json:"resume"`
}

// answerVia marks the line of a confirmation or a decline.
const answerVia = "confirm"

// findAnswer looks, newest first, for the answer to the awaiting line of the
// step: a line of the run that answers it and that the run accepts. An answer
// older than the awaiting line of an earlier ask is not one. Lines that are
// not accepted are said once on prompt, and passed over.
func findAnswer(ctx context.Context, audit store.Audit, runID, step, process string, h Handoff, prompt io.Writer, said map[string]bool) (*answerLine, error) {
	var found *answerLine
	err := audit.ReadBackward(ctx, func(l store.Line) bool {
		var a answerLine
		if json.Unmarshal(l.Data, &a) != nil || a.RunID != runID {
			return true
		}
		if a.Run == "start" && !a.Resume {
			return false // the run's first line: nothing before it is its
		}
		if a.Step != step {
			return true
		}
		if a.Result == Awaiting {
			return false // an answer newer than this has been looked at; older ones are of another ask
		}
		if a.Via == "" && (a.Result == Confirmed || a.Result == Refused) {
			return false // the run's own record of an answer it took: it is used up
		}
		if a.Via != answerVia || (a.Result != Confirmed && a.Result != Refused) {
			return true
		}
		if why := h.Accept(a.User, a.Groups); why != "" {
			if key := a.User + "/" + string(a.Result); !said[key] {
				said[key] = true
				fmt.Fprintf(prompt, "warning: ignored the %s of step %s by %s: %s\n", a.Result, printable.Line(step), printable.Line(a.User), printable.Line(why))
			}
			return true
		}
		if a.Process != "" && a.Process != process {
			if key := a.User + "/process"; !said[key] {
				said[key] = true
				fmt.Fprintf(prompt, "warning: ignored the %s of step %s by %s: it was made against another version of the steps (fingerprint %s, this run's is %s)\n", a.Result, printable.Line(step), printable.Line(a.User), a.Process, process)
			}
			return true
		}
		found = &a
		return false
	})
	return found, err
}

// handOff runs a manual step or gate that another person answers. It returns
// the record of the answer, or an error that stops the run: an answer of no,
// or an awaiting step nobody answered, which is ErrNeedsPerson.
func (r *Runner) handOff(ctx context.Context, dir store.Dir, prompt io.Writer, emit func(Event), appendAudit func(auditRecord) error, runID, process string, q question, h Handoff) (auditRecord, error) {
	text, gate := q.question()
	kind := "manual"
	if gate {
		kind = "gate"
	}
	name := q.Name()
	rec := auditRecord{Step: name, Result: Failed, Kind: kind}
	runner := Operator() // the person running it, who stays the one it was started by
	said := map[string]bool{}
	audit := dir.Audit()

	// An answer given since the run stopped here before is waiting for it.
	ans, err := findAnswer(ctx, audit, runID, name, process, h, prompt, said)
	if err != nil {
		return rec, err
	}
	if ans == nil {
		command := ""
		if h.Command != nil {
			command = h.Command(runID, name)
		}
		if err := appendAudit(auditRecord{Step: name, Result: Awaiting, Kind: kind, User: runner, Who: h.Who}); err != nil {
			return rec, err
		}
		emit(Event{Event: "ask", Step: name, Kind: kind, Text: text, HandedOff: true, Who: h.Who, Command: command})
		fmt.Fprintf(prompt, "%-11s %s\n", "awaiting", printable.Line(name))
		indent(prompt, text)
		fmt.Fprintf(prompt, "    waiting for %s to confirm it\n", printable.Line(h.Who))
		if command != "" {
			fmt.Fprintf(prompt, "    they type: %s\n", printable.Line(command))
		}
		if h.Note != "" {
			fmt.Fprintf(prompt, "    note: %s\n", printable.Line(h.Note))
		}
		if r.Awaiting != nil {
			r.Awaiting(name, h.Who, command)
		}
		poll := r.ConfirmPoll
		if poll <= 0 {
			poll = defaultConfirmPoll
		}
		deadline := r.clock().Add(r.ConfirmWait)
		for ans == nil {
			left := deadline.Sub(r.clock())
			if left <= 0 {
				return rec, errAwaiting{who: h.Who, command: command, waited: r.ConfirmWait}
			}
			select {
			case <-ctx.Done():
				return rec, context.Cause(ctx)
			case <-time.After(min(poll, left)):
			}
			if ans, err = findAnswer(ctx, audit, runID, name, process, h, prompt, said); err != nil {
				return rec, err
			}
		}
	}
	rec.User = runner
	if ans.Result == Refused {
		rec.Result = Refused
		why := ans.Error
		if why == "" {
			why = "no reason given"
		}
		return rec, fmt.Errorf("declined by %s: %s: %w", printable.Line(ans.User), printable.Line(why), ErrRefused)
	}
	rec.Result, rec.ConfirmedBy = Confirmed, ans.User
	fmt.Fprintf(prompt, "%-11s %s (confirmed by %s)\n", "confirmed", printable.Line(name), printable.Line(ans.User))
	return rec, nil
}

// Awaited is an error check for a program that runs a Runner: the run stopped
// because a handed-off step was not answered in time.
func Awaited(err error) bool {
	var e errAwaiting
	return errors.As(err, &e)
}

// backingAudit is the audit log the run reads answers from.
func (r *Runner) backingAudit() store.Audit {
	dir, _, _ := r.backing()
	return dir.Audit()
}
