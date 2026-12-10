// Package engine runs a process as an ordered list of idempotent steps.
//
// For each step the [Runner] calls Check first and Apply only when Check
// reports the step is not done, so re-running a process is safe.
//
// A tool is usually made with package cli, which runs this package for each
// action. The steps come from packages such as shell, files, sqlexec and
// httpexec, or are your own: anything with Name, Check and Apply is a [Step].
//
// Progress is written to a state file after every completed step. A normal
// run starts from a fresh state. A resumed run (Options.Resume) skips the steps
// that the state file records as completed, without calling Check, and then
// Check-before-Applies the rest. The state file is kept after a successful run;
// the next normal run overwrites it.
//
// The state, the lock and the audit log are kept in a [store.Dir], which a
// Runner gets as Options.Dir, or as the files Options.StatePath and AuditPath
// name. A non-dry run with state holds the Dir's lock for its whole duration,
// so a second run of the same process fails fast with ErrLocked instead of
// interleaving with the first. The local store's lock is an flock, which is
// unix-only.
//
// Every step outcome is appended to the audit log as one JSON line, and the log
// is never truncated or rewritten by a run. Removing old runs from it (as the
// cli's runs clean does) replaces the log only while holding the lock, so
// never while a run writes to it.
//
// Dry-run mode (Env.DryRun) calls only Check, prints whether each step would
// run or be skipped, and writes neither the state file nor the audit log. A
// step that is a [Describer] also says what it would change.
// With Options.Resume it reads the state file to show the resume plan.
//
// A [Manual] step or a [Gate] asks the operator, reading the answer from
// Env.In; see their docs.
//
// For a tool's generated docs, a step that is [Documented] says what it
// does, and [Purpose] gives any step a one-line reason to be there.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// Step is one idempotent unit of a process.
type Step interface {
	Name() string
	// Check reports whether the step's effect is already in place.
	Check(ctx context.Context, env *Env) (done bool, err error)
	// Apply makes the step's effect happen.
	Apply(ctx context.Context, env *Env) error
}

// A Describer is a step that can say what its Apply would change. A dry run
// and a gate's plan call Describe when Check reports the step not done, and
// show what it returns under the step: one change a line, such as a short
// diff. Like Check, Describe must only read. Content that may be secret
// must not be in it: a step that can't know its content is safe to show
// says only that it would change. An empty description shows nothing, and a
// long one is cut. A Describe that fails is shown, and doesn't fail the run.
type Describer interface {
	Describe(ctx context.Context, env *Env) (string, error)
}

// Env is what steps and the runner share during a run.
type Env struct {
	// Out receives human-readable progress. Nil discards it.
	Out io.Writer
	// DryRun makes the runner call Check only, never Apply. It never asks
	// the operator anything.
	DryRun bool
	// Prompt receives messages for the operator rather than results: what
	// they read before answering a manual step or gate (its instruction or
	// plan and the question), warnings, and the stderr of scripts that steps
	// run. Nil means Out. The cli sets it to stderr, so redirecting stdout
	// never hides what is being confirmed, and stdout carries the results.
	Prompt io.Writer
	// In is where the operator's answers to manual steps and gates come
	// from, one line each. Nil means nobody can answer (input is not a
	// terminal): a step that needs an answer then fails at once.
	//
	// If In has a method Discard() error, the runner calls it just before
	// showing each question, to drop input typed earlier; the cli's
	// terminal input discards what is waiting on the terminal.
	//
	// When ctx is cancelled during a question, the read of In stays pending
	// until a line arrives and that line is lost; a program that goes on
	// reading In after a cancelled run should give the run its own reader.
	In io.Reader
	// Yes passes every Gate without asking. It doesn't answer Manual steps.
	Yes bool
	// Events, if set, receives each Event of the run instead of the step
	// results being printed to Out; steps still write their own output to
	// Out. The cli uses it for --output json.
	Events func(Event)
	// Observe, if set, is called with each Event as well, whether Events
	// receives it or it is printed: a program that wants the run's events
	// without giving up the printed results. The cli saves a plan from them.
	Observe func(Event)

	// WouldChange is set by a dry run: how many steps would change
	// something, because their Check said not done (would-apply), or
	// couldn't tell before an earlier step's Apply (unknown). A gate or a
	// manual step that would ask isn't counted: a gate asks on every run,
	// and a manual step's work is a person's, not the process's.
	WouldChange int
	// NotUndone is set by a revert: how many of the steps it was to undo have
	// no undo, so it only said so.
	NotUndone int

	// outputs holds the steps' outputs by step name, then key; step is the
	// step being checked or applied. The runner sets both.
	outputs map[string]map[string]string
	step    string
	ran     map[string]bool // steps completed so far, for missing-output errors
	params  map[string]string
	target  string
	// scope is what the running step's name starts with when it is a step of
	// a process another uses, and runParams the values of the run itself.
	scope     string
	runParams map[string]string
}

var (
	// ErrNoPreviousRun means Resume was asked for but there is no state file.
	ErrNoPreviousRun = errors.New("no previous run to resume")
	// ErrLocked means another run holds the state lock.
	ErrLocked = store.ErrLocked
	// ErrLockLost means the run lost its lock while it held it, which a
	// lease in a shared store can: it expired, or another run took it over.
	// The run stops, and --resume continues it.
	ErrLockLost = store.ErrLost
	// ErrNotApproved means a step in Options.NoChange would have changed
	// something: the plan the run carries out said it was already done.
	ErrNotApproved = errors.New("this step would change something the approved plan did not")
)

// PlanRef names the approved plan a run carries out, with who planned and
// approved it. The run's start event and the start line of its audit log
// record it; who applied it is the run's own user.
type PlanRef struct {
	ID         string    `json:"id"`
	PlannedBy  string    `json:"planned_by"`
	PlannedAt  time.Time `json:"planned_at"`
	ApprovedBy string    `json:"approved_by"`
	ApprovedAt time.Time `json:"approved_at"`
}

