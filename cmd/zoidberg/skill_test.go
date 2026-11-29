package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// The skill in skills/zoidberg is held to the code, as the documentation
// is: its format, the commands and flags it names, the identifiers it
// uses and the lint rules it lists.

const skillDir = "../../skills/zoidberg"

// skillFiles are the Markdown files of the skill, by path from skillDir.
func skillFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(skillDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(skillDir, p)
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if files["SKILL.md"] == "" {
		t.Fatal("no skills/zoidberg/SKILL.md")
	}
	return files
}

// The skill format (its specification is linked from skills/README.md): a name that is the folder's, lower case with
// single hyphens, a description of what and when, a body under 500 lines, and
// files that SKILL.md links, one folder down.
func TestSkillFormat(t *testing.T) {
	files := skillFiles(t)
	skill := files["SKILL.md"]
	front, body, ok := strings.Cut(strings.TrimPrefix(skill, "---\n"), "\n---\n")
	if !strings.HasPrefix(skill, "---\n") || !ok {
		t.Fatal("SKILL.md has no frontmatter")
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(front, "\n") {
		k, v, _ := strings.Cut(line, ": ")
		fields[k] = v
	}
	name := fields["name"]
	if name != filepath.Base(skillDir) || len(name) > 64 || !regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`).MatchString(name) {
		t.Errorf("name %q must be the folder's, up to 64 lower case letters, digits and single hyphens", name)
	}
	if d := fields["description"]; d == "" || len(d) > 1024 {
		t.Errorf("description is %d bytes, want 1 to 1024", len(d))
	}
	for k := range fields {
		if !slices.Contains([]string{"name", "description", "license", "compatibility", "metadata", "allowed-tools"}, k) && k != "" {
			t.Errorf("frontmatter field %q is not in the format", k)
		}
	}
	if n := strings.Count(body, "\n"); n >= 500 {
		t.Errorf("SKILL.md body is %d lines; keep it under 500 and move detail to references/", n)
	}
	// Every other file is linked from SKILL.md, and is in references/.
	for name := range files {
		if name == "SKILL.md" {
			continue
		}
		if filepath.Dir(name) != "references" {
			t.Errorf("%s: files go in references/, one level down", name)
		}
		if !strings.Contains(skill, "]("+name+")") {
			t.Errorf("SKILL.md doesn't link %s, so it is never read", name)
		}
	}
}

// tool is a tool as a project makes it, to ask for the commands and flags
// every one has.
func tool() *cobra.Command {
	return cli.New("tool", cli.System{Name: "s", Resources: []cli.Resource{{Name: "r", Actions: []cli.Action{{
		Name: "a", Steps: []engine.Step{&shell.Step{StepName: "x", CheckArgv: []string{"true"}, ApplyArgv: []string{"true"}}},
	}}}}})
}

// walk calls f on a command and all below it.
func walk(c *cobra.Command, f func(*cobra.Command)) {
	f(c)
	for _, sub := range c.Commands() {
		walk(sub, f)
	}
}

// Every command and flag the skill shows exists: in the zoidberg command or
// in a tool made with it.
func TestSkillCommandsAndFlagsExist(t *testing.T) {
	zoidberg, tl := command(), tool()
	flags := map[string]bool{"help": true} // cobra adds it when a command runs
	for _, root := range []*cobra.Command{zoidberg, tl} {
		walk(root, func(c *cobra.Command) {
			add := func(fs *pflag.FlagSet) { fs.VisitAll(func(f *pflag.Flag) { flags[f.Name] = true }) }
			add(c.Flags())
			add(c.PersistentFlags())
		})
	}
	subs := func(c *cobra.Command, name string) bool {
		for _, s := range c.Commands() {
			if s.Name() == name {
				return true
			}
		}
		return false
	}
	run := regexp.MustCompile(`go run \. ([a-z]+)`)
	// A command is written after a backtick or a "$ " prompt; "zoidberg is a
	// library" in a sentence is not one.
	zb := regexp.MustCompile("(?m)(?:`|^[ \\t]*\\$ )zoidberg ([a-z][a-z-]*)")
	flag := regexp.MustCompile(`(?:^|[\s(` + "`" + `])--([a-z][a-z-]*)`)
	for name, text := range skillFiles(t) {
		for _, m := range run.FindAllStringSubmatch(text, -1) {
			// A system's name, as in "go run . <system>", is the tool's own.
			if !subs(tl, m[1]) {
				t.Errorf("%s: `go run . %s` is not a command every tool has", name, m[1])
			}
		}
		for _, m := range zb.FindAllStringSubmatch(text, -1) {
			if !subs(zoidberg, m[1]) {
				t.Errorf("%s: zoidberg has no %s command", name, m[1])
			}
		}
		for _, m := range flag.FindAllStringSubmatch(text, -1) {
			if !flags[m[1]] {
				t.Errorf("%s: --%s is not a flag of zoidberg or of a tool", name, m[1])
			}
		}
	}
}

