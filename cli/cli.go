// Package cli makes a command-line tool from the processes you write, as
// `<tool> {system} {resource} {action}`, each with a dry run, a resume after a
// failure and an audit log. Start with the guide
// https://github.com/TheLoomLabs/zoidberg/blob/main/docs/getting-started.md.
// `zoidberg init` writes the main below for you.
//
// A tool's own main calls New, executes the returned command and exits with
// ExitCode:
//
//	func main() {
//		os.Exit(cli.ExitCode(cli.New("mytool", systems...).Execute()))
//	}
//
// While an action runs, the first SIGINT, SIGTERM or SIGHUP cancels its context,
// which stops the running step and records it as failed. A second signal
// kills the tool, for a step that doesn't watch its context.
//
// Every action command takes:
//
//	--dry-run   run each step's Check only and print the plan, with what
//	            each step would change (alias --explain)
//	--resume    continue the last run of this action after a failure
//	--yes       pass confirmation gates without asking
//	--allow-changed    with --resume: continue even though the action's steps changed
//	--non-interactive  never ask; a step that needs an answer fails
//	--output json      write the run as JSON events on stdout
//	--exit-code        with --dry-run: exit 5 when a step would change something
//	--reason TEXT      why the run is made, such as a change ticket: one line,
//	                   recorded in the audit log, runs and the start event
//	--change ID        the change ticket the run is made under, recorded apart
//	                   from the reason; a target can require it
//
// Manual steps and gates ([engine.Manual], [engine.Gate]) read the
// operator's answer from stdin. When stdin is not a terminal, or with
// --non-interactive, they fail at once instead of waiting: pass --yes for
// gates, and give manual steps a Done check.
//
// # Exit codes
//
// ExitCode turns the error from Execute into the tool's exit code: 0 when
// the run succeeded, 1 when a step failed or was refused, 2 for a wrong
// command line or a --resume that can't continue, 3 when a manual step or
// gate needed a person and the run couldn't ask, 4 when another run of the
// action holds its lock, 5 when a dry run with --exit-code found a step
// that would change something (a gate or manual step that would ask
// doesn't count), and 129, 130 or 143 when SIGHUP, SIGINT or SIGTERM
// stopped the run (128 plus the signal number, as shells report it).
//
// # JSON output
//
// With --output json, stdout carries one JSON object per line and nothing
// else; the steps' own output, questions and messages go to stderr. Every
// object has "v", the schema version ([engine.EventVersion]), and "event",
// its kind. The run's events are [engine.Event]: start, step-start, ask and
// step. The last line is always an end event, unless the command line
// couldn't be parsed:
//
//	{"v":1,"event":"end","result":"failed","exit_code":1,"error":"..."}
//
// result is one of ok, failed, usage, needs-person, locked, would-change,
// hangup, interrupted and terminated, matching the exit code. An ask event for a
// gate without a Summary carries the plan of the steps up to the next gate,
// when the run can ask: one that can't fails before building the plan,
// whose checks may resolve secrets and connect.
// Errors are the same text, with the same redaction, as the text output
// shows.
//
// State and the audit log live in <state-dir>/<system>/<resource>/<action>/
// as state.json and audit.jsonl. The root flag --state-dir overrides the
// default $XDG_STATE_HOME/<tool>, or ~/.local/state/<tool> when unset.
//
// An action with parameters (Action.Params and Build) gets one flag per
// parameter and keeps its state in a subdirectory per set of values, so runs
// with different values have separate state, locks and resume. Each value is
// checked against its Param's Type, Choices and Validate before Build runs;
// a bad one stops the run with exit code 2.
//
// # Targets
//
// The root flag --target runs an action against a named environment, such
// as staging or prod, from the tool's targets file: --config, or
// $XDG_CONFIG_HOME/<tool>/targets.json (~/.config/<tool>/targets.json when
// that is unset). The file is JSON:
//
//	{
//	  "default": "staging",
//	  "targets": {
//	    "staging": {"settings": {"host": "db.staging.example.com"},
//	                "secrets": {"dsn": "env:STAGING_DSN"}},
//	    "prod": {"confirm": true,
//	             "settings": {"host": "db.example.com"},
//	             "secrets": {"dsn": "keychain:pgops/prod"}}
//	  }
//	}
//
// A target's settings and secrets give values to the action's parameters
// of the same names, so Build and the steps read them as they read any
// value. A flag can't change a value the target sets; flags give the
// parameters it doesn't set their values. Every key must name a
// parameter of one of the tool's actions, so a misspelled key is an error
// rather than a parameter left at its default. Secrets must be references
// (see package secret), which the steps resolve when they need them, and a
// setting that looks like it holds a password, such as a URL with one or
// a password= pair, is refused: a best-effort check, since the rule is
// that secrets go in secrets. Target names are lowercase letters, digits
// and '-'.
// Without --target, the default target is used; with neither, or without
// the file, actions run as if there were no targets.
//
// A run against a target keeps its state, lock and audit log in its own
// directory, records the target in every audit line and the start event,
// and, for a target with "confirm", asks first, as a gate does, showing the
// target's values and the plan. A target with "require_reason": true refuses
// a run without --reason, but a dry run, with exit code 2 before any check.
// A target's "webhook", a secret reference to a URL, gets a JSON message
// when each run against it starts and when it ends (a run that doesn't start
// sends none: a dry run, one that finds another run holding the lock, or a
// refused --resume): the tool, action, target, values, reason, user, and at
// the end the result and the step that failed, never a secret or the run's
// error. A message that can't be sent within 5 seconds of resolving the
// reference is a warning, without the URL, never a failed run. --reason must
// be one line of at most 500 bytes, without control or format characters.
//
// Every system also gets a built-in `config show` that prints its Config
// and the targets.
//
// `<tool> runs` lists recent runs from the audit logs, newest first, with
// filters for the action, target and result, and `<tool> runs show RUN`
// shows one run's steps and, when it can be continued, the command that
// resumes it. Both take --output json. `<tool> runs clean` removes old runs
// by age or by count, keeping the ones --resume can continue.
//
// `<tool> --version` prints [Version], which a release build sets, or what
// the build recorded, or says it is a development build.
//
// `<tool> docs` prints Markdown documentation for the whole tool: every
// action's command line, parameters and steps. `<tool> docs --check FILE`
// fails when FILE differs from it, so a test can keep committed docs current.
// To list a parameterized action's steps, docs calls Build with placeholder
// values, which is why Build must not have side effects.
package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/store"
)

// System groups the resources of one system, such as a database cluster.
type System struct {
	Name  string
	Short string
	// Config is non-secret settings, shown by `config show`.
	Config    map[string]string
	Resources []Resource
}

// Resource groups the actions on one kind of thing in a system.
type Resource struct {
	Name    string
	Short   string
	Actions []Action
}