// Result is the outcome of one step, as written to the audit log.
type Result string

const (
	Applied Result = "applied" // Check said not done; Apply succeeded.
	Skipped Result = "skipped" // Check said done.
	Resumed Result = "resumed" // Recorded as completed by an earlier run; not checked.
	// NotUndone is a revert's result for a step that has no undo: the run
	// changed it, and the revert can't change it back.
	NotUndone Result = "not-undone"
	Failed    Result = "failed" // Check or Apply returned an error.
	// Retrying is an attempt that failed when the step's Limits allow
	// another: the runner waits and tries again.
	Retrying   Result = "retrying"
	WouldApply Result = "would-apply" // Dry run: Check said not done.
	// Waiting is a step with Limits.Poll whose Check said not done: the
	// runner checks again until it says done. It is an event, not a result
	// in the audit log.
	Waiting Result = "waiting"
	// Waited is a step with Limits.Poll whose Check said done after it
	// said not done.
	Waited Result = "waited"
	// WouldWait is a dry run's result for a step with Limits.Poll whose
	// Check said not done.
	WouldWait Result = "would-wait"
	// Parked is a step that waits for a time with the process ended: the run
	// is recorded as parked until it is due (see ErrParked). WouldPark is a dry
	// run's result for it.
	Parked    Result = "parked"
	WouldPark Result = "would-park"
	WouldSkip Result = "would-skip" // Dry run: Check said done.
	// Unknown is a dry run's result for a step whose Check needs an output
	// that only an earlier step's Apply would set.
	Unknown Result = "unknown"

	// Manual steps and gates.
	Confirmed Result = "confirmed" // The operator answered yes, or Env.Yes passed a gate.
	Refused   Result = "refused"   // The operator answered something else; the run stopped.
	WouldAsk  Result = "would-ask" // Dry run: the step would ask the operator.
	// Awaiting is a manual step or gate handed to another person (see Handoff):
	// the run waits for them to confirm it, or stops.
	Awaiting Result = "awaiting"

	// Credentials made for the run, such as a database login Vault makes for it
	// (a vault-lease: reference): the audit log and the events say so, never
	// what the credential holds.
	CredentialMade       Result = "credential-made"
	CredentialRevoked    Result = "credential-revoked"
	CredentialNotRevoked Result = "credential-not-revoked" // ending it failed; it ends by itself when its time is up
	CredentialExpired    Result = "credential-expired"     // one an earlier run left had ended by itself
)

// Options configures a Runner.
type Options struct {
	// Dir is where the run keeps its state, lock and audit log: a store.Dir,
	// such as one of the store.Local(base) the cli uses, or of an S3 store. When
	// it is set, StatePath and AuditPath are not used.
	Dir store.Dir
	// StatePath is the state file used for resume, kept as a file with a lock
	// next to it (StatePath + ".lock"). Empty disables state. A run makes its
	// directory if it is missing. It is the same as a Dir of store.Files.
	StatePath string
	// AuditPath is the append-only JSONL audit log. Empty disables auditing.
	AuditPath string
	// Resume continues the run recorded in the state.
	Resume bool
	// ResumeParked, with Resume, continues the run only if the state still says
	// it is parked, and fails with ErrNotParked before anything is written if it
	// isn't: a caller that lists the parked runs and resumes each, as a cron
	// line does, must not resume one that another caller finished, or ended, in
	// between (a resume of a finished run reports its steps again, and writes).
	ResumeParked bool
	// Params are the values this run was started with; every audit line
	// records them.
	Params map[string]string
	// Target names the environment the run acts on, such as prod; empty
	// when there is none. The start event and every audit line record it.
	Target string
	// Fleet names the fleet run this run is one target of, when one command
	// runs the action on many targets: the start event and the audit log's
	// start line for this invocation record it, so the runs of a fleet can be
	// found together. Empty for a run of its own.
	Fleet string
	// FleetTargets are the names of the targets the fleet run selected, which
	// the start line records beside Fleet, so a later command can tell whether
	// it is given the same selection.
	FleetTargets []string
	// Version is the process's version, set by its author. With the step
	// names in order it makes the process fingerprint that the state and
	// every audit line record. Change it when steps keep their names but
	// change what they do, so a resume started by the old process is caught.
	Version string
	// AllowChanged resumes a run even though the process fingerprint
	// changed since it started. Without it, Resume fails with ErrChanged.
	AllowChanged bool
	// Reason says why this run, or this resume of one, was started, such as
	// a change ticket. The start event and the audit log's start line for
	// this invocation record it.
	Reason string
	// Change is the ID of the change ticket this run, or this resume of one, is
	// made under, such as CHG-1234. The start event and the audit log's start line
	// for this invocation record it, apart from the reason.
	Change string
	// Standard says this run, or this resume of one, is a standard change: the
	// target lists its action as one that needs no approved plan. The start event
	// and the audit log's start line for this invocation record it.
	Standard bool
	// RecoveryTime is the time this run is meant to take, as a length of time such as
	// "30m": the objective the target set for the action when the run started. The
	// audit log's start line for this invocation records it, so that a later change
	// of the objective can't judge an earlier run again. A run that undoes another
	// (Reverts), by --revert, --undo-on-failure or a rehearsal's undo, has none: an
	// undo is not a recovery.
	RecoveryTime string
	// Note says something about how this invocation was allowed to start that
	// isn't a reason, such as that it resumed a parked run past the expiry of
	// the plan it carries out. The audit log's start line for this invocation
	// records it.
	Note string
	// OutsideWindow says this run, or this resume of one, was started
	// outside its target's maintenance window, by an override. The start
	// event and the audit log's start line for this invocation record it.
	OutsideWindow bool
	// Plan, if set, is the approved plan this run carries out.
	Plan *PlanRef
	// NoChange names steps that must not change anything: the plan the run
	// carries out found them already done. When one's Check says it isn't,
	// the step fails with ErrNotApproved instead of being applied, so a
	// system that changed since the plan can't make the run do more than
	// was approved.
	NoChange []string
	// Reverts is the ID of the run this run undoes, when it is a revert:
	// built with Revert from the steps of that run. The start event, the audit
	// log's start line and the state record it, and a resume must be of the
	// same revert.
	Reverts string
	// Started, if set, is called once the run has started: it holds its
	// lock and has loaded its state, just before the start event. A run
	// that stops before, such as one that finds another run holding the
	// lock, never calls it.
	Started func()
	// Handoffs name the manual steps and gates that another person answers,
	// by step name: the run records that it awaits them and waits, instead of
	// asking its operator. They need a Dir, which is how the other person's
	// answer reaches the run. See Handoff.
	Handoffs map[string]Handoff
	// ConfirmWait is how long a run waits for a handed-off step to be
	// answered, polling the audit log; zero stops at once, and the run ends
	// with an error that is ErrNeedsPerson, for --resume to go on from.
	ConfirmWait time.Duration
	// ConfirmPoll is how often it looks, 3 seconds when zero.
	ConfirmPoll time.Duration
	// RevokeCredential ends a credential that an earlier run made and couldn't
	// revoke, by the ID in the state. Nil means such a credential is left to
	// end by itself, and the run says so.
	RevokeCredential func(ctx context.Context, id string) error
	// Clock tells the time: a parked run is due by it. Nil is time.Now. A
	// program sets it to test what happens on a later day.
	Clock func() time.Time
	// ParkEnded, if set, is called once when a revert of a parked run (Reverts is
	// the parked run's ID) replaces the parked run's state, which it does after
	// its first step: the parked run can no longer be resumed.
	ParkEnded func(Abandoned)
	// Awaiting, if set, is called once when a run starts to await a
	// handed-off step: for a message to the person who must answer.
	Awaiting func(step, who, command string)
}

