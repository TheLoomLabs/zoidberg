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

// targets.json is what the README says it is: every setting is a parameter of
// the action, every target gives the required ones, prod targets confirm, and
// the Examples name targets that exist.
func TestTargetsFile(t *testing.T) {
	b, err := os.ReadFile("targets.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Targets map[string]struct {
			Confirm  bool              `json:"confirm"`
			Settings map[string]string `json:"settings"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	act := webCertRotate()
	params := map[string]cli.Param{}
	for _, p := range act.Params {
		params[p.Name] = p
	}
	for name, target := range file.Targets {
		for k, v := range target.Settings {
			p, ok := params[k]
			if !ok {
				t.Errorf("target %s sets %q, which is not a parameter", name, k)
			} else if p.Validate != nil {
				if err := p.Validate(v); err != nil {
					t.Errorf("target %s: %v", name, err)
				}
			}
		}
		for k, p := range params {
			if _, ok := target.Settings[k]; p.Required && !ok {
				t.Errorf("target %s doesn't set the required %q", name, k)
			}
		}
		if strings.HasPrefix(name, "web-") && !target.Confirm {
			t.Errorf("prod target %s doesn't confirm", name)
		}
	}
	for _, ex := range act.Examples {
		for _, word := range strings.Fields(ex.Args) {
			if _, ok := file.Targets[word]; !ok && (strings.HasPrefix(word, "web-") || word == "staging") {
				t.Errorf("example %q names the target %q, which targets.json lacks", ex.Args, word)
			}
		}
	}
	if len(file.Targets) < 3 {
		t.Errorf("targets.json has %d targets", len(file.Targets))
	}
}
