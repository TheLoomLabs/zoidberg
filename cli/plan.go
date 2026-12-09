package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// operator is the OS user, which tests replace: who planned, approved and
// applied a plan is who the operating system says.
var operator = engine.Operator

// defaultPlanTTL is how long a plan can be approved and applied, unless its
// target says otherwise with plan_expires_after.
const defaultPlanTTL = 24 * time.Hour

// planNonce is random, so two plans of the same dry run have different IDs.
// Tests replace it.
var planNonce = func() string { return rand.Text() }

// A plan is what a dry run found, saved to a file for someone else to
// approve and for apply to carry out and nothing else:
//
//	<action> --target prod --plan change.plan --reason "CHG-1234"
//	<tool> plan show change.plan
//	<tool> plan approve change.plan   (by someone but the person who planned it)
//	<tool> apply change.plan
//
// It is a process control and a record, not a cryptographic proof. User
// names come from the operating system. The digest and the sums catch a file
// that was edited, but anyone who can edit it can recompute them: keep plans
// where the team trusts who can write, such as a ticket's attachments or a
// repository with review.
type planFile struct {
	V int `json:"v"`
	// Nonce makes every plan its own, even two made in the same second.
	Nonce  string `json:"nonce"`
	Action string `json:"action"`
	// Reverts is the run this plan undoes, when it is the plan of a revert.
	Reverts string            `json:"reverts,omitempty"`
	Target  string            `json:"target,omitempty"`
	Values  map[string]string `json:"values,omitempty"`
	Process string            `json:"process"`
	Steps   []planStep        `json:"steps"`
	// PlannedBy and PlannedAt say who made the plan, and when. Reason is why.
	PlannedBy string    `json:"planned_by"`
	PlannedAt time.Time `json:"planned_at"`
	Reason    string    `json:"reason,omitempty"`
	// Change is the change ticket the plan was made under, and is approved under: an
	// apply is made under it and under no other. It is part of the digest.
	Change  string    `json:"change,omitempty"`
	Expires time.Time `json:"expires"`
	// Digest is a SHA-256 of everything above.
	Digest   string        `json:"digest"`
	Approved *planApproval `json:"approved,omitempty"`
	// Started is the first apply of the plan, which a failed one leaves for
	// --resume to continue. Applied is the one that finished.
	Started *planStarted `json:"started,omitempty"`
	Applied *planApplied `json:"applied,omitempty"`
}

// planStep is what the dry run said about one step.
type planStep struct {
	Step    string        `json:"step"`
	Result  engine.Result `json:"result"`
	Changes string        `json:"changes,omitempty"`
	Text    string        `json:"text,omitempty"`
	Error   string        `json:"error,omitempty"`
}

type planApproval struct {
	By  string    `json:"by"`
	At  time.Time `json:"at"`
	Sum string    `json:"sum"`
}

type planStarted struct {
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	RunID string    `json:"run_id,omitempty"`
	Sum   string    `json:"sum"`
}

func (a *planStarted) sum(approval string) string {
	return hash(approval, a.By, a.At.Format(time.RFC3339Nano), a.RunID)
}

type planApplied struct {
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	RunID string    `json:"run_id"`
	Sum   string    `json:"sum"`
}

// refused is an error that stops an action with ExitPlanRefused.
func refused(format string, args ...any) error {
	return withCode(ExitPlanRefused, fmt.Errorf(format, args...))
}

func hash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// digest is the digest of the plan's body: what was planned.
func (p *planFile) digest() string {
	body := *p
	body.Digest, body.Approved, body.Started, body.Applied = "", nil, nil, nil
	data, err := json.Marshal(body, json.Deterministic(true))
	if err != nil {
		return ""
	}
	return hash(string(data))
}

// id is the start of the digest, which names the plan in the audit log.
func (p *planFile) id() string { return p.Digest[:12] }

func (a *planApproval) sum(digest string) string {
	return hash(digest, a.By, a.At.Format(time.RFC3339Nano))
}

func (a *planApplied) sum(approval string) string {
	return hash(approval, a.By, a.At.Format(time.RFC3339Nano), a.RunID)
}