// Runner executes steps in order.
type Runner struct {
	Steps []Step
	Options
	// now is replaceable in tests.
	now func() time.Time
}

// StepError reports which step stopped a run. Its Err has the values of the
// run's credentials taken out of its message, so that a program that reads it
// can't show them either; errors.Is and As still find what it wraps.
type StepError struct {
	Step  string
	Phase string // "check" or "apply"
	Err   error
}

func (e *StepError) Error() string {
	return fmt.Sprintf("step %q: %s: %v", e.Step, e.Phase, e.Err)
}

func (e *StepError) Unwrap() error { return e.Err }

// state is the on-disk progress record.
type state struct {
	RunID     string            `json:"run_id"`
	Completed []string          `json:"completed"`
	Params    map[string]string `json:"params,omitempty"`
	// GateParams are the parameter values each passed gate was passed
	// with. A resume with other values asks that gate again: the person
	// confirmed a plan that may have shown the old ones.
	GateParams map[string]map[string]string `json:"gate_params,omitempty"`
	// Process is the fingerprint of the process that started the run.
	// Runs started before fingerprints were recorded have none.
	Process string `json:"process,omitempty"`
	// Reverts is the run this run undoes, when it is a revert.
	Reverts string `json:"reverts,omitempty"`
	// Outputs are the steps' outputs, by step name and then key. The file
	// stores them as Saved, which can hold any string.
	Outputs map[string]map[string]string `json:"-"`
	Saved   []savedOutput                `json:"outputs,omitempty"`
	// Credentials are those made for the run and not yet revoked, by their
	// IDs: what the next run needs to end one that this run couldn't, such as
	// after a crash. Never what a credential holds.
	Credentials []credNote `json:"credentials,omitempty"`
	// Parked is set while the run waits for a time with its process ended.
	Parked *parkRecord `json:"parked,omitempty"`
	// Abandoned is set on the state of a parked run that someone ended with
	// Abandon: it can't be resumed.
	Abandoned bool `json:"abandoned,omitempty"`
}

