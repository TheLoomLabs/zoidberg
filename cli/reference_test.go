package cli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/docrows"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// The reference pages in docs/reference are held to the code in both
// directions: a page lacks a row for something the code has, or has a row
// for something it doesn't, and the test fails.

// exitConsts returns the Exit constants of exit.go with their values, read
// from the source so a new one can't be left out of the page.
func exitConsts(t *testing.T) map[string]int {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "exit.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]int{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Exit") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("exit.go: %s isn't a number literal; teach this test its form", name.Name)
				}
				n, err := strconv.Atoi(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				consts[name.Name] = n
			}
		}
	}
	if len(consts) < 10 {
		t.Fatalf("found only %d exit constants in exit.go", len(consts))
	}
	return consts
}

// TestExitCodesPage holds docs/reference/exit-codes.md to exit.go: a row for
// each code, with its constant and the result word its end event has.
func TestExitCodesPage(t *testing.T) {
	var inCode []string
	for name, code := range exitConsts(t) {
		inCode = append(inCode, fmt.Sprintf("%d %s %s", code, name, endResults[code]))
	}
	var onPage []string
	for _, r := range docrows.Rows(t, "../docs/reference/exit-codes.md", "The codes") {
		if len(r) < 4 {
			t.Fatalf("exit-codes.md: a row with %d cells: %q", len(r), r)
		}
		onPage = append(onPage, r[0]+" "+r[1]+" "+r[2])
	}
	docrows.Compare(t, "exit-codes.md", "exit code", inCode, onPage)
}

// jsonFields returns the JSON member names of a struct's exported fields.
func jsonFields(t reflect.Type) []string {
	var names []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.IsExported() && name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return names
}

// TestTargetsFilePage holds docs/reference/targets-file.md to the types the
// file is decoded into: every member has a row in the table of its type, and
// every row names a member.
func TestTargetsFilePage(t *testing.T) {
	for _, tc := range []struct {
		heading string
		typ     reflect.Type
	}{
		{"The file", reflect.TypeFor[config]()},
		{"A target", reflect.TypeFor[target]()},
		{"A window", reflect.TypeFor[window]()},
		{"Rules", reflect.TypeFor[rules]()},
		{"A grant", reflect.TypeFor[grant]()},
		{"People", reflect.TypeFor[who]()},
		{"An inventory", reflect.TypeFor[inventorySpec]()},
	} {
		rows := docrows.Rows(t, "../docs/reference/targets-file.md", tc.heading)
		docrows.Compare(t, "targets-file.md, "+tc.heading, "member of "+tc.typ.Name(), jsonFields(tc.typ), docrows.Column(rows, 0))
	}
}

// parseDir returns the files of the non-test Go sources in dir.
func parseDir(t *testing.T, dir string) []*ast.File {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, p := range pkgs {
		for _, f := range p.Files {
			files = append(files, f)
		}
	}
	return files
}

// TestJSONEventsPage holds docs/reference/json-events.md to the code: every
// kind of event the engine and the cli write, the fields of each, and every
// result word a step can have.
func TestJSONEventsPage(t *testing.T) {
	const page = "../docs/reference/json-events.md"

	// Kinds are the string a struct literal gives its Event field.
	kinds := map[string]bool{}
	for _, dir := range []string{".", "../engine"} {
		for _, f := range parseDir(t, dir) {
			ast.Inspect(f, func(n ast.Node) bool {
				kv, ok := n.(*ast.KeyValueExpr)
				if !ok {
					return true
				}
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Event" {
					if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						kinds[strings.Trim(lit.Value, `"`)] = true
					}
				}
				return true
			})
		}
	}
	var inCode []string
	for k := range kinds {
		inCode = append(inCode, k)
	}
	docrows.Compare(t, "json-events.md, The events", "kind of event", inCode, docrows.Column(docrows.Rows(t, page, "The events"), 0))

	for _, tc := range []struct {
		heading string
		typ     reflect.Type
	}{
		{"The fields of a run event", reflect.TypeFor[engine.Event]()},
		{"The plan", reflect.TypeFor[engine.PlanRef]()},
		{"The end event", reflect.TypeFor[endEvent]()},
		{"The fleet event", reflect.TypeFor[fleetEvent]()},
		{"A fleet result", reflect.TypeFor[fleetEventResult]()},
	} {
		rows := docrows.Rows(t, page, tc.heading)
		docrows.Compare(t, "json-events.md, "+tc.heading, "field of "+tc.typ.Name(), jsonFields(tc.typ), docrows.Column(rows, 0))
	}

	// Results are the typed constants of the engine.
	var results []string
	for _, f := range parseDir(t, "../engine") {
		ast.Inspect(f, func(n ast.Node) bool {
			vs, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			if id, ok := vs.Type.(*ast.Ident); ok && id.Name == "Result" {
				for _, v := range vs.Values {
					if lit, ok := v.(*ast.BasicLit); ok {
						results = append(results, strings.Trim(lit.Value, `"`))
					}
				}
			}
			return true
		})
	}
	if len(results) < 10 {
		t.Fatalf("found only %d results in the engine", len(results))
	}
	docrows.Compare(t, "json-events.md, Step results", "result", results, docrows.Column(docrows.Rows(t, page, "Step results"), 0))
}

