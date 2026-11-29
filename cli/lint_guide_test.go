package cli

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// Every rule has a section of the linting guide with its name, which is where
// a finding's link goes, and the guide has no such section for anything else.
func TestLintGuideHasASectionForEveryRule(t *testing.T) {
	doc, err := os.ReadFile("../docs/guides/linting.md")
	if err != nil {
		t.Fatal(err)
	}
	var sections []string
	// A heading that is one lower-case word is a rule's; the others have
	// capital letters or several words.
	for _, m := range regexp.MustCompile(`(?m)^## ([a-z]+(?:-[a-z]+)*)$`).FindAllStringSubmatch(string(doc), -1) {
		sections = append(sections, m[1])
	}
	for _, rule := range lintRules {
		if !slices.Contains(sections, rule) {
			t.Errorf("the linting guide has no section %q", rule)
		}
	}
	for _, s := range sections {
		if !slices.Contains(lintRules, s) {
			t.Errorf("the linting guide has a section %q, which is no rule", s)
		}
	}
}
