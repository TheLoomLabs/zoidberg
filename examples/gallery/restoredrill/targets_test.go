package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

// This test belongs to the gallery folder, not to the action: it holds targets.json
// to the action, and a tool that copies the action has its own targets file.

// targets.json is what the README says it is: every setting and secret is a
// parameter of the action, every target gives the required ones that don't
// change per run, prod confirms, and the Examples name targets that exist.
func TestTargetsFile(t *testing.T) {
	b, err := os.ReadFile("targets.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Targets map[string]struct {
			Confirm  bool              `json:"confirm"`
			Settings map[string]string `json:"settings"`
			Secrets  map[string]string `json:"secrets"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	act := backupRestoreDrill()
	params := map[string]cli.Param{}
	for _, p := range act.Params {
		params[p.Name] = p
	}
	perRun := map[string]bool{"drill-id": true}
	for name, target := range file.Targets {
		given := map[string]bool{}
		for _, m := range []map[string]string{target.Settings, target.Secrets} {
			for k, v := range m {
				given[k] = true
				p, ok := params[k]
				if !ok {
					t.Errorf("target %s sets %q, which is not a parameter", name, k)
				} else if err := p.Validate(v); err != nil {
					t.Errorf("target %s: %v", name, err)
				}
			}
		}
		for k, p := range params {
			if p.Required && !given[k] && !perRun[k] {
				t.Errorf("target %s doesn't set the required %q", name, k)
			}
		}
	}
	// A target of a drill is a scratch server: it never names the production
	// host as its scratch host.
	for name, target := range file.Targets {
		if target.Settings["scratch-host"] == target.Settings["prod-host"] {
			t.Errorf("target %s drills on the production host", name)
		}
	}
	for _, ex := range act.Examples {
		words := strings.Fields(ex.Args)
		for i, w := range words {
			if w == "--target" {
				if _, ok := file.Targets[words[i+1]]; !ok {
					t.Errorf("example %q names the target %q, which targets.json lacks", ex.Args, words[i+1])
				}
			}
		}
	}
}
