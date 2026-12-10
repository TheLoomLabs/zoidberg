package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/internal/limit"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// An inventory is a command the team owns whose output lists targets, so a
// fleet of forty hosts doesn't have to be written out in the targets file:
//
//	"inventories": {"hosts": {
//	  "command": ["./hosts.sh", "--env", "prod"],
//	  "timeout": "30s",
//	  "defaults": {"confirm": true, "rules": {...}, "settings": {"port": "22"}}
//	}}
//
// and the command prints {"targets": {"web-1": {"settings": {"host": "10.0.0.1"},
// "secrets": {"token": "env:WEB_1_TOKEN"}}}}. What the output may say is only
// where a run goes: settings and secret references. Everything about who may
// run what, and when, comes from the file's defaults for the inventory's
// targets (rules, confirm, require_reason, require_plan, windows, webhook), so
// nothing an inventory prints can loosen it.

// inventorySpec is one inventory in the targets file.
type inventorySpec struct {
	// Command is an argv list, run with no shell; Shell is a string run by
	// `sh -c`, for a pipeline. One of the two.
	Command []string `json:"command"`
	Shell   string   `json:"shell"`
	// OutputSettings are the settings the output may set, such as ["host",
	// "port"]: any other key in it is refused, so what the list comes from
	// can't set a parameter such as force or skip_backup for its hosts. Required.
	OutputSettings []string `json:"output_settings"`
	// Timeout is how long the command may take, a duration such as "30s": 30
	// seconds when left out, at most ten minutes.
	Timeout string `json:"timeout"`
	// Defaults are the fields every target of the inventory starts from, which
	// the output's settings and secrets add to.
	Defaults *target `json:"defaults"`
	timeout  time.Duration
}

const (
	inventoryTimeout    = 30 * time.Second
	inventoryMaxTimeout = 10 * time.Minute
	inventoryMaxTargets = 10000
	inventoryMaxKeys    = 50
	inventoryMaxValue   = 4 << 10
	inventoryMaxName    = 100
	inventoryStderr     = 2 << 10 // the end of stderr shown when the command fails
	inventoryProblems   = 5       // problems shown with the output's
)

// checkInventories checks what the file says of its inventories, without
// running them.
func (c *config) checkInventories(params map[string]bool, actions map[string][]Param) error {
	for _, name := range slices.Sorted(maps.Keys(c.Inventories)) {
		inv := c.Inventories[name]
		switch {
		case !targetName.MatchString(name):
			return fmt.Errorf("inventory %q: use lowercase letters, digits and '-', starting with a letter or digit", name)
		case inv == nil:
			return fmt.Errorf("inventory %s is null", name)
		case (len(inv.Command) == 0) == (inv.Shell == ""):
			return fmt.Errorf("inventory %s: give command (a list, run with no shell) or shell (a string run by sh -c), one of them", name)
		case len(inv.Command) > 0 && inv.Command[0] == "":
			return fmt.Errorf("inventory %s: command is empty", name)
		}
		if inv.OutputSettings == nil {
			return fmt.Errorf("inventory %s: output_settings is required: name the settings its output may set, such as [\"host\", \"port\"], or [] when it gives only names; any other key in the output is refused", name)
		}
		for _, k := range inv.OutputSettings {
			if !params[k] {
				return fmt.Errorf("inventory %s: output_settings: %s", name, strings.TrimPrefix(unknownKey("", k, params).Error(), "target : "))
			}
		}
		inv.timeout = inventoryTimeout
		if inv.Timeout != "" {
			d, err := parseSpan(inv.Timeout)
			if err != nil || d < time.Second || d > inventoryMaxTimeout {
				return fmt.Errorf("inventory %s: timeout %q is not a time between a second and 10 minutes, such as \"30s\"", name, inv.Timeout)
			}
			inv.timeout = d
		}
		if inv.Defaults == nil {
			inv.Defaults = &target{}
		}
		if err := checkTarget("the defaults of inventory "+name, inv.Defaults, params, actions); err != nil {
			return err
		}
		inv.Defaults.name = ""
	}
	return nil
}

// inventoryNote is " or its inventories" when the file has some.
func (c *config) inventoryNote() string {
	if len(c.Inventories) == 0 {
		return ""
	}
	return " or its inventories"
}

// inventoryOf is the inventory a target came from, or "".
func (c *config) inventoryOf(name string) string {
	if c.inv == nil {
		return ""
	}
	return c.inv.origin[name]
}

// inventoryRun is what running the inventories gave, once.
type inventoryRun struct {
	done   bool
	err    error
	origin map[string]string // inventory name, by target that came from one
}

// lookup returns the target called name, running the inventories if the file
// has none by that name, or nil when there is none.
func (c *config) lookup(ctx context.Context, name string) (*target, error) {
	if t := c.Targets[name]; t != nil {
		return t, nil
	}
	if err := c.resolve(ctx); err != nil {
		return nil, err
	}
	return c.Targets[name], nil
}

