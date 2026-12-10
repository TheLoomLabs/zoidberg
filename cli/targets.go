package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/secret"
)

// config is a tool's targets file, JSON such as:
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
// A target's settings and secrets give values to the parameters of the
// same name; secrets hold references only, never the secrets themselves.
type config struct {
	path string
	// missing is true when there is no file at path.
	missing bool
	Default string             `json:"default"`
	Targets map[string]*target `json:"targets"`
	// State says where the tool keeps its state, locks and run history when
	// that isn't the state directory: one store by kind, such as
	// {"s3": {"bucket": "team-state", "prefix": "ops"}}. The tool must be
	// built with that kind of store.
	State map[string]jsontext.Value `json:"state"`
	// Inventories are commands whose output gives more targets: see inventory.go.
	Inventories map[string]*inventorySpec `json:"inventories"`
	inv         *inventoryRun
	invMu       sync.Mutex
	// params are the tool's parameter names, which an inventory's settings are
	// checked against when it is run.
	params map[string]bool
}

// target is one environment the tool's actions run against.
type target struct {
	name string
	// Production says the target is where it matters: `rot` reports a process
	// that has never succeeded on a production target. Nothing else reads it.
	Production bool `json:"production"`
	// Confirm makes every run against the target ask first, as a gate does.
	Confirm  bool              `json:"confirm"`
	Settings map[string]string `json:"settings"`
	Secrets  map[string]string `json:"secrets"`
	// RequireReason makes every run against the target, but a dry run,
	// need --reason.
	RequireReason bool `json:"require_reason"`
	// RequireChange makes every run against the target, but a dry run, need
	// --change, the ID of the change ticket the run is made under.
	RequireChange bool `json:"require_change"`
	// ChangePattern is a regular expression the whole of a --change ID must match,
	// such as CHG[0-9]{7}. It applies to every ID given, whether or not one is
	// required.
	ChangePattern string `json:"change_pattern"`
	changeRE      *regexp.Regexp
	// Webhook is a secret reference to a URL that gets a JSON message when
	// a run against the target starts and when it ends. The URL is a secret:
	// for most chat services, whoever has it can post.
	Webhook string `json:"webhook"`
	// Windows are when runs that change things are allowed against the
	// target; none means always. Dry runs, check and the commands that only
	// read are allowed at any time.
	Windows []window `json:"windows"`
	// RequirePlan makes every run that changes things, but one of an
	// approved plan, refuse: the change is planned, approved by someone else
	// and applied.
	RequirePlan bool `json:"require_plan"`
	// Standard lists the actions, by their whole command path, that run without an
	// approved plan on a target that has require_plan: its standard changes. An
	// action that uses others is standard only when each of them is listed too.
	Standard []string `json:"standard"`
	// RecoveryTime is how long a run of an action should take, by the action's whole
	// command path, as a length of time such as "30m": the objective a recovery is
	// measured against. It is the owner's, set in the file and by no inventory
	// command; a run of a listed action is recorded with it and judged against it.
	RecoveryTime map[string]string `json:"recovery_time"`
	// PlanExpiresAfter is how long a plan of the target can be approved and
	// applied, as a duration such as "8h"; a day when it is left out.
	PlanExpiresAfter string `json:"plan_expires_after"`
	planTTL          time.Duration
	// Rules say who may run actions on the target, approve its plans and
	// override its window. Without them anyone may, as before.
	Rules *rules `json:"rules"`
	// warnings are what the rules' check found that isn't an error.
	warnings map[string][]string
}

// targetName is what a target may be called. It names a state directory,
// so it is lowercase: Prod and prod would be one directory on macOS and
// Windows.
var targetName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// value returns the setting or secret reference named key.
func (t *target) value(key string) (string, bool) {
	if t == nil {
		return "", false
	}
	if v, ok := t.Settings[key]; ok {
		return v, true
	}
	v, ok := t.Secrets[key]
	return v, ok
}

// String lists the target's settings and secret references, sorted.
func (t *target) String() string {
	all := Values(maps.Clone(t.Settings))
	if all == nil {
		all = Values{}
	}
	maps.Copy(all, t.Secrets)
	return all.String()
}

// configPath is --config, or $XDG_CONFIG_HOME/<tool>/targets.json, or
// ~/.config/<tool>/targets.json. given says it came from --config.
func configPath(tool, flag string) (path string, given bool, err error) {
	if flag != "" {
		return flag, true, nil
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, tool, "targets.json"), false, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false, fmt.Errorf("find the config file (set --config): %w", err)
	}
	return filepath.Join(home, ".config", tool, "targets.json"), false, nil
}

// homeRelative shows a path in the home directory as ~/..., which is
// shorter and doesn't show the user name.
func homeRelative(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rel, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return filepath.Join("~", rel)
	}
	return path
}

