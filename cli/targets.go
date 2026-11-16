package cli

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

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
}

// target is one environment the tool's actions run against.
type target struct {
	name string
	// Confirm makes every run against the target ask first, as a gate does.
	Confirm  bool              `json:"confirm"`
	Settings map[string]string `json:"settings"`
	Secrets  map[string]string `json:"secrets"`
}

// targetName is what a target may be called: it names a state directory.
var targetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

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

// loadConfig reads the targets file. A missing file is no targets, unless
// it was named with --config.
func loadConfig(tool, flag string) (*config, error) {
	path, given, err := configPath(tool, flag)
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
	c := &config{path: path}
	if err := json.Unmarshal(data, c, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c *config) check() error {
	for name, t := range c.Targets {
		switch {
		case !targetName.MatchString(name):
			return fmt.Errorf("target %q: use letters, digits, '.', '-' and '_', starting with a letter or digit", name)
		case t == nil:
			return fmt.Errorf("target %s is null", name)
		}
		t.name = name
		for key, ref := range t.Secrets {
			if _, ok := t.Settings[key]; ok {
				return fmt.Errorf("target %s: %s is both a setting and a secret", name, key)
			}
			if !secret.IsRef(ref) {
				// Don't show it: it may be the secret itself.
				return fmt.Errorf("target %s: secret %s is not a reference such as env:NAME, keychain:item or op://vault/item/field; put the secret there, not in this file", name, key)
			}
		}
	}
	if c.Default != "" && c.Targets[c.Default] == nil {
		return fmt.Errorf("the default target %q is not among the targets", c.Default)
	}
	return nil
}

// selectTarget returns the target named by --target, or the default one,
// or nil when there is neither.
func (c *config) selectTarget(flag string) (*target, error) {
	name := cmp.Or(flag, c.Default)
	if name == "" {
		return nil, nil
	}
	if t := c.Targets[name]; t != nil {
		return t, nil
	}
	if c.missing {
		return nil, fmt.Errorf("no target %q: there is no %s (set --config to use another file)", name, c.path)
	}
	if len(c.Targets) == 0 {
		return nil, fmt.Errorf("no target %q: %s defines no targets", name, c.path)
	}
	return nil, fmt.Errorf("no target %q in %s; it has %s", name, c.path, strings.Join(slices.Sorted(maps.Keys(c.Targets)), ", "))
}