// Action is one process: an ordered list of steps.
//
// A fixed process sets Steps. A process that takes parameters declares them
// in Params and sets Build instead: each parameter becomes a flag on the
// action's command, and Build turns the parsed values into the steps. Each
// set of values has its own state, lock and resume, and the values are
// recorded in every audit line.
type Action struct {
	Name  string
	Short string
	Steps []engine.Step
	// Version is the process's version. It is part of the fingerprint that
	// --resume compares with the run it continues, with the step names in
	// order. Change it when steps keep their names but change what they do.
	Version string

	Params []Param
	// Build returns the steps for one set of parameter values. It gets a copy:
	// state, locking and the audit always use the values exactly as given,
	// so changing the map can't change which run a value set belongs to.
	// An error stops the run before any step is checked.
	//
	// Build must not have side effects: no connections, files or commands.
	// `docs` calls it with placeholder values to list the steps. Do that work
	// in the steps, which run only when the action does.
	Build func(Values) ([]engine.Step, error)

	// Examples are ways to run the action, which --help and docs show.
	Examples []Example

	// LintIgnore silences findings of the lint command for this action, each
	// with the reason it is fine here. See LintIgnore.
	LintIgnore []LintIgnore

	// Uses are the actions whose steps this action's Build puts in its list
	// with Use.Steps. They are declared here so that the rules of a target, the
	// locks, lint and the docs know them before Build runs, and so that tool
	// registration can refuse a cycle. See Use.
	Uses []Use

	// Rehearse, when set, opts the action in to `rehearse`: the command that runs
	// the actions that have it, unattended, against a target that isn't
	// production, to find the ones that no longer work. Leave it nil for an
	// action that sends mail, pages people or must not run by surprise.
	Rehearse *Rehearsal
}

// Rehearsal says how an action is rehearsed.
type Rehearsal struct {
	// Undo reverts a rehearsal that ended ok, or that stopped at a manual step,
	// with the process's own undos, so that the next one starts from the same
	// place. Without it the target is left as the run changed it. A rehearsal that
	// broke is never undone: what it left is what a person reads.
	Undo bool
}

// Example is one way to run an action, such as {"--name app --target prod",
// "Create the app role on prod"}.
type Example struct {
	// Args follow the action's command. Each flag in them must be one the
	// action takes: New panics on another, so a renamed parameter can't
	// leave an example that no longer works.
	Args string
	// Text says what the example does, in one line.
	Text string
}

// Param declares one action parameter, given as --<Name> <value>.
// Values come from the command line, so they show up in shell history and
// the audit log: don't use parameters for secrets.
//
// Before Build runs, the cli checks each value: Required, then Type and
// Choices, then Validate. A value that fails stops the run with a message
// naming the flag and exit code 2, so a bad value never reaches a step.
// --help and docs show the type, the choices and the default.
type Param struct {
	Name  string
	Usage string
	// Required parameters must be given a non-empty value.
	Required bool
	Default  string
	// Env, when set, is the name of an environment variable. A parameter that no
	// target sets and whose flag isn't on the command line takes the variable's value,
	// when it isn't empty, before Default does. So the order is the target, the flag,
	// the variable, the default, and the value is settled before the run starts: the
	// run's header, the audit log, runs, a plan and the run's own state all hold the
	// value the steps get, and a resume goes by the values the run recorded, which it
	// finds from the flags and the variable as they are now. A variable that is set
	// but empty is no value. A flag given empty (--env=) is refused when there is a
	// Default, since the steps would not see the empty value: leave the flag out.
	Env string
	// Type is the kind of value: String (the zero value), Int or Bool.
	Type Type
	// Choices, if set, are the only values allowed. They need Type String.
	// An empty value given on the command line (--env=) is refused unless
	// "" is one of them, and always for an Int or a Bool.
	Choices []string
	// Validate, if set, checks a value after its type and choices do, and
	// says what is wrong with it. It isn't called for an optional parameter
	// left empty, nor by docs, which calls Build with placeholder values.
	Validate func(string) error
	// SameRun marks a parameter that doesn't decide which run this is, such
	// as how long to wait before a change. By default each set of values is
	// its own run, with its own state, lock and --resume. Runs whose values
	// differ only in SameRun parameters are one run: they share all three,
	// and a resume uses the value it is given, asking again at each gate
	// passed with other values. Build, the audit log, --help and docs still
	// get the value. Adding or removing SameRun changes which values name a
	// run, so --resume doesn't find runs started before. Never mark a
	// parameter that changes what the run touches, such as a path, host or
	// name: runs that touch different things would share state, and a
	// resume could skip a step that was only done for the other one.
	SameRun bool
}

// Values maps each declared parameter name to its value.
type Values map[string]string

// Version is what a tool's --version prints. A release build sets it, as
// the release setup zoidberg init writes does, with
//
//	-ldflags "-X github.com/TheLoomLabs/zoidberg/cli.Version=v1.2.0"
//
// Left empty, --version prints the version Go recorded in the build: the
// one go install was given, or one made up from the commit of the checkout
// it was built in. A build with neither says it is a development build, so
// --version always works.
var Version string

// toolVersion is the version --version prints.
func toolVersion() string {
	info, _ := debug.ReadBuildInfo()
	return versionOf(Version, info)
}