// readPlan reads and checks a plan file: that it is one, and that nothing in
// it was edited without its digest and sums.
func readPlan(path string) (*planFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, withCode(ExitUsage, err)
	}
	p := &planFile{}
	if err := json.Unmarshal(data, p, json.RejectUnknownMembers(true)); err != nil {
		return nil, withCode(ExitUsage, fmt.Errorf("%s is not a plan: %w", path, err))
	}
	if p.V != 1 || p.Nonce == "" || p.Action == "" || len(p.Digest) < 12 {
		return nil, withCode(ExitUsage, fmt.Errorf("%s is not a plan this tool can read", path))
	}
	tampered := refused("%s was edited since it was made: its digest or its approval doesn't match; make the plan again", path)
	if p.digest() != p.Digest {
		return nil, tampered
	}
	if a := p.Approved; a != nil && a.sum(p.Digest) != a.Sum {
		return nil, tampered
	}
	if a := p.Started; a != nil && (p.Approved == nil || a.sum(p.Approved.Sum) != a.Sum) {
		return nil, tampered
	}
	if a := p.Applied; a != nil && (p.Approved == nil || a.sum(p.Approved.Sum) != a.Sum) {
		return nil, tampered
	}
	return p, nil
}

// write saves the plan, with a new digest, through a temporary file so a
// reader never sees half of it. The file is for its owner: a plan holds the
// action's values, and secrets only as references.
func (p *planFile) write(path string, replace bool) error {
	p.Digest = p.digest()
	data, err := json.Marshal(p, json.Deterministic(true))
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if !replace {
		// Not over a plan that exists, which may be approved.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			return withCode(ExitUsage, fmt.Errorf("%s exists; use another name, or remove it", path))
		}
		if err != nil {
			return withCode(ExitFailed, err)
		}
		_, werr := f.Write(data)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(path)
			return withCode(ExitFailed, werr)
		}
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".plan-*")
	if err != nil {
		return withCode(ExitFailed, err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return withCode(ExitFailed, err)
	}
	if err := tmp.Close(); err != nil {
		return withCode(ExitFailed, err)
	}
	return withCode(ExitFailed, os.Rename(tmp.Name(), path))
}

// status says what can be done with the plan now, as a word and a sentence.
func (p *planFile) status(at time.Time) (word, text string) {
	switch {
	case p.Applied != nil:
		return "applied", "applied by " + p.Applied.By + " at " + utc(p.Applied.At)
	case !at.Before(p.Expires):
		// A resume is bound by it too: the approval doesn't live forever.
		if p.Started != nil {
			return "expired", "expired at " + utc(p.Expires) + ", with its apply unfinished"
		}
		return "expired", "expired at " + utc(p.Expires)
	case p.Started != nil:
		return "started", "started by " + p.Started.By + " at " + utc(p.Started.At) + ", and didn't finish"
	case p.Approved != nil:
		return "approved", "approved by " + p.Approved.By + " at " + utc(p.Approved.At)
	}
	return "waiting", "not approved yet"
}

// planFromEvents makes the plan of a dry run from the events it gave.
func planFromEvents(name, reverts string, tgt *target, values Values, reason, change string, events []engine.Event, at time.Time) *planFile {
	p := &planFile{V: 1, Nonce: planNonce(), Action: name, Reverts: reverts, Values: maps.Clone(values), PlannedBy: operator(), PlannedAt: at, Reason: reason, Change: change}
	if tgt != nil {
		p.Target = tgt.name
	}
	ttl := defaultPlanTTL
	if tgt != nil && tgt.planTTL > 0 {
		ttl = tgt.planTTL
	}
	p.Expires = at.Add(ttl)
	for _, e := range events {
		switch {
		case e.Event == "start":
			p.Process = e.Process
		case e.Event == "step":
			p.Steps = append(p.Steps, planStep{Step: e.Step, Result: e.Result, Changes: e.Changes, Text: e.Text, Error: e.Error})
		}
	}
	return p
}

// Which result a step had in a plan or a dry run decides what the plan
// approves: a step planned as already done must still be.
func (p *planFile) noChange() []string {
	var steps []string
	for _, s := range p.Steps {
		if s.Result == engine.WouldSkip {
			steps = append(steps, s.Step)
		}
	}
	return steps
}

// show writes the plan the way a dry run shows one, under what was planned
// and what has happened to it since.
func (p *planFile) show(w io.Writer, at time.Time) {
	line := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	title := p.Action
	if p.Target != "" {
		title += " on target " + p.Target
	}
	if p.Reverts != "" {
		title = "undo run " + p.Reverts + " of " + title
	}
	line("plan %s: %s", p.id(), printable.Line(title))
	if len(p.Values) > 0 {
		line("with %s", printable.Line(Values(p.Values).String()))
	}
	by := "planned by " + p.PlannedBy + " at " + utc(p.PlannedAt)
	if p.Reason != "" {
		by += ": " + p.Reason
	}
	line("%s", printable.Line(by))
	if p.Change != "" {
		line("change %s", printable.Line(p.Change))
	}
	_, status := p.status(at)
	line("%s; the plan is good until %s", printable.Line(status), utc(p.Expires))
	line("process %s", printable.Line(p.Process))
	for _, s := range p.Steps {
		text := fmt.Sprintf("%-11s %s", s.Result, s.Step)
		if s.Error != "" {
			text += " (" + s.Error + ")"
		}
		line("%s", printable.Line(text))
		for l := range strings.Lines(s.Changes + s.Text) {
			line("    %s", printable.Line(strings.TrimRight(l, "\n")))
		}
	}
}

