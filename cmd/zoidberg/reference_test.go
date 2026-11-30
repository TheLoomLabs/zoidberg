package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/TheLoomLabs/zoidberg/internal/docrows"
)

// TestZoidbergCommandPage holds docs/reference/zoidberg-command.md to the
// command tree: every command and flag has a row, and no row is for one that
// isn't there.
func TestZoidbergCommandPage(t *testing.T) {
	const page = "../../docs/reference/zoidberg-command.md"
	root := command()
	root.InitDefaultVersionFlag()

	var commands, flags []string
	flag := func(prefix string, fs *pflag.FlagSet) {
		fs.VisitAll(func(f *pflag.Flag) {
			if f.Name != "help" {
				flags = append(flags, strings.TrimSpace(prefix+" --"+f.Name))
			}
		})
	}
	flag("", root.Flags())
	// A command that has subcommands is a group: its rows are for its
	// subcommands, named with the group's name, such as "skill install".
	var walk func(prefix string, c *cobra.Command)
	walk = func(prefix string, c *cobra.Command) {
		name, _, _ := strings.Cut(c.Use, " ")
		if name == "help" || name == "completion" {
			return // cobra's own
		}
		name = strings.TrimSpace(prefix + " " + name)
		if subs := c.Commands(); len(subs) > 0 {
			for _, sub := range subs {
				walk(name, sub)
			}
			return
		}
		commands = append(commands, name)
		flag(name, c.Flags())
	}
	for _, c := range root.Commands() {
		walk("", c)
	}
	docrows.Compare(t, "zoidberg-command.md, Commands", "command", commands, docrows.Column(docrows.Rows(t, page, "Commands"), 0))
	docrows.Compare(t, "zoidberg-command.md, Flags", "flag", flags, docrows.Column(docrows.Rows(t, page, "Flags"), 0))
}

// TestOrganisingWorkLayout holds the worked layout in docs/organising-work.md
// to what zoidberg writes: the tree is what init and two new commands make,
// and the go.mod blocks name the shared module the same way.
func TestOrganisingWorkLayout(t *testing.T) {
	const page = "../../docs/organising-work.md"

	// The tree lists the top level of the repository: init, and the two
	// actions the example has.
	dir := filepath.Join(t.TempDir(), "acme")
	if err := initProject(dir, project{Tool: "acme", Module: "github.com/acme-consulting/acme"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []action{{System: "db", Resource: "orders", Name: "backup"}, {System: "web", Resource: "site", Name: "deploy"}} {
		if _, _, err := newAction(dir, a); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var inCode []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		inCode = append(inCode, name)
	}
	var onPage []string
	tree := docrows.Block(t, page, "The client's repository", "text")
	if len(tree) == 0 || tree[0] != "acme/" {
		t.Fatalf("organising-work.md: the tree starts with %q, want acme/", tree)
	}
	for _, l := range tree[1:] {
		_, name, ok := strings.Cut(l, "── ")
		if !ok {
			t.Fatalf("organising-work.md: a tree line %q has no branch", l)
		}
		onPage = append(onPage, name)
	}
	docrows.Compare(t, "organising-work.md, the tree", "file of a new project", inCode, onPage)

	// The client's go.mod requires the shared module at a version, under the
	// module path the shared go.mod declares.
	var shared, client []string
	shared = docrows.Block(t, page, "The shared steps module", "go.mod")
	client = docrows.Block(t, page, "The client's tool", "go.mod")
	module := func(lines []string) string {
		for _, l := range lines {
			if rest, ok := strings.CutPrefix(l, "module "); ok {
				return strings.TrimSpace(rest)
			}
		}
		return ""
	}
	sharedPath := module(shared)
	if sharedPath == "" || !strings.Contains(strings.Join(client, "\n"), "\t"+sharedPath+" v") {
		t.Errorf("organising-work.md: the client's go.mod doesn't require %q at a version:\n%s", sharedPath, strings.Join(client, "\n"))
	}
	if got := module(client); got != "github.com/acme-consulting/acme" {
		t.Errorf("organising-work.md: the client's module is %q, but the page makes the tool with --module github.com/acme-consulting/acme", got)
	}
}

// TestPrivateStepOnPage holds the step shown in docs/organising-work.md to
// the step init --private writes into both workflows.
func TestPrivateStepOnPage(t *testing.T) {
	const page = "../../docs/organising-work.md"
	repos, err := privateRepos([]string{"github.com/acme-consulting/steps"})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "acme")
	if err := initProject(dir, project{Tool: "acme", Module: "github.com/acme-consulting/acme", Private: repos}); err != nil {
		t.Fatal(err)
	}
	onPage := docrows.Block(t, page, "If a shared module is private", "yaml")
	for _, name := range []string{ciFile, ".github/workflows/release.yml"} {
		var step []string
		in := false
		for _, l := range strings.Split(read(t, dir, name), "\n") {
			if strings.HasPrefix(l, "      # Go fetches the private modules") {
				in = true
			} else if in && strings.HasPrefix(l, "      - uses:") {
				break
			}
			if in {
				step = append(step, l)
			}
		}
		docrows.Compare(t, "organising-work.md, the access step", "line of "+name, step, onPage)
	}
}