// The rules the skill lists are the rules lint has, in both directions. The
// linting guide has a section for each rule, which lint's own test holds to
// the code.
func TestSkillListsEveryLintRule(t *testing.T) {
	guide, err := os.ReadFile("../../docs/guides/linting.md")
	if err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, m := range regexp.MustCompile(`(?m)^## ([a-z]+(?:-[a-z]+)+)$`).FindAllStringSubmatch(string(guide), -1) {
		rules = append(rules, m[1])
	}
	if len(rules) < 7 {
		t.Fatalf("found %d rules in the linting guide", len(rules))
	}
	var listed []string
	for _, m := range regexp.MustCompile(`(?m)^- \*\*([a-z]+(?:-[a-z]+)+)\*\*:`).FindAllStringSubmatch(skillFiles(t)["references/mistakes.md"], -1) {
		listed = append(listed, m[1])
	}
	slices.Sort(rules)
	slices.Sort(listed)
	if !slices.Equal(rules, listed) {
		t.Errorf("mistakes.md lists the rules %v, lint has %v", listed, rules)
	}
}

// exported collects, from the module's own packages, the exported names of
// each: types, functions, methods, constants, variables and fields.
func exported(t *testing.T) (byPackage map[string]map[string]bool, all map[string]bool) {
	t.Helper()
	byPackage, all = map[string]map[string]bool{}, map[string]bool{}
	for _, dir := range []string{"cli", "engine", "files", "httpexec", "mssqlexec", "mysqlexec", "processtest", "s3store", "script", "secret", "shell", "sqlexec", "sqlstep", "sshexec", "store"} {
		pkgs, err := parser.ParseDir(token.NewFileSet(), filepath.Join("../..", dir), func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
		if err != nil {
			t.Fatal(err)
		}
		for pname, pkg := range pkgs {
			names := byPackage[pname]
			if names == nil {
				names = map[string]bool{}
				byPackage[pname] = names
			}
			add := func(id *ast.Ident) {
				if id != nil && id.IsExported() {
					names[id.Name], all[id.Name] = true, true
				}
			}
			for _, file := range pkg.Files {
				ast.Inspect(file, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.FuncDecl:
						add(n.Name)
					case *ast.TypeSpec:
						add(n.Name)
					case *ast.ValueSpec:
						for _, id := range n.Names {
							add(id)
						}
					case *ast.Field:
						for _, id := range n.Names {
							add(id)
						}
					}
					return true
				})
			}
		}
	}
	return byPackage, all
}

// Every Go name the skill writes in backticks exists: a package's
// `pkg.Name`, and a bare exported `Name` (a field, type or method) in some
// package of the module. A renamed field can't keep teaching code that
// doesn't compile.
func TestSkillNamesExist(t *testing.T) {
	byPackage, all := exported(t)
	// Words the skill puts in backticks that are not Go names of the module.
	notGo := map[string]bool{"GET": true, "HEAD": true, "SELECT": true}
	qualified := regexp.MustCompile("`([a-z]+)\\.([A-Z][A-Za-z0-9]*)[`(.]")
	bare := regexp.MustCompile("`([A-Z][A-Za-z0-9]*)`")
	for name, text := range skillFiles(t) {
		for _, m := range qualified.FindAllStringSubmatch(text, -1) {
			if names, ok := byPackage[m[1]]; ok && !names[m[2]] {
				t.Errorf("%s: package %s has no %s", name, m[1], m[2])
			}
		}
		for _, m := range bare.FindAllStringSubmatch(text, -1) {
			if !all[m[1]] && !notGo[m[1]] {
				t.Errorf("%s: `%s` is not a name in the module", name, m[1])
			}
		}
	}
}