// loadConfig reads the targets file. A missing file is no targets, unless
// it was named with --config.
func loadConfig(g *globals) (*config, error) {
	path, given, err := configPath(g.tool, *g.config)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !given {
		return &config{path: path, missing: true}, nil
	}
	if err != nil {
		return nil, err
	}
	c := &config{path: path, params: g.params}
	if err := json.Unmarshal(data, c, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("%s: %w", homeRelative(path), err)
	}
	if err := c.check(g.params, g.actions); err != nil {
		return nil, fmt.Errorf("%s: %w", homeRelative(path), err)
	}
	return c, nil
}

// check refuses a file that can't mean what it says: a key that is no
// parameter, which would leave the parameter at its default, a secret
// that isn't a reference, or a setting that holds a password.
func (c *config) check(params map[string]bool, actions map[string][]Param) error {
	if len(c.State) > 1 {
		return fmt.Errorf("state: name one store, not %s", strings.Join(slices.Sorted(maps.Keys(c.State)), " and "))
	}
	for name, t := range c.Targets {
		switch {
		case !targetName.MatchString(name):
			return fmt.Errorf("target %q: use lowercase letters, digits and '-', starting with a letter or digit", name)
		case t == nil:
			return fmt.Errorf("target %s is null", name)
		}
		if err := checkTarget(name, t, params, actions); err != nil {
			return err
		}
	}
	if err := c.checkInventories(params, actions); err != nil {
		return err
	}
	if c.Default != "" && c.Targets[c.Default] == nil && len(c.Inventories) == 0 {
		// With inventories it may be one of their targets, which is looked up
		// when a run needs it.
		return fmt.Errorf("the default target %q is not among the targets", c.Default)
	}
	return nil
}

// checkTarget checks one target's own fields: the file's, or the defaults of
// an inventory's targets, whose label is then name.
func checkTarget(name string, t *target, params map[string]bool, actions map[string][]Param) error {
	t.name = name
	if t.Webhook != "" && !secret.IsRef(t.Webhook) {
		// Don't show it: the URL is the secret.
		return fmt.Errorf("target %s: webhook is not a reference such as env:NAME, keychain:item, op://vault/item/field or vault:mount/path#field; the URL is a secret, so put it there, not in this file", name)
	}
	if t.ChangePattern != "" {
		// The tool anchors it: the whole ID must match, so CHG[0-9]+ doesn't take "n/a CHG1".
		// Alone first: a pattern such as a)|(b must not close the group the tool opens.
		_, err := regexp.Compile(t.ChangePattern)
		var re *regexp.Regexp
		if err == nil {
			re, err = regexp.Compile("^(?:" + t.ChangePattern + ")$")
		}
		if err != nil {
			return fmt.Errorf("target %s: change_pattern %q is not a regular expression: %v", name, t.ChangePattern, err)
		}
		t.changeRE = re
	}
	for _, a := range t.Standard {
		if a == "" || a != strings.Join(strings.Fields(a), " ") {
			return fmt.Errorf("target %s: standard: action %q: write a command path with single spaces, such as \"db backup run\"", name, a)
		}
		if _, ok := actions[a]; !ok {
			return fmt.Errorf("target %s: standard: no action is called %q, so it would never apply; list the whole command path of an action, such as \"db backup run\": a part of one doesn't cover the actions under it", name, a)
		}
	}
	for _, a := range slices.Sorted(maps.Keys(t.RecoveryTime)) {
		if _, ok := actions[a]; !ok {
			return fmt.Errorf("target %s: recovery_time: no action is called %q; give the whole command path of an action, such as \"db restore run\"", name, a)
		}
		if d, err := parseSpan(t.RecoveryTime[a]); err != nil || d < time.Second || d > 90*24*time.Hour {
			return fmt.Errorf("target %s: recovery_time for %q is %q, not a length of time between a second and 90 days, such as \"30m\" or \"4h\"", name, a, t.RecoveryTime[a])
		}
	}
	if t.PlanExpiresAfter != "" {
		d, err := parseSpan(t.PlanExpiresAfter)
		if err != nil || d < time.Minute || d > 90*24*time.Hour {
			return fmt.Errorf("target %s: plan_expires_after %q is not a length of time between a minute and 90 days, such as \"8h\", \"36h\" or \"30d\"", name, t.PlanExpiresAfter)
		}
		t.planTTL = d
	}
	if t.Rules != nil {
		w, err := t.Rules.check(actions)
		if err != nil {
			return fmt.Errorf("target %s: %w", name, err)
		}
		t.warnings = w
	}
	for i := range t.Windows {
		if err := t.Windows[i].check(); err != nil {
			return fmt.Errorf("target %s: window %d: %w", name, i+1, err)
		}
	}
	return checkValues(name, t, params)
}