func planCmd(g *globals) *cobra.Command {
	cmd := group("plan", "Show and approve a saved plan")
	cmd.Long = `A plan is what a dry run found, saved with --plan FILE on an action, for someone
else to approve and for "apply" to carry out, and nothing else.`
	var output string
	show := &cobra.Command{
		Use:   "show <file>",
		Short: "Show a plan: what was planned, by whom, and what the steps would do",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := readPlan(args[0])
			if err != nil {
				return err
			}
			switch output {
			case "json":
				writeJSON(cmd.OutOrStdout(), p)
			case "text":
				p.show(cmd.OutOrStdout(), now())
			default:
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			return nil
		},
	}
	show.Flags().StringVar(&output, "output", "text", "text, or json for the plan file's content")
	approve := &cobra.Command{
		Use:   "approve <file>",
		Short: "Approve a plan, as someone other than the person who planned it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := readPlan(args[0])
			if err != nil {
				return err
			}
			if err := approvalRefusal(cmd, g, p); err != nil {
				return err
			}
			me := operator()
			switch word, text := p.status(now()); {
			case word == "applied" || word == "expired":
				return refused("plan %s is %s", p.id(), text)
			case p.Approved != nil:
				return refused("plan %s is already %s", p.id(), text)
			case me == p.PlannedBy:
				return refused("plan %s was made by %s: a plan is approved by someone else", p.id(), p.PlannedBy)
			}
			p.Approved = &planApproval{By: me, At: now().UTC().Truncate(time.Second)}
			p.Approved.Sum = p.Approved.sum(p.Digest)
			if err := p.write(args[0], true); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "approved plan %s as %s; apply it with: %s apply %s\n", p.id(), printable.Line(me), g.tool, shellQuote(args[0]))
			return nil
		},
	}
	cmd.AddCommand(show, approve)
	return cmd
}