// versionOf is the version to print: version when a release build set it,
// else the one Go recorded in info (nil when there is none), else a note
// that this is a development build.
func versionOf(version string, info *debug.BuildInfo) string {
	if version != "" {
		return version
	}
	if info == nil {
		return "(development build)"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var commit string
	var modified bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value[:min(len(s.Value), 12)]
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	switch {
	case commit != "" && modified:
		return "(development build, commit " + commit + ", with changes)"
	case commit != "":
		return "(development build, commit " + commit + ")"
	}
	return "(development build)"
}

// New returns the root command for tool. It panics on an empty, duplicate
// or reserved name, since those are programming errors in the registration.
func New(tool string, systems ...System) *cobra.Command {
	root := &cobra.Command{
		Use:          tool,
		SilenceUsage: true,
		Version:      toolVersion(),
	}
	var g *globals
	root.PersistentPreRun = func(cmd *cobra.Command, _ []string) { g.errOut = cmd.ErrOrStderr() }
	stateDir := root.PersistentFlags().String("state-dir", "",
		"directory for run state and audit logs (default $XDG_STATE_HOME/"+tool+")")
	g = &globals{tool: tool, stateDir: stateDir, params: map[string]bool{}, actions: map[string][]Param{}}
	g.config = root.PersistentFlags().String("config", "",
		"targets file (default $XDG_CONFIG_HOME/"+tool+"/targets.json)")
	g.target = root.PersistentFlags().String("target", "",
		"the target to run against, from the targets file (default: its default target, if any)")

	sysNames := names(tool, "help", "completion", "docs", "runs", "check", "lint", "rot", "rehearse", "plan", "apply", "rules") // cobra adds help and completion
	root.AddCommand(docsCmd(tool, systems))
	root.AddCommand(runsCmd(g))
	root.AddCommand(checkCmd(g))
	root.AddCommand(lintCmd(g))
	root.AddCommand(rotCmd(g))
	root.AddCommand(rehearseCmd(g))
	root.AddCommand(planCmd(g))
	root.AddCommand(applyCmd(g))
	root.AddCommand(rulesCmd(g))
	for _, sys := range systems {
		sysNames.add(sys.Name)
		sysCmd := group(sys.Name, orSaid(printable.Line(sys.Short), "Commands for "+sys.Name))
		root.AddCommand(sysCmd)

		resNames := names(sys.Name, "config")
		sysCmd.AddCommand(configCmd(g, sys))
		for _, res := range sys.Resources {
			resNames.add(res.Name)
			resCmd := group(res.Name, orSaid(printable.Line(res.Short), "Commands for "+sys.Name+" "+res.Name))
			sysCmd.AddCommand(resCmd)

			actNames := names(sys.Name + " " + res.Name)
			for _, act := range res.Actions {
				actNames.add(act.Name)
				checkAction(sys.Name+" "+res.Name+" "+act.Name, act)
				for _, p := range act.Params {
					g.params[p.Name] = true
				}
				g.actions[sys.Name+" "+res.Name+" "+act.Name] = act.Params
				g.all = append(g.all, checkItem{[]string{sys.Name, res.Name, act.Name}, act})
				resCmd.AddCommand(actionCmd(g, []string{sys.Name, res.Name, act.Name}, act))
			}
		}
	}
	checkUses(g.all)
	return root
}

// globals are the root command's flags.
type globals struct {
	tool                     string
	stateDir, config, target *string
	// params are the names of all the tool's parameters, which are the
	// keys a target may have.
	params map[string]bool
	// actions are each action's parameters, by its path, such as
	// "site release deploy".
	actions map[string][]Param
	// all are the tool's actions in order, which check goes through.
	all []checkItem
	// errOut is where a command's warnings go; warnedState says the one about
	// --state-dir has been given.
	errOut      io.Writer
	warnedState bool
}

// runOpts are what one run of an action is asked to do: the flags of its
// command, or an applied plan's.
type runOpts struct {
	dryRun, resume, yes, allowChanged, nonInteractive, exitCode, outsideWindow bool
	output, reason, change                                                     string
	flagValues                                                                 map[string]*paramValue
	// plan is a file to save the dry run to, as a plan; apply is the
	// approved plan to carry out, from planPath.
	plan     string
	apply    *planFile
	planPath string
	// revert is the run to undo: an ID, or the start of one.
	revert string
	// undoOnFailure undoes the steps a run changed when a step of it fails.
	undoOnFailure bool
	// confirmWait is how long the run waits for a step that another person
	// confirms; zero stops it at once, exit code 3, for --resume to go on.
	confirmWait time.Duration
	// unlock breaks the lock held on the action and target, and starts no run.
	unlock bool
	// abandon ends the parked run of the action and target, and starts no run.
	abandon bool
	// resumeParked, with resume, goes on only with a run that is still parked.
	resumeParked bool
	// fleet is the id of the fleet run this run is one target of (see
	// runFleet), recorded on its start line; runID, when set, is given the
	// run's id as it starts.
	fleet string
	// fleetTargets are the names the fleet selected, recorded with fleet.
	fleetTargets []string
	runID        *string
	// stopped, when set, is told why the run's context ended if it did, as the
	// run returns: a signal reaches every run's own handler, and a fleet must
	// know before it counts the run's place free.
	stopped func(cause error)
	// cfg, when set, is the targets file as the fleet read it, inventories run:
	// a fleet's targets all run with the one list it selected from, and the
	// inventory command is run once for the command, not once per target.
	cfg *config
}

// runAction runs an action, or checks it with a dry run, as o says: the code
// behind an action's command and behind apply.
func runAction(cmd *cobra.Command, g *globals, path []string, act Action, o *runOpts) (err error) {
	dryRun, resume, yes, allowChanged, nonInteractive, exitCode, outsideWindow := o.dryRun, o.resume, o.yes, o.allowChanged, o.nonInteractive, o.exitCode, o.outsideWindow
	output, reason, change, flagValues := o.output, o.reason, strings.TrimSpace(o.change), o.flagValues
	if o.plan != "" {
		dryRun = true // a plan is what a dry run found
	}
	env := &engine.Env{
		Out: cmd.OutOrStdout(), Prompt: cmd.ErrOrStderr(), DryRun: dryRun,
		In: terminal(cmd.InOrStdin()), Yes: yes,
	}
	if nonInteractive {
		env.In = nil
	}
	switch output {
	case "text":
	case "json":
		// stdout carries only the events; everything a person
		// reads, including the steps' own output, goes to stderr.
		stdout := cmd.OutOrStdout()
		env.Out = cmd.ErrOrStderr()
		env.Events = func(e engine.Event) { writeJSON(stdout, e) }
		defer func() {
			end := newEndEvent(err)
			if o.fleet != "" {
				end.Target = *g.target // the events of a fleet's runs interleave
			}
			writeJSON(stdout, end)
		}()
	default:
		return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
	}
	var startedRefusal, runNote string
	var planEvents []engine.Event
	forwardID := "" // the run this invocation started, which a failure may undo
	if o.apply != nil {
		o.revert = o.apply.Reverts // a plan of a revert applies the revert
	}
	if o.plan != "" || o.apply != nil || o.revert != "" || o.undoOnFailure || o.runID != nil {
		// The plan is made from the dry run's events, and an applied plan
		// records the run it started.
		env.Observe = func(e engine.Event) {
			planEvents = append(planEvents, e)
			if e.Event == "start" && forwardID == "" {
				forwardID = e.RunID
				if o.runID != nil {
					*o.runID = e.RunID
				}
			}
			if e.Event == "start" && o.apply != nil && !resume && o.apply.Started == nil {
				// The run's ID goes into the plan as the run starts, so a
				// kill -9 leaves a plan that --resume can continue.
				a := o.apply
				a.Started = &planStarted{By: operator(), At: now().UTC().Truncate(time.Second), RunID: e.RunID}
				a.Started.Sum = a.Started.sum(a.Approved.Sum)
				if werr := a.write(o.planPath, true); werr != nil {
					fmt.Fprintf(env.Prompt, "warning: %s couldn't be marked as started: %v\n", o.planPath, werr)
				}
			}
		}
	}
	name := strings.Join(path, " ")
	if o.plan != "" && resume {
		return withCode(ExitUsage, errors.New("--plan makes a plan from a dry run; it can't be used with --resume"))
	}
	if allowChanged && !resume {
		return withCode(ExitUsage, errors.New("--allow-changed only applies with --resume"))
	}
	if exitCode && !dryRun {
		return withCode(ExitUsage, errors.New("--exit-code only applies with --dry-run"))
	}
	if o.undoOnFailure && (dryRun || o.revert != "") {
		return withCode(ExitUsage, errors.New("--undo-on-failure only applies to a run that changes something: not with --dry-run, --plan or --revert"))
	}
	if o.unlock {
		if dryRun || resume || allowChanged || outsideWindow || o.revert != "" || o.undoOnFailure || o.apply != nil {
			return withCode(ExitUsage, errors.New("--unlock stands alone: it breaks the lock held on this action and target and starts no run, so give it only the target, the action's values and --reason"))
		}
		if strings.TrimSpace(reason) == "" {
			return withCode(ExitUsage, errors.New("--unlock needs --reason, saying why the lock is broken, such as --reason \"CHG-1234 the machine that ran it is gone\""))
		}
	}
	if o.abandon {
		if dryRun || resume || allowChanged || outsideWindow || o.revert != "" || o.undoOnFailure || o.apply != nil || o.unlock {
			return withCode(ExitUsage, errors.New("--abandon stands alone: it ends the parked run of this action and target and starts no run, so give it only the target, the action's values and --reason"))
		}
		if strings.TrimSpace(reason) == "" {
			return withCode(ExitUsage, errors.New("--abandon needs --reason, saying why the parked run is ended, such as --reason \"CHG-1234 the cut-over was called off\""))
		}
	}
	reason = strings.TrimSpace(reason)
	given := reason // what the person said, for --outside-window
	if reason == "" && o.apply != nil {
		reason = o.apply.Reason // the plan's, unless apply is given its own
	}
	if !oneLine(reason) || len(reason) > maxReason {
		return withCode(ExitUsage, fmt.Errorf("--reason must be one line of text, at most %d bytes", maxReason))
	}
	if o.apply != nil {
		// A plan was approved under its change ticket: an apply is made under that one, and not under another that
		// the approver never saw.
		if change != "" && change != o.apply.Change {
			if o.apply.Change == "" {
				return withCode(ExitUsage, fmt.Errorf("--change %s: plan %s was made without a change ticket, so it is applied without one", change, o.apply.id()))
			}
			return withCode(ExitUsage, fmt.Errorf("--change %s: plan %s was approved under change %s, and is applied under it; make a new plan for another", change, o.apply.id(), o.apply.Change))
		}
		change = o.apply.Change
	}
	if !oneLine(change) || len(change) > maxReason {
		return withCode(ExitUsage, fmt.Errorf("--change must be one line of text, at most %d bytes", maxReason))
	}
	cfg := o.cfg
	if cfg == nil {
		var err error
		if cfg, err = loadConfig(g); err != nil {
			return withCode(ExitUsage, err)
		}
	}
	var tgt *target
	if o.apply == nil {
		if tgt, err = cfg.selectTarget(cmd.Context(), *g.target); err != nil {
			return withCode(ExitUsage, err)
		}
	} else if o.apply.Target != "" {
		// The plan says where it is for: not the default target, and not
		// another one given by --target.
		if *g.target != "" && *g.target != o.apply.Target {
			return withCode(ExitUsage, fmt.Errorf("--target %s: plan %s is for target %s", *g.target, o.apply.id(), o.apply.Target))
		}
		if tgt, err = cfg.lookup(cmd.Context(), o.apply.Target); err != nil {
			return withCode(ExitUsage, err)
		} else if tgt == nil {
			return withCode(ExitUsage, fmt.Errorf("plan %s is for target %s, which %s doesn't have%s", o.apply.id(), o.apply.Target, homeRelative(cfg.path), cfg.inventoryNote()))
		}
	}
	var values, run Values
	var planErr error // what planValues refused, said once the rules have had their say
	if o.apply != nil {
		values, run, planErr = planValues(name, act.Params, tgt, o.apply)
	} else if values, run, err = actionValues(name, act.Params, tgt, flagValues); err != nil {
		if missing, ok := errors.AsType[*missingValueError](err); ok && resume {
			// A resume is of the run with these values: it says which, when they are not given.
			err = &missingValueError{fmt.Sprintf("%s; a --resume gives the values the run had, and `%s runs --action %q` lists them", missing.text, g.tool, name)}
		}
		return withCode(ExitUsage, err)
	}
	st, err := g.openStore(cmd.Context())
	if err != nil {
		if errors.Is(err, store.ErrNotAnswering) {
			err = &storeError{err} // a fleet stops here: the other targets share the store
		}
		return withCode(ExitUsage, err)
	}
	dir := st.Dir(actionKey(path, tgt, run))
	// What the target's rules and settings say about starting: the rules' stops
	// come first, before anything else that could start or change something.
	stops, outside, err := runStops(gateIn{me: whoAmI(), tool: g.tool, tgt: tgt, path: path, act: act, apply: o.apply, dryRun: dryRun,
		outsideWindow: outsideWindow, given: given, reason: reason, change: change, planning: o.plan != "", at: now(), zone: userZone()})
	if err != nil {
		return withCode(ExitUsage, err)
	}
	if s := firstStop(stops, true); s != nil {
		recordRefusal(cmd.Context(), dir, auditLine{
			User: operator(), Target: tgt.name, Params: values, Reason: reason, Change: change, Resume: resume, Reverts: o.revert, Fleet: o.fleet, FleetTargets: o.fleetTargets,
			Error: fmt.Sprintf("%s tried to %s %s: %s", operator(), runVerb(o, resume), strings.Join(path, " "), s.Text),
		}, env.Prompt)
		return withCode(s.Code, errors.New(s.message(tgt)))
	}
	if o.unlock {
		return unlockAction(cmd, dir, path, tgt, values, reason, change)
	}
	if o.abandon {
		return abandonAction(cmd, dir, path, tgt, values, reason, change)
	}
	// The state of an applied plan, and whether its values still hold: said
	// only to someone the rules let run it.
	if o.apply != nil {
		switch word, text := o.apply.status(now()); {
		case word == "approved" && !resume:
		case word == "approved":
			return refused("plan %s was never applied, so there is nothing to resume; apply it without --resume", o.apply.id())
		case word == "started" && resume:
		case word == "started":
			// Refused once the history is known: a started run that was undone
			// can't be continued.
			startedRefusal = fmt.Sprintf("plan %s was %s; continue that run with: %s apply %s --resume", o.apply.id(), text, g.tool, shellQuote(o.planPath))
		case word == "expired" && resume && o.apply.Started != nil && parkedRunID(cmd.Context(), dir) == o.apply.Started.RunID && o.apply.Started.RunID != "":
			// The plan guards starting one that has gone stale. This run started
			// in time, its plan showed the park, and the run says so.
			runNote = "resumed past the plan's expiry (" + utc(o.apply.Expires) + "): the run started in time"
		case word == "expired" && o.apply.Started != nil:
			return refused("plan %s %s: the remaining steps need a new plan and a new approval", o.apply.id(), text)
		case word == "waiting":
			return refused("plan %s is not approved yet: someone other than %s approves it with: %s plan approve %s", o.apply.id(), o.apply.PlannedBy, g.tool, shellQuote(o.planPath))
		default:
			return refused("plan %s is %s; make a new plan", o.apply.id(), text)
		}
	}
	if planErr != nil {
		return planErr
	}
	// The stops that are not the rules': a plan is needed, --outside-window
	// without a reason, the maintenance window, a reason is needed.
	if s := firstStop(stops, false); s != nil {
		return withCode(s.Code, errors.New(s.message(tgt)))
	}
	steps := act.Steps
	if act.Build != nil {
		if steps, err = act.Build(maps.Clone(values)); err != nil {
			return withCode(ExitUsage, err)
		}
		if _, err := builtUses(strings.Join(path, " "), act, steps); err != nil {
			return withCode(ExitUsage, err)
		}
	}
	if len(run) > 0 {
		name += " (" + run.String() + ")"
	}
	if len(values) > 0 {
		fmt.Fprintf(env.Out, "with %s%s\n", printable.Line(values.String()), fromEnvironment(act.Params, tgt, flagValues))
	} else {
		values = nil // a fixed action: no params in the audit
	}

	if o.apply != nil && o.apply.Started != nil {
		if by := undoneBy(cmd.Context(), dir.Audit(), o.apply.Started.RunID); by != "" {
			return refused("plan %s was applied, failed, and was undone (by run %s), so it is spent; make a new plan", o.apply.id(), short(by))
		}
	}
	if startedRefusal != "" {
		return refused("%s", startedRefusal)
	}
	var reverting *revert
	if o.revert != "" {
		var err error
		if reverting, err = revertOf(cmd.Context(), dir.Audit(), o.revert, steps); err != nil {
			if o.apply != nil {
				return refused("%s: %v; make a new plan", name, err) // a plan of a revert that no longer fits
			}
			return withCode(ExitUsage, fmt.Errorf("%s: %w", name, err))
		}
		if len(reverting.steps) == 0 {
			fmt.Fprintf(env.Out, "run %s changed nothing, so there is nothing to undo\n", reverting.id)
			if parkedRunID(cmd.Context(), dir) == reverting.id {
				fmt.Fprintf(env.Out, "it is parked, and stays parked: --abandon ends it\n")
			}
			return nil
		}
		fmt.Fprintf(env.Out, "undoing run %s\n", reverting.id)
		if reverting.unfinished && !dryRun && stateRunID(cmd.Context(), dir) == reverting.id && parkedRunID(cmd.Context(), dir) != reverting.id {
			fmt.Fprintf(env.Prompt, "note: run %s didn't finish, and this revert replaces its state, so it can't be resumed afterwards\n", short(reverting.id))
		}
		steps = reverting.steps
		if len(reverting.failed) > 0 {
			fmt.Fprintf(env.Prompt, "note: %s failed in that run and may have changed something; a revert doesn't undo a step whose apply failed: check it by hand\n", strings.Join(reverting.failed, ", "))
		}
	}
	var targetName string
	if tgt != nil {
		targetName = tgt.name
		name += " on target " + tgt.name
		fmt.Fprintf(env.Out, "on target %s\n", printable.Line(tgt.name))
		if tgt.Confirm {
			// The person sees what they approve: the target's
			// values, with references as references, and the plan.
			summary := "Run against target " + tgt.name
			if reverting != nil {
				summary = "Undo run " + reverting.id + " against target " + tgt.name
			}
			if values := tgt.String(); values != "" {
				summary += ": " + values
			}
			steps = append([]engine.Step{&engine.Gate{StepName: "target " + tgt.name, Summary: summary, Plan: true}}, steps...)
		}
	}
	revertID := ""
	if reverting != nil {
		revertID = reverting.id
	}
	opts := engine.Options{Params: values, Target: targetName, Version: act.Version, Reverts: revertID, Dir: dir}
	if o.apply != nil {
		// Before anything is changed: the steps are the plan's, and what it
		// found done still is.
		if err := preflight(cmd, o.apply, steps, opts); err != nil {
			return err
		}
	}
	if o.apply != nil && !resume {
		// A copy of the plan has no mark of the first apply, but the history
		// has, whichever machine it was applied from.
		if run, by, err := planRun(cmd.Context(), dir.Audit(), o.apply.id()); err != nil {
			return withCode(ExitFailed, err)
		} else if run != "" {
			who := ""
			if by != "" {
				who = " (" + printable.Line(by) + ")"
			}
			return refused("plan %s was applied already, by run %s%s; make a new plan", o.apply.id(), run, who)
		}
	}
	if o.apply != nil && resume {
		if id := stateRunID(cmd.Context(), dir); id == "" || id != o.apply.Started.RunID {
			return refused("the last run of %s against this target isn't plan %s's own, so --resume can't continue it", strings.Join(path, " "), o.apply.id())
		}
	}
	if resume {
		// Say so before the run makes its directory, so a mistyped value
		// doesn't leave an empty one behind.
		if _, err := dir.LoadState(cmd.Context()); errors.Is(err, store.ErrNotExist) {
			return withCode(ExitUsage, fmt.Errorf("no previous run to resume for %s; run without --resume%s", name,
				otherValuesHint(cmd.Context(), g, path, tgt, values, envSources(act.Params, tgt, flagValues))))
		}
	}
	// A revert's steps can't be rebuilt by the person who would confirm one, so a
	// manual undo step is asked of the person who runs the revert.
	var handoffs map[string]engine.Handoff
	if reverting == nil {
		note := ""
		if !g.sharedState() {
			note = localStateNote
		}
		miss, warn := g.confirmMisses(tgt, strings.Join(path, " "), steps)
		if len(miss) > 0 {
			return withCode(ExitUsage, errors.New(printable.Line(miss[0])))
		}
		for _, w := range warn {
			fmt.Fprintf(env.Prompt, "warning: %s\n", printable.Line(w))
			runNote = strings.TrimSpace(runNote + "; " + printable.Line(w))
			runNote = strings.TrimPrefix(runNote, "; ")
		}
		handoffs = handoffsFor(g.tool, tgt, strings.Join(path, " "), steps, whoAmI(), note)
	}
	// A run of an action the target lists, with no plan to carry out, is a standard change.
	standard := !dryRun && o.apply == nil && standardChange(tgt, path, act)
	r := &engine.Runner{Steps: steps, Options: engine.Options{
		Note: runNote,
		ParkEnded: func(done engine.Abandoned) {
			// The revert of a parked run has begun to replace it: the run's own
			// lines say who ended the park, and that it was by the revert.
			if err := recordParkEnd(cmd.Context(), dir, tgt, values, reason, change, "--revert", done); err != nil {
				fmt.Fprintf(env.Prompt, "warning: %v\n", err)
			}
			fmt.Fprintf(env.Prompt, "note: run %s was parked, and this revert has ended the park\n", short(done.RunID))
		},
		RevokeCredential: revokeCredential,
		Handoffs:         handoffs,
		Clock:            now,
		ConfirmWait:      o.confirmWait,
		ConfirmPoll:      confirmPoll,
		Dir:              dir,
		Resume:           resume,
		ResumeParked:     o.resumeParked,
		Params:           values,
		Target:           targetName,
		Version:          act.Version,
		AllowChanged:     allowChanged,
		Reason:           reason,
		Change:           change,
		Standard:         standard,
		RecoveryTime:     recoveryTime(tgt, path, dryRun || revertID != ""),
		OutsideWindow:    outside,
		Reverts:          revertID,
		Fleet:            o.fleet,
		FleetTargets:     o.fleetTargets,
	}}
	if o.apply != nil {
		a := o.apply
		r.NoChange = a.noChange()
		r.Plan = &engine.PlanRef{ID: a.id(), PlannedBy: a.PlannedBy, PlannedAt: a.PlannedAt, ApprovedBy: a.Approved.By, ApprovedAt: a.Approved.At}
	}
	ctx, stop := cancelOnSignal(cmd.Context())
	defer stop()
	if !dryRun {
		// The actions this one is made of are locked as a run of each alone would
		// lock them, so that none is run on this target while this run changes it.
		held, usesCtx, cancelUses, err := lockUses(ctx, st, tgt, act, strings.Join(path, " "), steps)
		defer cancelUses(nil)
		if err != nil {
			return withCode(runCode(ctx, err), err)
		}
		defer held.Close()
		ctx = usesCtx
	}
	wh := newWebhook(g.tool, strings.Join(path, " "), tgt, values, reason, change, revertID, resume, outside, standard, env.Prompt)
	if wh != nil && !dryRun {
		// Only a run that starts, holding its lock, is told of: a
		// run that finds another one running sends nothing. A
		// signal stops the start message at once, as it stops the
		// run.
		r.Started = func() { wh.start(ctx) }
		r.Awaiting = func(step, who, command string) { wh.awaiting(ctx, step, who, command) }
		defer func() { wh.end(cmd.Context(), err) }()
	}
	err = r.Run(ctx, env)
	if o.stopped != nil && ctx.Err() != nil {
		o.stopped(context.Cause(ctx))
	}
	if err != nil && o.undoOnFailure && forwardID != "" && ctx.Err() == nil && !errors.Is(err, engine.ErrLockLost) {
		// Only a step that failed: a run that couldn't ask, or that the person
		// refused, stopped for another reason. A run that lost its lock undoes
		// nothing: another run may hold the target now.
		if se, ok := errors.AsType[*engine.StepError](err); ok && se.Phase != "ask" {
			// The run's own end goes out before the undo, which is a run with
			// its own messages.
			wh.end(cmd.Context(), withCode(runCode(ctx, err), err))
			wh = nil
			err = undoFailedRun(ctx, env, steps, forwardID, r.Options, err, func() *webhook {
				return newWebhook(g.tool, strings.Join(path, " "), tgt, values, reason, change, forwardID, false, outside, standard, env.Prompt)
			})
		}
	}
	if err == nil && reverting != nil {
		// What the run changed and the process can't change back is said, and
		// a revert that left something behind isn't a success.
		if left := notUndone(planEvents); len(left) > 0 {
			msg := fmt.Sprintf("%s changed by run %s can't be undone: no undo is declared for %s", plural(len(left), "step"), reverting.id, strings.Join(left, ", "))
			if dryRun {
				fmt.Fprintf(env.Prompt, "note: %s\n", msg)
			} else {
				err = errors.New(msg)
			}
		}
	}
	if err == nil && o.plan != "" {
		saved := planFromEvents(strings.Join(path, " "), revertID, tgt, values, reason, change, planEvents, now().UTC().Truncate(time.Second))
		if err := saved.write(o.plan, false); err != nil {
			return err
		}
		fmt.Fprintf(env.Out, "saved plan %s to %s, good until %s; someone other than %s approves it with: %s plan approve %s\n",
			saved.id(), printable.Line(o.plan), utc(saved.Expires), printable.Line(saved.PlannedBy), g.tool, shellQuote(o.plan))
		return nil
	}
	if o.apply != nil {
		runID := ""
		for _, e := range planEvents {
			if e.Event == "start" {
				runID = e.RunID
			}
		}
		p := o.apply
		switch {
		case runID == "":
			// It never started: nothing to note.
		case err == nil:
			p.Applied = &planApplied{By: operator(), At: now().UTC().Truncate(time.Second), RunID: runID}
			p.Applied.Sum = p.Applied.sum(p.Approved.Sum)
			if werr := p.write(o.planPath, true); werr != nil {
				fmt.Fprintf(env.Prompt, "warning: the plan ran, but %s couldn't be marked applied: %v\n", o.planPath, werr)
			}
		}
	}
	if err == nil && exitCode && env.WouldChange > 0 {
		// Not an error: the plan above says what would change.
		cmd.SilenceErrors = true
		fmt.Fprintf(cmd.ErrOrStderr(), "%s would change something\n", plural(env.WouldChange, "step"))
		return withCode(ExitWouldChange, errWouldChange)
	}
	code := runCode(ctx, err)
	switch {
	case errors.Is(err, engine.ErrNoPreviousRun):
		err = fmt.Errorf("no previous run to resume for %s; run without --resume", name)
	case errors.Is(err, engine.ErrChanged):
		changed, _ := errors.AsType[*engine.ChangedError](err)
		err = fmt.Errorf("the steps of %s changed since its last run started (fingerprint %s, now %s); run without --resume to start over, or add --allow-changed to continue anyway",
			name, changed.Started, changed.Now)
	case errors.Is(err, engine.ErrLocked):
		err = fmt.Errorf("another run of %s is in progress; try again when it finishes", name)
	case errors.Is(err, engine.ErrAbandoned):
		err = fmt.Errorf("the parked run of %s was abandoned, so there is nothing to resume; run without --resume to start over", name)
	case errors.Is(err, engine.ErrParked):
		parked, _ := errors.AsType[*engine.ParkedError](err)
		err = &parkedError{msg: parkedMessage(name, parked), p: parked}
	}
	return withCode(code, err)
}

func actionCmd(g *globals, path []string, act Action) *cobra.Command {
	var dryRun, resume, yes, allowChanged, nonInteractive, exitCode, outsideWindow bool
	var output, reason, change, planFile, revertRun string
	var undoOnFailure, unlock, abandon bool
	var confirmWait time.Duration
	var fleet fleetOpts
	flagValues := make(map[string]*paramValue, len(act.Params))
	cmd := &cobra.Command{
		Use:     act.Name,
		Short:   printable.Line(act.Short),
		Example: printable.Text(examples(g.tool+" "+strings.Join(path, " "), act.Examples, "  ")),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("revert") && strings.TrimSpace(revertRun) == "" {
				return withCode(ExitUsage, errors.New("--revert needs the ID of a run, from runs"))
			}
			o := &runOpts{
				dryRun: dryRun, resume: resume, yes: yes, allowChanged: allowChanged, nonInteractive: nonInteractive,
				exitCode: exitCode, outsideWindow: outsideWindow, output: output, reason: reason, change: change, flagValues: flagValues, plan: planFile, revert: revertRun, undoOnFailure: undoOnFailure, unlock: unlock, abandon: abandon,
				confirmWait: confirmWait,
			}
			fleet.concurrencyGiven = cmd.Flags().Changed("concurrency")
			fleet.canaryGiven, fleet.maxFailuresGiven, fleet.fleetGiven = cmd.Flags().Changed("canary"), cmd.Flags().Changed("max-failures"), cmd.Flags().Changed("fleet")
			if cmd.Flags().Changed("targets") {
				return runFleet(cmd, g, path, act, o, fleet)
			}
			for _, no := range []struct {
				given bool
				text  string
			}{
				{fleet.concurrencyGiven, "--concurrency is for --targets: it says how many targets run at once"},
				{fleet.canaryGiven, "--canary is for --targets: it names the targets that run first"},
				{fleet.maxFailuresGiven, "--max-failures is for --targets: it stops starting targets when too many failed"},
				{fleet.fleetGiven, "--fleet is for --resume with --targets: it names the fleet run to continue"},
			} {
				if no.given {
					return withCode(ExitUsage, errors.New(no.text))
				}
			}
			return runAction(cmd, g, path, act, o)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&dryRun, "dry-run", false, "run each step's Check only and print the plan; change nothing")
	f.BoolVar(&dryRun, "explain", false, "same as --dry-run")
	f.BoolVar(&resume, "resume", false, "continue the last run of this action, skipping steps it completed")
	f.BoolVar(&allowChanged, "allow-changed", false, "with --resume: continue even though the action's steps changed since the run started")
	f.BoolVar(&yes, "yes", false, "pass confirmation gates without asking; manual steps still need a person")
	f.BoolVar(&nonInteractive, "non-interactive", false, "never ask: a manual step or gate that needs an answer fails (exit code 3); the default when stdin is not a terminal")
	f.StringVar(&output, "output", "text", "text, or json for one JSON event per line on stdout")
	f.BoolVar(&exitCode, "exit-code", false, "with --dry-run: exit with code 5 when a step would change something, 0 when none would")
	f.BoolVar(&outsideWindow, "outside-window", false, "run although the target's maintenance window is closed; needs --reason, and the audit log, runs and the target's webhook record it")
	f.StringVar(&planFile, "plan", "", "do a dry run and save what would happen to this `file`, as a plan for someone else to approve and apply")
	f.StringVar(&revertRun, "revert", "", "undo what this run changed, in reverse order: `RUN` is an ID from `runs`, or the start of one; give the target and the values the run had. With --dry-run it shows what would be undone"+
		"; with --resume it continues that revert; with --plan it saves the revert as a plan")
	f.BoolVar(&undoOnFailure, "undo-on-failure", false, "when a step fails, undo the steps this run changed, in reverse order, with the undo each step declares, as --revert does; off by default, since a half-done change is often better fixed forward with --resume")
	f.BoolVar(&unlock, "unlock", false, "break the lock held on this action and target, for a run that crashed or a machine that is gone, in a store that is shared; starts no run, needs --reason, and the history records who broke whose lock")
	f.BoolVar(&abandon, "abandon", false, "end the parked run of this action and target: it can't be resumed, and a new run may start; starts no run, needs --reason, and the history records who ended it")
	f.StringVar(&fleet.targets, "targets", "", "run the action on each of these targets, one run apiece: names and patterns separated by commas, such as web-1,web-2 or 'web-*'; a summary says how each ended")
	f.StringVar(&fleet.canary, "canary", "", "with --targets: run these targets first, and the rest only if all of them succeeded: a number (the first N in name order) or names and patterns from the selection, such as web-1,web-2")
	f.StringVar(&fleet.maxFailures, "max-failures", "", "with --targets: stop starting targets once more than this many failed (0: the first failure stops it): a number, or a percentage of the targets, such as 10% (rounded down); running targets finish")
	f.StringVar(&fleet.fleetID, "fleet", "", "with --targets and --resume: the fleet run to continue, by ID or the start of one, from its summary or 'runs --fleet': failed and interrupted targets resume their runs, targets that didn't start start, targets that succeeded are left alone")
	f.IntVar(&fleet.concurrency, "concurrency", 1, "with --targets: how many targets run at once (1: one after another, and a person can be asked)")
	spanVar(f, &confirmWait, "confirm-wait", 15*time.Minute, "how long to wait for a step that the target's rules hand to another person (rules.confirm): they confirm it with runs confirm; when none does in time the run stops, exit code 3, and --resume goes on; 0 stops at once")
	f.StringVar(&reason, "reason", "", `why you run it, such as "CHG-1234 rotate the keys"; the audit log, runs and the target's webhook record it`)
	f.StringVar(&change, "change", "", `the ID of the change ticket the run is made under, such as CHG-1234: one line; the audit log, runs, the change record and the target's webhook record it apart from the reason, and a target with require_change needs it`)
	for _, p := range act.Params {
		usage := p.Usage
		if len(p.Choices) > 0 {
			usage += " (one of " + strings.Join(p.Choices, ", ") + ")"
		}
		if p.Required {
			usage += " (required)"
		}
		if p.Env != "" {
			usage += " (when the flag is left out: $" + p.Env + " if it is set"
			if p.Default != "" {
				usage += ", else " + p.Default
			}
			usage += ")"
		}
		flagValues[p.Name] = &paramValue{p: p, value: p.Default}
		// The author's text, with the choices and the default in it: an invisible character shows as an escape.
		f.Var(flagValues[p.Name], p.Name, printable.Text(usage))
		if len(p.Choices) > 0 {
			// pflag writes "(default ...)" from DefValue, quoted only when the type is "string": with choices
			// the type is the choices, so the default would print as it is. It is for display only.
			f.Lookup(p.Name).DefValue = printable.Line(p.Default)
		}
		if p.Type == Bool {
			f.Lookup(p.Name).NoOptDefVal = "true" // --name alone turns it on
		}
	}
	return cmd
}

// checkAction panics on a registration that can't work.
func checkAction(name string, act Action) {
	switch {
	case act.Build != nil && act.Steps != nil:
		panic(fmt.Sprintf("cli: %s: set Steps or Build, not both", name))
	case act.Build == nil && len(act.Params) > 0:
		panic(fmt.Sprintf("cli: %s: Params need Build", name))
	}
	checkIgnores(name, act.LintIgnore)
	params := names(name, sharedFlags...)
	for _, p := range act.Params {
		params.add(p.Name)
		checkParam(name, p)
	}
	for _, ex := range act.Examples {
		if strings.ContainsAny(ex.Args+ex.Text, "\r\n") {
			panic(fmt.Sprintf("cli: %s: example %q: Args and Text are one line each", name, ex.Args))
		}
		for f := range strings.FieldsSeq(ex.Args) {
			flag, ok := strings.CutPrefix(f, "--")
			if flag, _, _ = strings.Cut(flag, "="); ok && !params.seen[flag] {
				panic(fmt.Sprintf("cli: %s: example %q: no flag --%s", name, ex.Args, flag))
			}
		}
	}
}

// examples writes an action's examples as shell lines, each command after a
// comment saying what it does, every line after indent; "" for none.
func examples(command string, exs []Example, indent string) string {
	var lines []string
	for i, ex := range exs {
		if i > 0 {
			lines = append(lines, "")
		}
		if ex.Text != "" {
			lines = append(lines, indent+"# "+ex.Text)
		}
		lines = append(lines, indent+strings.TrimSpace(command+" "+ex.Args))
	}
	return strings.Join(lines, "\n")
}

// sharedFlags are the flags every action takes, which a parameter can't be
// named.
var sharedFlags = []string{"dry-run", "explain", "resume", "yes", "allow-changed", "non-interactive", "output", "exit-code", "reason", "change", "outside-window", "confirm-wait", "plan", "revert", "undo-on-failure", "unlock", "abandon", "targets", "concurrency", "canary", "max-failures", "fleet", "state-dir", "config", "target", "help"}

// ReservedFlagNames are the names an action's parameter can't have, since they are the flags
// every action takes: a tool that makes parameters from something else, such as the variables
// of a script, uses them to choose another name. The list is a copy.
func ReservedFlagNames() []string { return slices.Clone(sharedFlags) }

// maxReason bounds --reason: a line, such as a ticket and a few words.
const maxReason = 500

// oneLine reports whether s is valid UTF-8 with no control or format
// characters and no line or paragraph separators. A reason goes to the
// audit log, terminals and chat services: a format character such as
// U+202E would show the rest of the line reversed, and U+2028 breaks the
// line where it is shown.
func oneLine(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// String formats the values as sorted name=value pairs, quoting values that
// are empty or contain spaces, quotes or '='.
func (v Values) String() string {
	var b strings.Builder
	for i, k := range slices.Sorted(maps.Keys(v)) {
		if i > 0 {
			b.WriteByte(' ')
		}
		val := v[k]
		if val == "" || strings.ContainsAny(val, " \t\n\"'=") {
			val = strconv.Quote(val)
		}
		b.WriteString(k + "=" + val)
	}
	return b.String()
}

// key names the state directory for one set of values: a hash, since values
// can hold any characters and be of any length.
func (v Values) key() string {
	h := sha256.New()
	for _, k := range slices.Sorted(maps.Keys(v)) {
		// Command-line values can't contain NUL, so this is unambiguous.
		h.Write([]byte(k + "\x00" + v[k] + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func configCmd(g *globals, sys System) *cobra.Command {
	cfg := group("config", "Inspect "+sys.Name+" configuration")
	cfg.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "Print the non-secret configuration and the targets",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			for _, k := range slices.Sorted(maps.Keys(sys.Config)) {
				fmt.Fprintf(out, "%s=%s\n", printable.Line(k), printable.Line(sys.Config[k]))
			}
			c, err := loadConfig(g)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			if c.missing {
				return nil
			}
			// The inventories' targets are listed with the file's; when one fails the
			// file's are shown and the failure said after them.
			inventoryErr := c.resolve(cmd.Context())
			// Secrets are references, so the whole target can be shown.
			fmt.Fprintf(out, "targets from %s:\n", printable.Line(homeRelative(c.path)))
			for _, name := range slices.Sorted(maps.Keys(c.Targets)) {
				t := c.Targets[name]
				var notes []string
				if name == c.Default {
					notes = append(notes, "default")
				}
				if from := c.inventoryOf(name); from != "" {
					notes = append(notes, "from inventory "+from)
				}
				if t.Confirm {
					notes = append(notes, "asks before each run")
				}
				if t.RequireReason {
					notes = append(notes, "needs --reason")
				}
				if t.RequireChange {
					notes = append(notes, "needs --change")
				}
				if t.Webhook != "" {
					notes = append(notes, "webhook from "+t.Webhook)
				}
				if len(t.Windows) > 0 {
					notes = append(notes, "runs only in: "+t.windowList())
				}
				if t.Rules != nil {
					notes = append(notes, "has rules on who may change things")
				}
				label := name
				if len(notes) > 0 {
					label += " (" + strings.Join(notes, ", ") + ")"
				}
				if values := t.String(); values != "" {
					label += ": " + values
				}
				fmt.Fprintf(out, "  %s\n", printable.Line(label))
				for _, line := range t.Rules.show() {
					fmt.Fprintf(out, "    rule, %s\n", printable.Line(line))
				}
				for _, w := range t.allWarnings() {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: target %s: %s\n", name, printable.Line(w))
				}
			}
			if inventoryErr != nil {
				return withCode(ExitUsage, inventoryErr)
			}
			return nil
		},
	})
	return cfg
}

// group is a command that only holds subcommands. Cobra prints help and exits
// 0 for an unknown subcommand below the root; a typo must fail instead.
func group(use, short string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		},
	}
}

// orSaid is short, or what to say in --help when nobody wrote one: a listing with a blank
// reads as broken (a generated tool starts with no descriptions).
func orSaid(short, fallback string) string {
	if strings.TrimSpace(short) == "" {
		return fallback
	}
	return short
}

func defaultStateDir(tool, flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, tool), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find state dir (set --state-dir): %w", err)
	}
	return filepath.Join(home, ".local", "state", tool), nil
}

// nameSet rejects empty and duplicate names within one command level.
type nameSet struct {
	parent string
	seen   map[string]bool
}

func names(parent string, reserved ...string) nameSet {
	s := nameSet{parent: parent, seen: map[string]bool{}}
	for _, r := range reserved {
		s.seen[r] = true
	}
	return s
}

func (s nameSet) add(name string) {
	if name == "" {
		panic(fmt.Sprintf("cli: %s: empty command name", s.parent))
	}
	if s.seen[name] {
		panic(fmt.Sprintf("cli: %s: duplicate or reserved command name %q", s.parent, name))
	}
	s.seen[name] = true
}
