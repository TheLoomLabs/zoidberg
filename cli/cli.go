// Package cli builds a `<tool> {system} {resource} {action}` command tree
// from registered processes. A tool's own main calls New and executes the
// returned command:
//
//	func main() {
//		if err := cli.New("mytool", systems...).Execute(); err != nil {
//			os.Exit(1)
//		}
//	}
//
// While an action runs, the first SIGINT or SIGTERM cancels its context,
// which stops the running step and records it as failed. A second signal
// kills the tool, for a step that doesn't watch its context.
//
// Every action command takes:
//
//	--dry-run   run each step's Check only and print the plan (alias --explain)
//	--resume    continue the last run of this action after a failure
//	--yes       pass confirmation gates without asking
//	--allow-changed  with --resume: continue even though the action's steps changed
//
// Manual steps and gates ([engine.Manual], [engine.Gate]) read the
// operator's answer from stdin. When stdin is not a terminal they fail at
// once instead of waiting: pass --yes for gates, and give manual steps a
// Done check.
//
// State and the audit log live in <state-dir>/<system>/<resource>/<action>/
// as state.json and audit.jsonl. The root flag --state-dir overrides the
// default $XDG_STATE_HOME/<tool>, or ~/.local/state/<tool> when unset.
//
// An action with parameters (Action.Params and Build) gets one flag per
// parameter and keeps its state in a subdirectory per set of values, so runs
// with different values have separate state, locks and resume.
//
// Every system also gets a built-in `config show` that prints its Config.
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
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/engine"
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
}

// Param declares one action parameter, given as --<Name> <value>.
// Values come from the command line, so they show up in shell history and
// the audit log: don't use parameters for secrets.
type Param struct {
	Name  string
	Usage string
	// Required parameters must be given a non-empty value.
	Required bool
	Default  string
}

// Values maps each declared parameter name to its value.
type Values map[string]string

// New returns the root command for tool. It panics on an empty, duplicate
// or reserved name, since those are programming errors in the registration.
func New(tool string, systems ...System) *cobra.Command {
	root := &cobra.Command{
		Use:          tool,
		SilenceUsage: true,
	}
	stateDir := root.PersistentFlags().String("state-dir", "",
		"directory for run state and audit logs (default $XDG_STATE_HOME/"+tool+")")

	sysNames := names(tool, "help", "completion", "docs") // cobra adds help and completion
	root.AddCommand(docsCmd(tool, systems))
	for _, sys := range systems {
		sysNames.add(sys.Name)
		sysCmd := group(sys.Name, sys.Short)
		root.AddCommand(sysCmd)

		resNames := names(sys.Name, "config")
		sysCmd.AddCommand(configCmd(sys))
		for _, res := range sys.Resources {
			resNames.add(res.Name)
			resCmd := group(res.Name, res.Short)
			sysCmd.AddCommand(resCmd)

			actNames := names(sys.Name + " " + res.Name)
			for _, act := range res.Actions {
				actNames.add(act.Name)
				checkAction(sys.Name+" "+res.Name+" "+act.Name, act)
				resCmd.AddCommand(actionCmd(tool, stateDir, []string{sys.Name, res.Name, act.Name}, act))
			}
		}
	}
	return root
}

func actionCmd(tool string, stateDir *string, path []string, act Action) *cobra.Command {
	var dryRun, resume, yes, allowChanged bool
	flagValues := make(map[string]*string, len(act.Params))
	cmd := &cobra.Command{
		Use:   act.Name,
		Short: act.Short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name := strings.Join(path, " ")
			if allowChanged && !resume {
				return errors.New("--allow-changed only applies with --resume")
			}
			values := make(Values, len(act.Params))
			for _, p := range act.Params {
				values[p.Name] = *flagValues[p.Name]
				if p.Required && values[p.Name] == "" {
					return fmt.Errorf("%s needs --%s", name, p.Name)
				}
			}
			steps := act.Steps
			if act.Build != nil {
				var err error
				if steps, err = act.Build(maps.Clone(values)); err != nil {
					return err
				}
			}
			if len(values) > 0 {
				name += " (" + values.String() + ")"
				fmt.Fprintf(cmd.OutOrStdout(), "with %s\n", values)
			} else {
				values = nil // a fixed action: no params in the audit
			}

			base, err := defaultStateDir(tool, *stateDir)
			if err != nil {
				return err
			}
			dir := filepath.Join(append([]string{base}, path...)...)
			if len(values) > 0 {
				// Each set of values gets its own state, lock and audit log.
				dir = filepath.Join(dir, values.key())
			}
			statePath := filepath.Join(dir, "state.json")
			if _, err := os.Stat(statePath); resume && errors.Is(err, os.ErrNotExist) {
				// Say so before creating the directory, so a mistyped value
				// doesn't leave an empty one behind.
				return fmt.Errorf("no previous run to resume for %s; run without --resume", name)
			}
			if !dryRun {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return err
				}
			}
			r := &engine.Runner{Steps: steps, Options: engine.Options{
				StatePath:    statePath,
				AuditPath:    filepath.Join(dir, "audit.jsonl"),
				Resume:       resume,
				Params:       values,
				Version:      act.Version,
				AllowChanged: allowChanged,
			}}
			// The first signal cancels the run, so the failed step is recorded
			// in the audit log and state. stop then restores default handling,
			// so a second signal kills a step that ignores its context.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			context.AfterFunc(ctx, stop)
			err = r.Run(ctx, &engine.Env{
				Out: cmd.OutOrStdout(), Prompt: cmd.ErrOrStderr(), DryRun: dryRun,
				In: terminal(cmd.InOrStdin()), Yes: yes,
			})
			switch {
			case errors.Is(err, engine.ErrNoPreviousRun):
				return fmt.Errorf("no previous run to resume for %s; run without --resume", name)
			case errors.Is(err, engine.ErrChanged):
				changed, _ := errors.AsType[*engine.ChangedError](err)
				return fmt.Errorf("the steps of %s changed since its last run started (fingerprint %s, now %s); run without --resume to start over, or add --allow-changed to continue anyway",
					name, changed.Started, changed.Now)
			case errors.Is(err, engine.ErrLocked):
				return fmt.Errorf("another run of %s is in progress; try again when it finishes", name)
			}
			return err
		},
	}
	f := cmd.Flags()
	f.BoolVar(&dryRun, "dry-run", false, "run each step's Check only and print the plan; change nothing")
	f.BoolVar(&dryRun, "explain", false, "same as --dry-run")
	f.BoolVar(&resume, "resume", false, "continue the last run of this action, skipping steps it completed")
	f.BoolVar(&allowChanged, "allow-changed", false, "with --resume: continue even though the action's steps changed since the run started")
	f.BoolVar(&yes, "yes", false, "pass confirmation gates without asking; manual steps still need a person")
	for _, p := range act.Params {
		usage := p.Usage
		if p.Required {
			usage += " (required)"
		}
		flagValues[p.Name] = f.String(p.Name, p.Default, usage)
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
	params := names(name, "dry-run", "explain", "resume", "yes", "allow-changed", "state-dir", "help")
	for _, p := range act.Params {
		params.add(p.Name)
	}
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

func configCmd(sys System) *cobra.Command {
	cfg := group("config", "Inspect "+sys.Name+" configuration")
	cfg.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "Print the non-secret configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			for _, k := range slices.Sorted(maps.Keys(sys.Config)) {
				fmt.Fprintf(cmd.OutOrStdout(), "%s=%s\n", k, sys.Config[k])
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