// resolve runs the inventories, once, and adds their targets to the file's. A
// failure is kept and returned each time, so a command that failed isn't run
// again by the same invocation.
func (c *config) resolve(ctx context.Context) error {
	if len(c.Inventories) == 0 {
		return nil
	}
	c.invMu.Lock()
	defer c.invMu.Unlock()
	if c.inv != nil && c.inv.done {
		return c.inv.err
	}
	c.inv = &inventoryRun{done: true, origin: map[string]string{}}
	// A signal stops the command and what it started, as a timeout does, and
	// the tool ends with the signal's exit code.
	sctx, stop := cancelOnSignal(ctx)
	defer stop()
	c.inv.err = c.runInventories(sctx)
	if c.inv.err != nil && sctx.Err() != nil {
		c.inv.err = &stoppedError{errors.New("stopped while running an inventory command"), runCode(sctx, c.inv.err)}
	}
	return c.inv.err
}

// runInventories runs each inventory, in name order, checks what each printed
// and adds its targets to the file's. Nothing is added if anything is wrong.
func (c *config) runInventories(ctx context.Context) error {
	added := map[string]*target{}
	for _, name := range slices.Sorted(maps.Keys(c.Inventories)) {
		spec := c.Inventories[name]
		data, err := c.runInventory(ctx, name, spec)
		if err != nil {
			return err
		}
		targets, err := parseInventory(name, spec, data, c.params)
		if err != nil {
			return err
		}
		for _, n := range slices.Sorted(maps.Keys(targets)) {
			switch {
			case c.Targets[n] != nil:
				return fmt.Errorf("inventory %s: target %s is also in the targets file: a name has one source, so rename or remove one of them", name, n)
			case added[n] != nil:
				return fmt.Errorf("inventory %s: target %s is also in inventory %s: a name has one source, so rename or remove one of them", name, n, c.inv.origin[n])
			}
			added[n] = targets[n]
			c.inv.origin[n] = name
		}
	}
	if c.Targets == nil {
		c.Targets = map[string]*target{} // a file that is only inventories
	}
	maps.Copy(c.Targets, added)
	return nil
}

// runInventory runs the command and returns what it printed.
func (c *config) runInventory(ctx context.Context, name string, spec *inventorySpec) ([]byte, error) {
	argv := spec.Command
	if spec.Shell != "" {
		argv = []string{"sh", "-c", spec.Shell}
	}
	runCtx, cancel := context.WithTimeout(ctx, spec.timeout)
	defer cancel()
	stdout, stderr, err := shell.Exec{Dir: filepath.Dir(c.path)}.RunEnv(runCtx, nil, argv[0], argv[1:]...)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil && errors.Is(err, context.DeadlineExceeded):
		return nil, fmt.Errorf("inventory %s: its command didn't finish within %v, and was stopped", name, spec.timeout)
	case err != nil:
		msg := fmt.Sprintf("inventory %s: its command failed", name)
		if ee, ok := errors.AsType[*shell.ExitError](err); ok {
			if ee.Signal == "killed" {
				msg += ": it was killed"
			} else if ee.Signal != "" {
				msg += ": it was stopped by signal " + ee.Signal
			} else {
				msg += fmt.Sprintf(": exit status %d", ee.Code)
			}
		} else {
			msg += ": " + printable.Line(err.Error())
		}
		if tail := stderrTail(stderr); tail != "" {
			msg += "\nits error output ends:\n" + tail
		}
		return nil, errors.New(msg)
	case len(stdout) >= limit.Max:
		return nil, fmt.Errorf("inventory %s: its output is 1 MiB or more, which is too much for a list of targets", name)
	}
	return stdout, nil
}