// applyCmd carries out an approved plan: the one action, with the plan's
// values, if its steps and target are as they were and nothing would change
// that the plan didn't say.
func applyCmd(g *globals) *cobra.Command {
	o := &runOpts{}
	cmd := &cobra.Command{
		Use:   "apply <plan>",
		Short: "Run an approved plan, and nothing else",
		Long: `Run the action a plan saved, with its values, against its target, if the plan is
approved, hasn't expired or been applied, and is unedited. The action's steps must be
the same as when it was planned. Before changing anything, apply checks every step
again: a step the plan found already done that would change something now, a step that
would now make another change than the one the plan shows, or one that changes something
while the run goes on, stops the run (exit code 8). A step that was planned to change and
is done by now is skipped, as in any run. Manual steps still ask, and the target's
maintenance window still applies.

If an apply fails part-way, "apply FILE --resume" continues that run, with the same
checks: it is the plan's own run, and the plan is approved, unedited and not expired.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := readPlan(args[0])
			if err != nil {
				return err
			}
			item := -1
			for i, it := range g.all {
				if strings.Join(it.path, " ") == p.Action {
					item = i
				}
			}
			if item < 0 {
				return withCode(ExitUsage, fmt.Errorf("plan %s is for %q, which this tool has no action for", p.id(), p.Action))
			}
			o.apply, o.planPath = p, args[0]
			return runAction(cmd, g, g.all[item].path, g.all[item].act, o)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.undoOnFailure, "undo-on-failure", false, "when a step fails, undo the steps this apply changed, as --revert does; the plan can't be resumed after that, since its run was undone")
	f.BoolVar(&o.resume, "resume", false, "continue the plan's own apply, which stopped part-way, while the plan is still good")
	f.BoolVar(&o.yes, "yes", false, "pass confirmation gates without asking; manual steps still need a person")
	f.BoolVar(&o.nonInteractive, "non-interactive", false, "never ask: a manual step or gate that needs an answer fails (exit code 3); the default when stdin is not a terminal")
	f.StringVar(&o.output, "output", "text", "text, or json for one JSON event per line on stdout")
	f.BoolVar(&o.outsideWindow, "outside-window", false, "run although the target's maintenance window is closed; needs --reason")
	f.StringVar(&o.reason, "reason", "", "why you apply it; the plan's own reason is used when this is left out")
	f.StringVar(&o.change, "change", "", "the change ticket; the plan's own is used, and a different one is refused")
	spanVar(f, &o.confirmWait, "confirm-wait", 15*time.Minute, "how long to wait for a step that the target's rules hand to another person (rules.confirm); the plan's approver is not that person; when none confirms in time the apply stops, exit code 3, and --resume goes on; 0 stops at once")
	return cmd
}

// planRun gives the run that carried out the plan with this ID, from the start
// lines of an audit log, or "" when none did. It sees the history of the store
// it is given: a copy applied where the store isn't shared is not seen.
func planRun(ctx context.Context, audit store.Audit, id string) (run, by string, err error) {
	err = audit.Read(ctx, func(line store.Line) bool {
		var l auditLine
		if json.Unmarshal(line.Data, &l) == nil && l.Run == "start" && l.Plan != nil && l.Plan.ID == id {
			run, by = l.RunID, l.User
			return false
		}
		return true
	})
	if errors.Is(err, store.ErrNotExist) {
		return "", "", nil
	}
	return run, by, err
}

// planValues gives an applied plan's values: the plan's, which must be what
// the target gives for each of its parameters now.
func planValues(name string, params []Param, tgt *target, p *planFile) (values, run Values, err error) {
	values, run = make(Values, len(params)), Values{}
	for _, par := range params {
		v := p.Values[par.Name]
		if now, ok := tgt.value(par.Name); ok && now != v {
			return nil, nil, refused("%s: target %s sets %s to %q now, and the plan was made with %q; make the plan again", name, tgt.name, par.Name, now, v)
		}
		values[par.Name] = v
		if !par.SameRun {
			run[par.Name] = v
		}
	}
	return values, run, nil
}

// preflight checks a plan against the systems as they are now, with a dry
// run, before anything changes: the steps are the plan's, and a step the
// plan found done is still done.
func preflight(cmd *cobra.Command, p *planFile, steps []engine.Step, opts engine.Options) error {
	var events []engine.Event
	env := &engine.Env{Out: io.Discard, Prompt: io.Discard, DryRun: true, Events: func(e engine.Event) { events = append(events, e) }}
	if err := (&engine.Runner{Steps: steps, Options: opts}).Run(cmd.Context(), env); err != nil {
		return withCode(ExitFailed, fmt.Errorf("check the steps against the plan: %w", err))
	}
	now := planFromEvents("", "", nil, nil, "", "", events, time.Time{})
	if now.Process != p.Process {
		return refused("the steps of %s changed since the plan was made (fingerprint %s, now %s); make the plan again", p.Action, p.Process, now.Process)
	}
	var changed, other []string
	for _, planned := range p.Steps {
		for _, s := range now.Steps {
			switch {
			case s.Step != planned.Step:
			case planned.Result == engine.WouldSkip && s.Result != engine.WouldSkip:
				changed = append(changed, s.Step)
			case planned.Result == engine.WouldApply && s.Result == engine.WouldApply && s.Changes != planned.Changes:
				// What was approved is another change than this one. A resume is
				// held to it too: the steps the failed run finished are done now and
				// aren't compared, and one it left part-done needs a new plan.
				other = append(other, s.Step)
			}
		}
	}
	if len(other) > 0 {
		return refused("%s would now change something else than plan %s says: the systems changed since the plan was made: make the plan again", strings.Join(slices.Compact(other), ", "), p.id())
	}
	if len(changed) > 0 {
		return refused("plan %s found %s already done, and %s would change something now; the systems changed since the plan was made: make the plan again",
			p.id(), plural(len(changed), "step"), strings.Join(slices.Compact(changed), ", "))
	}
	return nil
}

// approvalRefusal stops someone the plan's target doesn't let approve its
// plans (rules.approve), and records who tried in the audit log of the plan's
// action, in the directory of its target.
func approvalRefusal(cmd *cobra.Command, g *globals, p *planFile) error {
	if p.Target == "" {
		return nil
	}
	cfg, err := loadConfig(g)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	tgt, err := cfg.lookup(cmd.Context(), p.Target)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	if tgt == nil || tgt.Rules == nil {
		return nil
	}
	why := whoAmI().approve(tgt)
	if why == "" {
		return nil
	}
	if st, err := g.openStore(cmd.Context()); err == nil {
		recordRefusal(cmd.Context(), st.Dir(actionKey(strings.Fields(p.Action), tgt, nil)), auditLine{
			User: operator(), Target: tgt.name, Reason: p.Reason, Change: p.Change,
			Error: fmt.Sprintf("%s tried to approve plan %s of %s: %s", operator(), p.id(), p.Action, why),
		}, cmd.ErrOrStderr())
	}
	return withCode(ExitNotAllowed, errors.New(why+refusalNotes(tgt, "approve")))
}