// checkValues checks a target's settings and secrets: each names a parameter,
// no setting holds a password, and every secret is a reference. No message shows
// a value.
func checkValues(name string, t *target, params map[string]bool) error {
	for _, key := range slices.Sorted(maps.Keys(t.Settings)) {
		if !params[key] {
			return unknownKey(name, key, params)
		}
		if holdsPassword(t.Settings[key]) {
			// Don't show it.
			return fmt.Errorf("target %s: setting %s holds a password; put it in a secret store and give a reference to it in secrets instead", name, key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(t.Secrets)) {
		ref := t.Secrets[key]
		if !params[key] {
			return unknownKey(name, key, params)
		}
		if _, ok := t.Settings[key]; ok {
			return fmt.Errorf("target %s: %s is both a setting and a secret", name, key)
		}
		if !secret.IsRef(ref) {
			// Don't show it: it may be the secret itself.
			return fmt.Errorf("target %s: secret %s is not a reference such as env:NAME, keychain:item, op://vault/item/field or vault:mount/path#field; put the secret there, not in this file", name, key)
		}
	}
	return nil
}

// credentialKey matches key=value pairs that carry a credential, as in a
// libpq connection string's password=. The words match inside a longer
// key too, such as sslpassword=, PGPASSWORD=, mytoken=, ssl_passphrase= or
// proxy-authorization=, except pass and passwd, which must start the value or
// follow a character that isn't a letter or digit: user=u;pass=x matches, bypass=
// and compass= don't. api_key, api-key and apikey are all keys.
var credentialKey = regexp.MustCompile(`(?i)((password|passphrase|pwd|token|secret|api[-_]?key|authorization)|(^|[^a-z0-9])(passwd|pass))\s*=`)

// credentialHeader matches an HTTP header that carries a credential, written as
// a header is: Authorization: Bearer abc, or Basic, Digest, Negotiate or Token, or
// an API key as X-Api-Key: abc. A line that only says "authorization: required" holds none.
var credentialHeader = regexp.MustCompile(`(?i)(^|[^a-z0-9])(authorization\s*:\s*(bearer|basic|digest|negotiate|token)\s+\S|(x-)?api[-_]?key\s*:\s*\S)`)

// holdsPassword reports whether a setting looks like it carries a
// credential: user:password@host, with or without a scheme, or a pair such
// as password=, passphrase=, passwd=, pass=, pwd=, token=, secret=, apikey=,
// api-key= or authorization=, or a header such as Authorization: Bearer x. It is a
// best-effort guard
// against a pasted connection string, not a proof that a value is safe:
// the rule is that secrets go in secrets, as references.
func holdsPassword(v string) bool {
	if credentialKey.MatchString(v) || credentialHeader.MatchString(v) {
		return true
	}
	if _, rest, ok := strings.Cut(v, "://"); ok {
		v = rest
	}
	// The user information ends at the last '@', since a password may hold
	// one; a ':' before it separates the password.
	at := strings.LastIndex(v, "@")
	return at > 0 && strings.Contains(v[:at], ":")
}

// unknownKey is the error for a target key that names no parameter, with
// the closest parameter name when one is close.
func unknownKey(target, key string, params map[string]bool) error {
	msg := fmt.Sprintf("target %s: %s is not a parameter of any action", target, key)
	best, bestDist := "", 3 // suggest only names within two edits
	for _, p := range slices.Sorted(maps.Keys(params)) {
		if d := distance(key, p); d < bestDist {
			best, bestDist = p, d
		}
	}
	if best != "" {
		msg += fmt.Sprintf(" (did you mean %s?)", best)
	}
	return errors.New(msg)
}

// distance is the Levenshtein distance between a and b, in bytes.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := range len(a) {
		cur := make([]int, len(b)+1)
		cur[0] = i + 1
		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			cur[j+1] = min(prev[j+1]+1, cur[j]+1, prev[j]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// selectTarget returns the target named by --target, or the default one,
// or nil when there is neither.
func (c *config) selectTarget(ctx context.Context, flag string) (*target, error) {
	name := cmp.Or(flag, c.Default)
	if name == "" {
		return nil, nil
	}
	t, err := c.lookup(ctx, name)
	if err != nil {
		return nil, err
	}
	if t != nil {
		return t, nil
	}
	if c.missing {
		return nil, fmt.Errorf("no target %q: there is no %s (set --config to use another file)", name, homeRelative(c.path))
	}
	if len(c.Targets) == 0 {
		return nil, fmt.Errorf("no target %q: %s defines no targets", name, homeRelative(c.path))
	}
	return nil, fmt.Errorf("no target %q in %s; it has %s", name, homeRelative(c.path), strings.Join(slices.Sorted(maps.Keys(c.Targets)), ", "))
}