// walkTool returns, for a tool with one action, its commands by path without
// the tool's name, each with its own flags; and the tool's persistent flags.
// The tool's one system is "app", whose config commands are shown as
// "<system> config", and whose action is left out: it is the tool's own.
func walkTool(t *testing.T) (commands map[string][]string, action, root []string) {
	t.Helper()
	cmd := New("ops", System{Name: "app", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a", Steps: []engine.Step{}}}}}})
	flags := func(fs *pflag.FlagSet) []string {
		var names []string
		fs.VisitAll(func(f *pflag.Flag) { names = append(names, f.Name) })
		return names
	}
	root = flags(cmd.PersistentFlags())
	commands = map[string][]string{}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		path := strings.TrimPrefix(c.CommandPath(), "ops")
		path = strings.TrimSpace(path)
		switch {
		case path == "" || path == "app" || path == "app r":
		case path == "app r a":
			action = flags(c.LocalNonPersistentFlags())
		default:
			commands[strings.Replace(path, "app ", "<system> ", 1)] = flags(c.LocalNonPersistentFlags())
		}
		for _, s := range c.Commands() {
			walk(s)
		}
	}
	walk(cmd)
	return commands, action, root
}

// TestCommandsPage holds docs/reference/commands.md to the command tree of a
// tool: every built-in command and flag, the flags every action takes and the
// flags on every command, and no row for one that isn't there. The tool's own
// actions and parameters are its own, so the page doesn't cover them.
func TestCommandsPage(t *testing.T) {
	const page = "../docs/reference/commands.md"
	commands, action, root := walkTool(t)

	var paths []string
	for p := range commands {
		paths = append(paths, p)
	}
	docrows.Compare(t, "commands.md, Commands", "command", paths, docrows.Column(docrows.Rows(t, page, "Commands"), 0))

	var flagKeys []string
	for p, flags := range commands {
		for _, f := range flags {
			flagKeys = append(flagKeys, p+" --"+f)
		}
	}
	var onPage []string
	for _, f := range docrows.Column(docrows.Rows(t, page, "Flags of the other commands"), 0) {
		onPage = append(onPage, f)
	}
	docrows.Compare(t, "commands.md, Flags of the other commands", "command flag", flagKeys, onPage)

	dashed := func(names []string) []string {
		var res []string
		for _, n := range names {
			res = append(res, "--"+n)
		}
		return res
	}
	docrows.Compare(t, "commands.md, Flags of an action", "action flag", dashed(action), docrows.Column(docrows.Rows(t, page, "Flags of an action"), 0))
	docrows.Compare(t, "commands.md, Flags on every command", "flag", dashed(root), docrows.Column(docrows.Rows(t, page, "Flags on every command"), 0))

	// The names a parameter can't take are the flags an action has, and help.
	all := append(slices.Clone(action), root...)
	all = append(all, "help")
	if want := slices.Sorted(slices.Values(sharedFlags)); !slices.Equal(want, slices.Sorted(slices.Values(all))) {
		t.Errorf("sharedFlags = %q, but an action has the flags %q and help", want, slices.Sorted(slices.Values(all)))
	}
}

// TestInventoryOutputPage holds the limits in docs/reference/inventory-output.md
// to the constants the output is checked with.
func TestInventoryOutputPage(t *testing.T) {
	want := map[string]int{
		"Targets in the output":                                             inventoryMaxTargets,
		"Settings in one target":                                            inventoryMaxKeys,
		"Length of a value, in bytes":                                       inventoryMaxValue,
		"Length of a name, in bytes":                                        inventoryMaxName,
		"Problems named together in one error":                              inventoryProblems,
		"End of the command's standard error shown when it fails, in bytes": inventoryStderr,
		"Default timeout, in seconds":                                       int(inventoryTimeout.Seconds()),
		"Longest timeout, in seconds":                                       int(inventoryMaxTimeout.Seconds()),
	}
	rows := docrows.Rows(t, "../docs/reference/inventory-output.md", "The limits")
	var inCode []string
	for k := range want {
		inCode = append(inCode, k)
	}
	docrows.Compare(t, "inventory-output.md, The limits", "limit", inCode, docrows.Column(rows, 0))
	for _, r := range rows {
		if n, ok := want[r[0]]; ok && r[1] != strconv.Itoa(n) {
			t.Errorf("inventory-output.md: %s is %s on the page, and %d in the code", r[0], r[1], n)
		}
	}
	// The members of an inventory's output are the ones the page lists.
	members := docrows.Column(docrows.Rows(t, "../docs/reference/inventory-output.md", "The shape"), 0)
	docrows.Compare(t, "inventory-output.md, The shape", "member of the output", []string{"targets", "settings"}, members)
}