// auditRecord is one line of the audit log.
type auditRecord struct {
	Time   time.Time         `json:"time"`
	RunID  string            `json:"run_id"`
	Step   string            `json:"step,omitempty"`
	Result Result            `json:"result,omitempty"`
	Error  string            `json:"error,omitempty"`
	Params map[string]string `json:"params,omitempty"`
	Target string            `json:"target,omitempty"`
	// Run is "start" or "end" on the line each invocation of a run writes
	// first and last, which has no Step. An end line's Result is "ok" or
	// failed. A run that was killed has no end line.
	Run string `json:"run,omitempty"`
	// Resume is set on the start line of a resumed run.
	Resume bool `json:"resume,omitzero"`
	// Reason is on a start line: why this invocation was started.
	Reason string `json:"reason,omitempty"`
	// Change is on a start line: the change ticket this invocation was made under.
	Change string `json:"change,omitempty"`
	// Standard is on a start line: this invocation ran as a standard change, without a plan.
	Standard bool `json:"standard,omitzero"`
	// RecoveryTime is on a start line: the objective the target set when this invocation started.
	RecoveryTime string `json:"recovery_time,omitempty"`
	// Note is on a start line: how this invocation was allowed to start, when
	// that isn't a reason (see Options.Note).
	Note string `json:"note,omitempty"`
	// OutsideWindow is on a start line: this invocation was started outside
	// its target's maintenance window, by an override.
	OutsideWindow bool `json:"outside_window,omitzero"`
	// Plan is on a start line: the approved plan this invocation carries out.
	Plan *PlanRef `json:"plan,omitempty"`
	// Reverts is on a start line: the run this invocation undoes.
	Reverts string `json:"reverts,omitempty"`
	// Fleet is on a start line: the fleet run this invocation is one target of.
	Fleet string `json:"fleet,omitempty"`
	// FleetTargets are the targets the fleet run selected, on a start line.
	FleetTargets []string `json:"fleet_targets,omitempty"`
	// User is the OS user who answered a manual step or gate, or, on a
	// start line, who started the run.
	User string `json:"user,omitempty"`
	// Yes means Env.Yes passed a gate without asking.
	Yes bool `json:"yes,omitzero"`
	// Kind is "manual" or "gate" on the line of a manual step or gate that
	// asked or would have. Audit logs from before it was written lack it.
	Kind string `json:"kind,omitempty"`
	// Who is on the awaiting line of a handed-off step: who may answer it.
	Who string `json:"who,omitempty"`
	// Via is "confirm" on the line a person writes to answer a handed-off step
	// with the confirm or decline command: the run goes on, or stops, by it.
	Via string `json:"via,omitempty"`
	// Groups are on the line of a confirmation: the groups of the rule that
	// the person was in where they wrote it, which the run reads (see Handoff).
	Groups []string `json:"groups,omitempty"`
	// ConfirmedBy is on the result line of a handed-off step that another
	// person confirmed: who. User stays the person running it.
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	// Process is the fingerprint of the process that ran the step.
	Process string `json:"process,omitempty"`
	// Lease, Path and Expires are on the lines of a credential made for the
	// run: its ID (which lets whoever may revoke it do that, and nothing more),
	// where it was made, and when it ends by itself.
	Lease   string    `json:"lease,omitempty"`
	Path    string    `json:"path,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// DryRun is on the start line of a dry run that made a credential, which is
	// the only reason a dry run writes any line.
	DryRun bool `json:"dry_run,omitzero"`
	// Attempt numbers the attempts of a step that Limits let be tried more
	// than once, from 1.
	Attempt int `json:"attempt,omitzero"`
	// Checks is how many times a step with Limits.Poll was checked, and
	// Waited how long it waited, such as "2m10s".
	Checks int    `json:"checks,omitzero"`
	Waited string `json:"waited,omitempty"`
	// Due is on the line of a step that parked the run: when it is due.
	Due time.Time `json:"due,omitzero"`
	// Scope is on the line of a step of a process that another uses: the name
	// the outer process gave the use, such as "standby", which the step's name
	// starts with.
	Scope string `json:"scope,omitempty"`
	// ScopePath is the command path of the process the step is of, such as
	// "db replica rebuild" (the innermost, when uses nest), so a use counts as
	// a run of that process.
	ScopePath string `json:"scope_path,omitempty"`
	// ScopeParams are the values the process was given, on the first line of
	// its scope in each invocation: the line's Params are the outer process's.
	ScopeParams map[string]string `json:"scope_params,omitempty"`
}

// Run executes the steps. It stops at the first error and returns a
// *StepError naming the step that failed.
func (r *Runner) Run(ctx context.Context, env *Env) (runErr error) {
	if env == nil {
		env = &Env{}
	}
	// Whatever the run shows or keeps has the values of its credentials taken
	// out; the final line of the run's own error too.
	scrub := &scrubber{}
	defer func() { runErr = scrub.err(runErr) }()
	out := env.Out
	if out == nil {
		out = io.Discard
	}
	if err := r.validate(); err != nil {
		return err
	}

	dir, keepsState, keepsAudit := r.backing()
	var lease store.Lease // held while the run keeps state
	if keepsState && !env.DryRun {
		// Taking the lock also removes a temporary state file that a run
		// that crashed mid-write left, which holds a copy of its outputs.
		l, err := dir.Lock(ctx)
		if err != nil {
			return err
		}
		defer l.Close()
		lease = l
		if lost := l.Lost(); lost != nil {
			// A lock that can be lost stops the run, and the step in progress,
			// as soon as it is: two runs must not go on at once.
			var cancel context.CancelCauseFunc
			ctx, cancel = context.WithCancelCause(ctx)
			defer cancel(nil)
			watched := ctx // not ctx itself, which the run goes on to replace
			go func() {
				select {
				case <-lost:
					cancel(ErrLockLost)
				case <-watched.Done():
				}
			}()
		}
	}

	prompt := env.Prompt
	if prompt == nil {
		prompt = out
	} else {
		prompt = scrub.writer(prompt)
	}
	// The steps of processes this one uses, by step name: their events and
	// audit lines say which use they are of.
	scopes := map[string]*scopeInfo{}
	for _, s := range r.Steps {
		if sc := scopeOf(s); sc != nil {
			scopes[s.Name()] = sc
		}
	}
	introduced := map[string]bool{}
	emit := func(e Event) {
		e = scrub.event(e)
		e.V = EventVersion
		if sc := scopes[e.Step]; sc != nil && e.Step != "" {
			e.Scope, e.ScopePath = sc.name(), sc.innermost().path
		}
		if r.Fleet != "" {
			e.Target = r.Target // the events of a fleet's runs interleave: each says whose it is
		}
		if env.Observe != nil {
			env.Observe(e)
		}
		if env.Events != nil {
			env.Events(e)
		} else {
			writeText(out, e)
		}
	}

	process := fingerprint(r.Version, r.Steps)
	st := state{RunID: uuid.New().String(), Completed: []string{}, Params: r.Params, Process: process, Reverts: r.Reverts}
	if r.Resume {
		loaded, err := loadState(ctx, dir)
		if err != nil {
			return err
		}
		if r.ResumeParked && loaded.Parked == nil {
			return ErrNotParked // also an abandoned run: it is no longer parked
		}
		if loaded.Abandoned {
			return ErrAbandoned
		}
		if loaded.Reverts != r.Reverts {
			return &RevertMismatchError{Started: loaded.Reverts, Now: r.Reverts}
		}
		// A parked run resumed before it is due has nothing to do: it says so and
		// writes nothing, since a cron line that looks every few minutes would
		// fill the history. The resume that finds it due is the one on record.
		if loaded.Parked != nil && !env.DryRun && r.clock().Before(loaded.Parked.Due) {
			return &ParkedError{Step: loaded.Parked.Step, Due: loaded.Parked.Due, RunID: loaded.RunID, Still: true}
		}
		switch {
		case loaded.Process == "":
			fmt.Fprintf(prompt, "warning: the run being resumed didn't record its process, so changes to its steps can't be detected\n")
		case loaded.Process != process && !r.AllowChanged:
			return &ChangedError{Started: loaded.Process, Now: process}
		case loaded.Process != process:
			fmt.Fprintf(prompt, "warning: the process changed since the run started (fingerprint %s, now %s); resuming anyway\n", loaded.Process, process)
		}
		st = loaded
		st.Process = process
	}
	if st.Outputs == nil {
		st.Outputs = map[string]map[string]string{}
	}
	env.outputs = st.Outputs
	env.ran = map[string]bool{}
	env.params, env.runParams, env.target = r.Params, r.Params, r.Target
	completed := make(map[string]bool, len(st.Completed))
	for _, name := range st.Completed {
		completed[name] = true
	}
	for _, step := range r.Steps {
		name := step.Name()
		if q, ok := step.(question); !ok || !completed[name] {
			continue
		} else if _, gate := q.question(); !gate {
			continue
		}
		passed, ok := st.GateParams[name]
		if !ok {
			passed = st.Params // recorded before gates kept their own
		}
		if !maps.Equal(passed, r.Params) {
			fmt.Fprintf(prompt, "gate %s was passed with other parameter values; asking again\n", printable.Line(name))
			delete(completed, name)
			st.Completed = slices.DeleteFunc(st.Completed, func(c string) bool { return c == name })
		}
	}

	var audit store.Appender
	if keepsAudit && !env.DryRun {
		a, err := dir.Audit().Appender(ctx, st.RunID)
		if err != nil {
			return fmt.Errorf("open audit log: %w", err)
		}
		defer a.Close()
		audit = a
	}
	// appendAudit adds rec to the audit log, with the run's fields.
	appendTo := func(app store.Appender, rec auditRecord) error {
		if app == nil {
			return nil
		}
		rec = scrub.audit(rec)
		rec.Time, rec.RunID, rec.Params, rec.Target, rec.Process = r.clock(), st.RunID, r.Params, r.Target, process
		if sc := scopes[rec.Step]; sc != nil && rec.Step != "" {
			rec.Scope, rec.ScopePath = sc.name(), sc.innermost().path
			if !introduced[sc.prefix] {
				introduced[sc.prefix] = true
				rec.ScopeParams = sc.params
			}
		}
		// An error or a param can hold bytes that aren't valid UTF-8, such
		// as a Linux file name; the line is written with U+FFFD in their
		// place rather than lost.
		line, err := json.Marshal(rec, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
		if err != nil {
			return err
		}
		if err := app.Append(line); err != nil {
			// Said as it happens: a store that has stopped answering can make
			// the lines after this one fail too, and the person should know
			// which of them the history lacks.
			what := "step " + rec.Step + " (" + string(rec.Result) + ")"
			if rec.Run != "" {
				what = "the " + rec.Run + " of the run"
			}
			fmt.Fprintf(prompt, "warning: the history line for %s couldn't be written: %v\n", what, err)
			return fmt.Errorf("write audit log: %w", err)
		}
		return nil
	}
	appendAudit := func(rec auditRecord) error { return appendTo(audit, rec) }
	// write reports a step's result and appends it to the audit log; rec
	// brings the step, the result and who answered, if anyone did.
	write := func(rec auditRecord, stepErr error) error {
		e := Event{Event: "step", Step: rec.Step, Result: rec.Result, Attempt: rec.Attempt, Checks: rec.Checks, Waited: rec.Waited}
		if stepErr != nil {
			e.Error = stepErr.Error()
		}
		emit(e)
		if stepErr != nil {
			rec.Error = stepErr.Error()
		}
		return appendAudit(rec)
	}
	record := func(step string, res Result, stepErr error) error {
		return write(auditRecord{Step: step, Result: res}, stepErr)
	}
	complete := func(step string) error {
		if !keepsState || env.DryRun {
			return nil
		}
		env.ran[step] = true
		st.Completed = append(st.Completed, step)
		if err := saveState(ctx, lease, st); err != nil {
			return fmt.Errorf("step %q: %w", step, err)
		}
		return nil
	}

	var endedPark *Abandoned // the parked run that this run, a revert of it, replaces
	var priorParked state
	var pe *parkEndLease // until it ends the park, the state kept is the parked run's
	if keepsState && !env.DryRun {
		if !r.Resume {
			// A fresh run replaces the earlier state, and what it says of
			// credentials that were not revoked comes with it, until they are.
			switch prior, err := loadState(ctx, dir); {
			case err == nil && prior.Parked != nil && r.Reverts != "" && r.Reverts == prior.RunID:
				// The revert of the parked run undoes it. Its state stays as it is
				// until the revert has got past its first step, so a revert that is
				// declined at the target's gate leaves the run parked and resumable.
				endedPark, priorParked = &Abandoned{RunID: prior.RunID, Step: prior.Parked.Step, Due: prior.Parked.Due}, prior
				st.Credentials = prior.Credentials
			case err == nil && prior.Parked != nil:
				// A parked run is not finished: starting would replace it.
				return &ParkedError{Step: prior.Parked.Step, Due: prior.Parked.Due, RunID: prior.RunID, Fresh: true}
			case err == nil:
				st.Credentials = prior.Credentials
			case !errors.Is(err, ErrNoPreviousRun):
				// Credentials that an earlier run left would be lost with this state.
				fmt.Fprintf(prompt, "warning: the state of an earlier run couldn't be read (%v), so this run can't revoke a credential it may have left; it ends by itself at its TTL\n", printable.Line(err.Error()))
			}
		}
		// A fresh run replaces any earlier state; a resumed run rewrites what it loaded.
		if endedPark != nil {
			pe = &parkEndLease{Lease: lease, prior: priorParked}
			lease = pe
		} else if err := saveState(ctx, lease, st); err != nil {
			return err
		}
	}

	if r.Started != nil {
		r.Started()
	}
	emit(Event{Event: "start", RunID: st.RunID, Process: process, DryRun: env.DryRun, Resume: r.Resume, Params: r.Params, Target: r.Target, Reason: r.Reason, Change: r.Change, Standard: r.Standard, OutsideWindow: r.OutsideWindow, Plan: r.Plan, Reverts: r.Reverts, Fleet: r.Fleet})
	if audit != nil {
		// The start and end lines let a reader of the log tell who ran
		// it and how each invocation ended.
		if err := appendAudit(auditRecord{Run: "start", User: Operator(), Resume: r.Resume, Reason: r.Reason, Change: r.Change, Standard: r.Standard, RecoveryTime: r.recoveryTime(), Note: r.Note, OutsideWindow: r.OutsideWindow, Plan: r.Plan, Reverts: r.Reverts, Fleet: r.Fleet, FleetTargets: r.FleetTargets}); err != nil {
			return err
		}
		defer func() {
			end := auditRecord{Run: "end", Result: "ok"}
			switch {
			case errors.Is(runErr, ErrParked):
				end.Result, end.Error = Parked, runErr.Error()
			case runErr != nil:
				end.Result, end.Error = Failed, runErr.Error()
			}
			if err := appendAudit(end); err != nil && runErr == nil {
				runErr = err
			}
		}()
	}

	// Once the park is due it is over: the step it waited at checks again, and
	// parks again if it must.
	var parked *parkRecord
	if r.Resume && st.Parked != nil && !env.DryRun {
		parked, st.Parked = st.Parked, nil
		if keepsState {
			if err := saveState(ctx, lease, st); err != nil {
				return err
			}
		}
	}

	// The credentials made for the run are revoked when it ends, whatever the
	// outcome (this runs before the end line above is written).
	ctx, endCredentials := r.trackCredentials(ctx, env, scrub, prompt, emit, &st, lease, appendTo, &audit, dir, keepsAudit)
	defer endCredentials()

	var in *answers // reads only while a step asks, which dry-run never does
	if env.In != nil {
		in = newAnswers(env.In)
		defer in.close()
	}

	for i, s := range r.Steps {
		if err := ctx.Err(); err != nil {
			if cause := context.Cause(ctx); errors.Is(cause, ErrLockLost) {
				return cause
			}
			return err
		}
		// A revert of a parked run ends the park once it goes on: at the first step
		// that doesn't ask (the target's gate comes first, and a no there leaves the
		// run parked).
		if _, asks := s.(question); pe != nil && !pe.ended && !asks {
			if err := r.endPark(ctx, pe, st, endedPark); err != nil {
				return err
			}
		}
		name := s.Name()
		if completed[name] {
			env.ran[name] = true
			if err := record(name, Resumed, nil); err != nil {
				return err
			}
			continue
		}

		if _, ok := s.(notUndoneStep); ok {
			// A revert's place for a step that has no undo: it says so, and
			// the revert goes on with the others.
			env.NotUndone++
			if env.DryRun {
				emit(Event{Event: "step", Step: name, Result: NotUndone, Error: "has no undo"})
				continue
			}
			if err := write(auditRecord{Step: name, Result: NotUndone}, errors.New("has no undo")); err != nil {
				return err
			}
			if err := complete(name); err != nil {
				return err
			}
			continue
		}

		env.enter(s)
		emit(Event{Event: "step-start", Step: name})
		q, asks := s.(question)
		limits := LimitsOf(s)
		var (
			done  bool
			err   error
			phase string
			// result is Applied when this attempt's Apply succeeded;
			// applied is set when an earlier attempt's Apply ran.
			result  Result
			applied bool
			attempt int // numbered only when there can be several
			wait    = limits.Wait
			// checks counts the checks of a step with Limits.Poll, which
			// waits until started+Within.
			checks  int
			waited  bool // its Check said not done, so it waits
			started = r.clock()
		)
		// A step that parked the run counts its limit from the first time it
		// waited, and a step that waits for a time is done when that time has
		// come, by this run's clock.
		if parked != nil && parked.Step == name {
			started, checks = parked.Started, parked.Checks
		}
		waits := waiterOf(s)
		parks := waits != nil || limits.Park
		// pause waits d, or fails the step when the run is stopped first.
		pause := func(d time.Duration, next string) error {
			select {
			case <-ctx.Done():
				// Stopped while waiting, by Ctrl-C or SIGTERM: the step
				// failed, and --resume tries it again.
				err := fmt.Errorf("stopped before %s: %w", next, context.Cause(ctx))
				stepErr := &StepError{Step: name, Phase: "wait", Err: scrub.err(err)}
				return errors.Join(stepErr, write(auditRecord{Step: name, Result: Failed, Attempt: attempt, Checks: checks}, err))
			case <-time.After(d):
				return nil
			}
		}
		for try := 1; ; {
			if limits.Attempts > 1 {
				attempt = try
			}
			phase, result = "check", ""
			if waits != nil {
				done, err = !r.clock().Before(waits.dueAt(started)), nil
			} else {
				done, err = s.Check(ctx, env)
			}
			if limits.Poll > 0 {
				checks++
			}
			if err == nil && !done && !env.DryRun && slices.Contains(r.NoChange, name) {
				err = ErrNotApproved
				break
			}
			if err == nil && !done && !env.DryRun && !asks && parks {
				// A step that waits for a time with the process ended: unless
				// its limit has passed, the run is parked until it is due.
				due := time.Time{}
				if waits != nil {
					due = waits.dueAt(started)
				} else {
					left := started.Add(limits.Within).Sub(r.clock())
					if left <= 0 {
						phase, err = "wait", &NotDoneError{After: limits.Within, Checks: checks}
						break
					}
					due = r.clock().Add(min(limits.Poll, left))
				}
				return r.park(ctx, lease, &st, name, started, due, checks, keepsState, emit, appendAudit)
			}
			if err == nil && !done && !env.DryRun && !asks && limits.Poll > 0 {
				// A waiting step: check again until done, or until
				// Within has passed. Waiting isn't an attempt.
				left := started.Add(limits.Within).Sub(r.clock())
				if left <= 0 {
					// Not an attempt that failed: the loop ends here.
					phase, err = "wait", &NotDoneError{After: limits.Within, Checks: checks}
					break
				}
				if !waited {
					waited = true
					emit(Event{Event: "step", Step: name, Result: Waiting, Wait: short(limits.Poll), Within: short(limits.Within)})
				}
				if err := pause(min(limits.Poll, left), fmt.Sprintf("check %d", checks+1)); err != nil {
					return err
				}
				// The check answered: Attempts bounds failures in a row.
				try, wait = 1, limits.Wait
				continue
			}
			if err == nil && !done && !env.DryRun && !asks {
				phase = "apply"
				if err = s.Apply(ctx, env); err == nil {
					result = Applied
				}
			}
			if err == nil || env.DryRun || try >= limits.Attempts || ctx.Err() != nil || errors.Is(err, ErrNoOutput) || isNoRetry(err) {
				break
			}
			applied = applied || phase == "apply"
			next := wait
			if d, ok := retryWait(err); ok {
				next = min(d, maxWait) // the server said how long
			}
			if limits.Poll > 0 {
				next = max(min(next, started.Add(limits.Within).Sub(r.clock())), 0)
			}
			emit(Event{Event: "step", Step: name, Result: Retrying, Attempt: attempt, Error: err.Error(), Wait: short(next)})
			if err := appendAudit(auditRecord{Step: name, Result: Retrying, Attempt: attempt, Error: err.Error(), Checks: checks}); err != nil {
				return err
			}
			if err := pause(next, fmt.Sprintf("attempt %d", try+1)); err != nil {
				return err
			}
			wait = min(wait*2, maxWait)
			try++
		}
		if err != nil && env.DryRun && errors.Is(err, ErrNoOutput) {
			// An earlier step's Apply would set it; a dry run can't know.
			env.WouldChange++
			emit(Event{Event: "step", Step: name, Result: Unknown, Error: err.Error() + " yet"})
			continue
		}
		if err != nil {
			err = lockLost(ctx, err)
			stepErr := &StepError{Step: name, Phase: phase, Err: scrub.err(err)}
			return errors.Join(stepErr, write(auditRecord{Step: name, Result: Failed, Attempt: attempt, Checks: checks}, err))
		}
		switch {
		case env.DryRun && done:
			err = record(name, WouldSkip, nil)
		case env.DryRun && parks:
			// It would park the run, which changes nothing.
			due := r.clock().Add(limits.Poll)
			if waits != nil {
				due = waits.dueAt(started)
			}
			emit(Event{Event: "step", Step: name, Result: WouldPark, Due: due.UTC()})
		case env.DryRun && limits.Poll > 0:
			// It would wait, which changes nothing.
			emit(Event{Event: "step", Step: name, Result: WouldWait, Wait: short(limits.Poll), Within: short(limits.Within)})
		case env.DryRun && asks:
			text, _ := q.question()
			h, handed := r.Handoffs[name]
			emit(Event{Event: "step", Step: name, Result: WouldAsk, Text: text, HandedOff: handed, Who: h.Who})
		case env.DryRun:
			// A dry run writes no audit log: the event is all there is.
			env.WouldChange++
			emit(Event{Event: "step", Step: name, Result: WouldApply, Changes: describe(ctx, env, s)})
		case done:
			// After a failed Apply, Check finding the step done means that
			// Apply made the change.
			res := Skipped
			rec := auditRecord{Step: name, Attempt: attempt}
			switch {
			case applied:
				res = Applied
			case waited || parked != nil && parked.Step == name:
				res, rec.Checks, rec.Waited = Waited, checks, short(r.clock().Sub(started).Round(time.Second))
			}
			rec.Result = res
			if err = write(rec, nil); err == nil {
				err = complete(name)
			}
		case asks:
			var (
				rec    auditRecord
				askErr error
			)
			if h, handed := r.Handoffs[name]; handed {
				rec, askErr = r.handOff(ctx, dir, prompt, emit, appendAudit, st.RunID, process, q, h)
			} else {
				rec, askErr = ask(ctx, env, prompt, in, q, r.Steps[i+1:], emit)
			}
			if askErr != nil {
				askErr = lockLost(ctx, askErr)
				stepErr := &StepError{Step: name, Phase: "ask", Err: scrub.err(askErr)}
				return errors.Join(stepErr, write(rec, askErr))
			}
			if _, gate := q.question(); gate {
				if st.GateParams == nil {
					st.GateParams = map[string]map[string]string{}
				}
				st.GateParams[name] = r.Params
			}
			if err = write(rec, nil); err == nil {
				err = complete(name)
			}
		default: // result is Applied: Apply succeeded above
			if err = write(auditRecord{Step: name, Result: result, Attempt: attempt}, nil); err == nil {
				err = complete(name)
			}
		}
		if err != nil {
			return err
		}
	}
	if keepsState && !env.DryRun {
		if pe != nil && !pe.ended {
			if err := r.endPark(ctx, pe, st, endedPark); err != nil {
				return err
			}
		}
		// Only a resume needs the outputs, and a finished run has nothing to
		// resume: don't leave them on disk.
		st.Outputs = nil
		if err := saveState(ctx, lease, st); err != nil {
			return err
		}
	}
	return nil
}

// endPark replaces the parked run's state with the revert's, which says the park
// is over, and tells ParkEnded.
func (r *Runner) endPark(ctx context.Context, pe *parkEndLease, st state, ended *Abandoned) error {
	if err := pe.end(ctx, st); err != nil {
		return err
	}
	if r.ParkEnded != nil {
		r.ParkEnded(*ended)
	}
	return nil
}

// park records that the run waits at step until due, and ends it with a
// *ParkedError: the state says what is due, the lock and the credentials of
// the run are let go as the process ends, and --resume goes on once it is
// due.
func (r *Runner) park(ctx context.Context, lease store.Lease, st *state, step string, started, due time.Time, checks int, keepsState bool, emit func(Event), appendAudit func(auditRecord) error) error {
	if !keepsState {
		return fmt.Errorf("step %q parks the run, which needs a state to resume from (a Dir or a StatePath)", step)
	}
	due, started = due.UTC(), started.UTC()
	st.Parked = &parkRecord{Step: step, Started: started, Due: due, Checks: checks}
	if err := saveState(ctx, lease, *st); err != nil {
		return err
	}
	emit(Event{Event: "step", Step: step, Result: Parked, Due: due, Checks: checks})
	if err := appendAudit(auditRecord{Step: step, Result: Parked, Due: due, Checks: checks}); err != nil {
		return err
	}
	return &ParkedError{Step: step, Due: due, RunID: st.RunID}
}

// LockState takes the lock that a run with Options.StatePath statePath
// holds for its whole duration, so a program can change the run's files
// while no run uses them. It fails with ErrLocked when a run holds it, after
// waiting a few tens of milliseconds for a lock that is only taken for an
// instant. Closing what it returns releases it. Locking is unix-only.
func LockState(statePath string) (io.Closer, error) {
	return store.Files(statePath, "").Lock(context.Background())
}

// LockHeld returns ErrLocked when a run holds the lock of the state at
// statePath. It takes no lock that a run or a clean can collide with for
// more than an instant: they wait for it. A state that was never locked is
// not held, and the lock file is not made.
func LockHeld(statePath string) error {
	return store.Files(statePath, "").Held(context.Background())
}

// backing is where the run keeps its state and audit log: Options.Dir, or the
// files Options.StatePath and AuditPath name. keepsState and keepsAudit say
// which it keeps.
func (r *Runner) backing() (dir store.Dir, keepsState, keepsAudit bool) {
	if r.Dir != nil {
		return r.Dir, true, true
	}
	return store.Files(r.StatePath, r.AuditPath), r.StatePath != "", r.AuditPath != ""
}

func (r *Runner) validate() error {
	if _, keepsState, _ := r.backing(); r.Resume && !keepsState {
		return errors.New("resume needs a state file")
	}
	if _, _, keepsAudit := r.backing(); len(r.Handoffs) > 0 && !keepsAudit {
		return errors.New("a handed-off step needs an audit log (a Dir or an AuditPath): the other person's answer reaches the run through its audit log")
	}
	seen := make(map[string]bool, len(r.Steps))
	for _, s := range r.Steps {
		name := s.Name()
		if name == "" {
			return errors.New("step with empty name")
		}
		if !utf8.ValidString(name) {
			// The state and audit log are JSON, which needs valid UTF-8.
			return fmt.Errorf("step name %q is not valid UTF-8", name)
		}
		if seen[name] {
			// Resume identifies steps by name, so names must be unique.
			return fmt.Errorf("duplicate step name %q", name)
		}
		seen[name] = true
	}
	return nil
}

func (r *Runner) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	if r.Clock != nil {
		return r.Clock()
	}
	return time.Now()
}

func loadState(ctx context.Context, dir store.Dir) (state, error) {
	data, err := dir.LoadState(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return state{}, fmt.Errorf("%w: %s", ErrNoPreviousRun, dir)
	}
	if err != nil {
		return state{}, fmt.Errorf("read state: %w", err)
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return state{}, fmt.Errorf("parse state %s: %w", dir, err)
	}
	if st.Outputs, err = loadOutputs(st.Saved); err != nil {
		return state{}, fmt.Errorf("parse state %s: %w", dir, err)
	}
	return st, nil
}

// lockLost is err, or ErrLockLost when the run was stopped because it lost
// its lock: the step then failed for that, whatever it says ("context
// canceled"), and a run that lost the lock must not undo anything.
func lockLost(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrLockLost) && !errors.Is(err, ErrLockLost) {
		if errors.Is(err, context.Canceled) {
			return ErrLockLost
		}
		return fmt.Errorf("%w (the step stopped with: %v)", ErrLockLost, err)
	}
	return err
}

// saveState replaces the state atomically and durably (see store.Dir): a
// returned nil means the new state is kept.
func saveState(ctx context.Context, lease store.Lease, st state) error {
	st.Saved = saveOutputs(st.Outputs)
	// Outputs are already encoded to round-trip. Params are recorded for
	// people only (a resume uses its own), so bytes in them that aren't valid
	// UTF-8 are written as U+FFFD rather than failing the save.
	data, err := json.Marshal(st, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return err
	}
	if err := lease.SaveState(ctx, data); err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	return nil
}

// Descriptions are cut at maxChangeLines lines of at most maxChangeLine
// bytes each, so a large diff can't bury the plan.
const (
	maxChangeLines = 30
	maxChangeLine  = 200
)

// describe is what step s says its Apply would change, cut to size, or ""
// when it says nothing.
func describe(ctx context.Context, env *Env, s Step) string {
	d, ok := s.(Describer)
	if !ok {
		return ""
	}
	text, err := d.Describe(ctx, env)
	if err != nil {
		return "can't say what would change: " + err.Error()
	}
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	cut := 0
	if len(lines) > maxChangeLines {
		cut = len(lines) - (maxChangeLines - 1)
		lines = lines[:maxChangeLines-1]
	}
	for i, l := range lines {
		if len(l) > maxChangeLine {
			l = l[:maxChangeLine]
			for !utf8.ValidString(l) {
				l = l[:len(l)-1]
			}
			lines[i] = l + " [...]"
		}
	}
	if cut > 0 {
		lines = append(lines, fmt.Sprintf("[%d more lines not shown]", cut))
	}
	return strings.Join(lines, "\n")
}

// recoveryTime is the objective the start line records: none for a run that undoes another.
func (r *Runner) recoveryTime() string {
	if r.Reverts != "" {
		return ""
	}
	return r.RecoveryTime
}