// stderrTail is the end of a command's error output, made printable and
// indented, for the error of a command that failed.
func stderrTail(b []byte) string {
	if len(b) > inventoryStderr {
		b = b[len(b)-inventoryStderr:]
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	text := strings.TrimSpace(printable.Text(string(b)))
	if text == "" {
		return ""
	}
	return "  " + strings.ReplaceAll(text, "\n", "\n  ")
}

// fileOnly are the fields of a target that only the targets file sets, for the
// targets of an inventory as defaults: what a run is allowed, and when.
var fileOnly = []string{"confirm", "require_reason", "require_change", "change_pattern", "require_plan", "standard", "recovery_time", "plan_expires_after", "windows", "rules", "webhook"}

// parseInventory checks what the inventory printed and returns its targets,
// each the inventory's defaults with the target's settings over them. No message
// shows a setting's value.
func parseInventory(name string, spec *inventorySpec, data []byte, params map[string]bool) (map[string]*target, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, fmt.Errorf(`inventory %s: its command printed nothing; it should print {"targets": {"web-1": {"settings": {"host": "..."}}}}`, name)
	}
	// Decoded in steps, as members, so that what isn't allowed is named and
	// nothing the output holds is quoted.
	var top map[string]jsontext.Value
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("inventory %s: its output isn't what it should be (%s)", name, jsonProblem(err))
	}
	for _, k := range slices.Sorted(maps.Keys(top)) {
		if k != "targets" {
			return nil, fmt.Errorf(`inventory %s: its output has %q, and should have only "targets"`, name, printable.Line(shorten(k, 40)))
		}
	}
	var listed map[string]jsontext.Value
	if err := json.Unmarshal(top["targets"], &listed); err != nil {
		return nil, fmt.Errorf("inventory %s: its targets aren't what they should be (%s)", name, jsonProblem(err))
	}
	if len(listed) > inventoryMaxTargets {
		return nil, fmt.Errorf("inventory %s: it lists %d targets, more than the %d a fleet takes", name, len(listed), inventoryMaxTargets)
	}
	var problems []string
	add := func(format string, args ...any) {
		if len(problems) < inventoryProblems {
			problems = append(problems, fmt.Sprintf(format, args...))
		}
	}
	targets := make(map[string]*target, len(listed))
	for _, n := range slices.Sorted(maps.Keys(listed)) {
		if !targetName.MatchString(n) || len(n) > inventoryMaxName {
			add("target %q: use lowercase letters, digits and '-', starting with a letter or digit, at most %d bytes", printable.Line(shorten(n, 40)), inventoryMaxName)
			continue
		}
		var members map[string]jsontext.Value
		if err := json.Unmarshal(listed[n], &members); err != nil || members == nil {
			if err == nil {
				add("target %s is null", n)
			} else {
				add("target %s isn't an object (%s)", n, jsonProblem(err))
			}
			continue
		}
		var settings map[string]string
		known := true
		for _, k := range slices.Sorted(maps.Keys(members)) {
			switch {
			case k == "settings":
				if err := json.Unmarshal(members[k], &settings); err != nil {
					add("target %s: settings aren't strings by name (%s)", n, jsonProblem(err))
					known = false
				}
			case k == "secrets":
				add("target %s: secrets can't come from an inventory: give the inventory's defaults a secrets reference with {target} where the target's name goes", n)
				known = false
			case slices.Contains(fileOnly, k):
				add("target %s: %s can't come from an inventory: it is the targets file's, set in the inventory's defaults", n, printable.Line(shorten(k, 40)))
				known = false
			default:
				add("target %s: unknown member %q", n, printable.Line(shorten(k, 40)))
				known = false
			}
		}
		if !known {
			continue
		}
		if len(settings) > inventoryMaxKeys {
			add("target %s: more than %d settings", n, inventoryMaxKeys)
			continue
		}
		t := &inventoryTarget{Settings: settings}
		bad := false
		for _, k := range slices.Sorted(maps.Keys(settings)) {
			if !slices.Contains(spec.OutputSettings, k) {
				add("target %s: setting %s isn't one this inventory may set (output_settings: %s)", n, printable.Line(shorten(k, 40)), cmp.Or(strings.Join(spec.OutputSettings, ", "), "none"))
				bad = true
			}
		}
		for _, k := range slices.Sorted(maps.Keys(t.Settings)) {
			v := t.Settings[k]
			if len(v) > inventoryMaxValue || !utf8.ValidString(v) || v != printable.Line(v) {
				add("target %s: setting %s is too long, or holds a control character", n, printable.Line(shorten(k, 40)))
				bad = true
			}
		}
		if bad {
			continue
		}
		nt := *spec.Defaults
		nt.name = n
		nt.Settings = maps.Clone(spec.Defaults.Settings)
		if nt.Settings == nil {
			nt.Settings = map[string]string{}
		}
		maps.Copy(nt.Settings, t.Settings)
		if len(spec.Defaults.Secrets) > 0 {
			nt.Secrets = make(map[string]string, len(spec.Defaults.Secrets))
			for k, ref := range spec.Defaults.Secrets {
				nt.Secrets[k] = expandTarget(ref, n)
			}
		}
		if err := checkValues(n, &nt, params); err != nil {
			add("%s", err)
			continue
		}
		targets[n] = &nt
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("inventory %s: %s", name, strings.Join(problems, "; "))
	}
	return targets, nil
}

// expandTarget puts the target's name in a secret reference of an inventory's
// defaults: {target} is the name, {TARGET} the name in capitals with '-' as '_',
// which an environment variable can have.
func expandTarget(ref, name string) string {
	ref = strings.ReplaceAll(ref, "{target}", name)
	return strings.ReplaceAll(ref, "{TARGET}", strings.ToUpper(strings.ReplaceAll(name, "-", "_")))
}

func shorten(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// jsonProblem says what is wrong with output that didn't decode, without
// quoting it: a value in it could be a secret.
func jsonProblem(err error) string {
	if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return fmt.Sprintf("not JSON, at byte %d", se.ByteOffset)
	}
	if se, ok := errors.AsType[*json.SemanticError](err); ok {
		where := ""
		if se.JSONPointer != "" {
			where = " at " + printable.Line(shorten(string(se.JSONPointer), 80))
		}
		return "the wrong kind of value" + where
	}
	return "not valid"
}

// inventoryTarget is what an inventory prints of a target: its settings.
type inventoryTarget struct{ Settings map[string]string }
