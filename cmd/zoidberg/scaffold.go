package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const (
	modulePath = "github.com/TheLoomLabs/zoidberg"
	// goVersion is the go line of zoidberg's own go.mod, the oldest Go a new
	// project can build with. A test keeps the two the same.
	goVersion = "1.27.4"
	registry  = "registry.go"
	marker    = "// zoidberg:action "
)

// nameRE matches the names zoidberg gives commands: lower-case words joined
// by hyphens, like "set-password". Each one maps to a unique Go name part.
var nameRE = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// checkName rejects a name that isn't a plain command name, or that cli.New
// reserves at this level.
func checkName(kind, name string, reserved ...string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%s name %q: use lower-case letters, digits and single hyphens, starting with a letter", kind, name)
	}
	if slices.Contains(reserved, name) {
		other := name + "s"
		if strings.HasSuffix(name, "s") {
			other = name + "-set"
		}
		return fmt.Errorf("%s name %q is reserved for a built-in command: use another, such as %q (the reserved names are in docs/reference/commands.md#names-a-tool-cant-use)", kind, name, other)
	}
	return nil
}

// The names a tool's systems and resources can't have: its built-in commands.
var (
	reservedSystems   = []string{"help", "completion", "docs", "runs", "check", "lint", "rot", "rehearse", "plan", "apply", "rules"}
	reservedResources = []string{"config"}
)

// action is one action in a project, from its stub file's marker line.
type action struct {
	System, Resource, Name string
	File                   string
	// Runbook, when set, gives the new action one manual step per runbook
	// step instead of the failing stub.
	Runbook *runbook
	// Script, when set, gives it one step per command of a shell script.
	Script *scriptDraft
}

func (a action) path() string { return a.System + " " + a.Resource + " " + a.Name }

// Func is the stub's Go function: appBackupRun for app backup run.
func (a action) Func() string {
	var b strings.Builder
	for i, part := range strings.FieldsFunc(a.path(), func(r rune) bool { return r == ' ' || r == '-' }) {
		if i > 0 {
			part = strings.ToUpper(part[:1]) + part[1:]
		}
		b.WriteString(part)
	}
	return b.String()
}

func checkAction(a action) error {
	return errors.Join(
		checkName("system", a.System, reservedSystems...),
		checkName("resource", a.Resource, reservedResources...),
		checkName("action", a.Name),
	)
}

// reservedModules are the names the go command gives its own meaning (see
// go help packages): a module named one of them can't build or test its own
// packages. A path that only starts with one, such as tool/ops, works.
var reservedModules = map[string]bool{"all": true, "cmd": true, "main": true, "std": true, "tool": true, "work": true}

// stdPackages returns the standard library's import paths, from go list std:
// the go command that will build the project is the source of truth, so a
// package a newer Go adds is covered too. Without a go command the check is
// skipped; the project can't be built then anyway. Tests replace it.
var stdPackages = func() (map[string]bool, error) {
	out, err := exec.Command("go", "list", "std").Output()
	if err != nil {
		return nil, err
	}
	std := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		std[line] = true
	}
	return std, nil
}

// project is what init needs to know about a new tool.
type project struct {
	Tool, Module string
	// Version is the zoidberg version to require, or "" to leave the choice
	// to go mod tidy.
	Version string
	// Replace, when set, is a zoidberg checkout to build against instead of
	// a published version.
	Replace string
	// Private is the repositories of the tool's private modules, from
	// privateRepos.
	Private []string
}

// initProject creates a new tool project in dir, which must be missing or
// empty.
func initProject(dir string, p project) error {
	if err := checkName("tool", p.Tool); err != nil {
		if strings.Contains(p.Tool, "/") {
			dir := strings.TrimRight(p.Tool, "/")
			last := path.Base(dir)
			switch {
			case strings.HasPrefix(p.Tool, ".") || strings.HasPrefix(p.Tool, "/"):
				// A directory: init makes ./<tool> itself.
				if nameRE.MatchString(last) {
					return fmt.Errorf("%w; the tool's name is one word, and init creates ./%s itself: zoidberg init %s", err, last, last)
				}
				return fmt.Errorf("%w; the tool's name is one word, such as ops, and init creates ./ops itself: zoidberg init ops", err)
			case nameRE.MatchString(last):
				// A module path where the tool's name goes.
				return fmt.Errorf("%w; the tool's name is one word, and a module path goes after --module: zoidberg init %s --module %s", err, last, dir)
			}
			return fmt.Errorf("%w; the tool's name is one word, such as ops, and a module path goes after --module: zoidberg init ops --module %s", err, dir)
		}
		return err
	}
	if p.Module == "" || strings.ContainsAny(p.Module, " \t\n\"'`") {
		return fmt.Errorf("module path %q: use a path such as example.com/%s", p.Module, p.Tool)
	}
	if reservedModules[p.Module] {
		return fmt.Errorf("module path %q is a name the go command reserves (see go help packages), so go build and go test would refuse it; give a module path, such as --module example.com/%s", p.Module, p.Tool)
	}
	if first, _, _ := strings.Cut(p.Module, "/"); !strings.Contains(first, ".") {
		// The go command looks for a path without a dot in the standard
		// library too, so a module named log finds two packages log.
		if std, err := stdPackages(); err == nil && std[p.Module] {
			return fmt.Errorf("module path %q is a standard library package, so go build would find two packages %s and refuse both; give a module path, such as --module example.com/%s", p.Module, p.Module, p.Tool)
		}
	}
	if p.Replace != "" {
		abs, err := filepath.Abs(p.Replace)
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(abs, "cli", "cli.go")); err != nil {
			return fmt.Errorf("%s is not a zoidberg checkout", p.Replace)
		}
		// A replaced module still needs a require; its version isn't used.
		p.Replace, p.Version = abs, "v0.0.0"
	}
	switch entries, err := os.ReadDir(dir); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case len(entries) > 0:
		return fmt.Errorf("%s is not empty; choose a new directory", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	data := struct {
		project
		Go, Zoidberg string
	}{p, goVersion, modulePath}
	files := map[string]*template.Template{"go.mod": goModTmpl, "main.go": mainTmpl, "main_test.go": mainTestTmpl, "todo.go": todoTmpl}
	for name, tmpl := range files {
		if err := render(filepath.Join(dir, name), tmpl, data); err != nil {
			return err
		}
	}
	if err := writeRegistry(dir, nil); err != nil {
		return err
	}
	// The docs of a tool with no actions yet, from the same generator the
	// tool's own `docs` command uses.
	var doc bytes.Buffer
	root := cli.New(p.Tool)
	root.SetOut(&doc)
	root.SetArgs([]string{"docs"})
	if err := root.Execute(); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "DOCS.md"), doc.Bytes(), 0o644); err != nil {
		return err
	}
	if err := writeCI(dir, p.Tool, p.Private); err != nil {
		return err
	}
	return writeRelease(dir, p.Tool, p.Private)
}

// newAction adds a stub action to the project in dir and rewrites its
// registry. It returns the stub's file name, and whether that file already
// existed and was only missing from the registry.
func newAction(dir string, a action) (string, bool, error) {
	if err := checkAction(a); err != nil {
		return "", false, err
	}
	reg, err := os.ReadFile(filepath.Join(dir, registry))
	if err != nil {
		return "", false, fmt.Errorf("no %s in %s; run zoidberg new inside a project made by zoidberg init", registry, dir)
	}
	actions, err := scan(dir)
	if err != nil {
		return "", false, err
	}
	a.File = strings.ReplaceAll(a.path(), " ", "_") + "_action.go"
	for _, b := range actions {
		switch {
		case b.path() == a.path() && bytes.Contains(reg, []byte("\t"+a.Func()+"(),")):
			return "", false, fmt.Errorf("%s already exists, in %s", a.path(), b.File)
		case b.path() == a.path():
			// Its file was written but the registry wasn't, for example
			// because another zoidberg new rewrote it at the same time.
			return b.File, true, writeRegistry(dir, actions)
		case b.Func() == a.Func():
			return "", false, fmt.Errorf("%s and %s (in %s) would have the same Go function name %s; choose another name",
				a.path(), b.path(), b.File, a.Func())
		}
	}

	// Write the stub only if no file has its name.
	var src bytes.Buffer
	tmpl := stubTmpl
	if a.Runbook != nil {
		tmpl = runbookTmpl
	}
	if a.Script != nil {
		src.WriteString(a.scriptFile())
	} else if err := tmpl.Execute(&src, a); err != nil {
		return "", false, err
	}
	out, err := format.Source(src.Bytes())
	if err != nil {
		return "", false, err
	}
	stub := filepath.Join(dir, a.File)
	f, err := os.OpenFile(stub, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", false, err
	}
	_, err = f.Write(out)
	if err := errors.Join(err, f.Close()); err != nil {
		os.Remove(stub)
		return "", false, err
	}

	// Scan again, so the registry also gets actions that another zoidberg
	// new added meanwhile. Without the registry the stub is useless: remove
	// it, so running the same command again starts over.
	if actions, err = scan(dir); err == nil {
		err = writeRegistry(dir, actions)
	}
	if err != nil {
		os.Remove(stub)
		return "", false, err
	}
	return a.File, false, nil
}

// scan reads the marker line of every action file in dir.
func scan(dir string) ([]action, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	var actions []action
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 2*maxRunbookBytes) // an imported step can be one long line
		for sc.Scan() {
			rest, ok := strings.CutPrefix(sc.Text(), marker)
			if !ok {
				continue
			}
			name := filepath.Base(file)
			fields := strings.Fields(rest)
			if len(fields) != 3 {
				f.Close()
				return nil, fmt.Errorf("%s: %q should name a system, a resource and an action", name, sc.Text())
			}
			a := action{System: fields[0], Resource: fields[1], Name: fields[2], File: name}
			if err := checkAction(a); err != nil {
				f.Close()
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			actions = append(actions, a)
		}
		err = errors.Join(sc.Err(), f.Close())
		if err != nil {
			return nil, err
		}
	}
	return actions, nil
}

type resourceGroup struct {
	System, Name string
	Actions      []action
}

type systemGroup struct {
	Name      string
	Resources []*resourceGroup
}

// writeRegistry writes registry.go: every action, grouped into systems and
// resources, in name order.
func writeRegistry(dir string, actions []action) error {
	slices.SortFunc(actions, func(a, b action) int { return strings.Compare(a.path(), b.path()) })
	var systems []*systemGroup
	for _, a := range actions {
		if len(systems) == 0 || systems[len(systems)-1].Name != a.System {
			systems = append(systems, &systemGroup{Name: a.System})
		}
		sys := systems[len(systems)-1]
		if len(sys.Resources) == 0 || sys.Resources[len(sys.Resources)-1].Name != a.Resource {
			sys.Resources = append(sys.Resources, &resourceGroup{System: a.System, Name: a.Resource})
		}
		res := sys.Resources[len(sys.Resources)-1]
		res.Actions = append(res.Actions, a)
	}
	return render(filepath.Join(dir, registry), registryTmpl, systems)
}

// render executes tmpl and writes the result, gofmt'd when it is Go.
func render(file string, tmpl *template.Template, data any) error {
	var b bytes.Buffer
	if err := tmpl.Execute(&b, data); err != nil {
		return err
	}
	out := b.Bytes()
	if strings.HasSuffix(file, ".go") {
		var err error
		if out, err = format.Source(out); err != nil {
			return fmt.Errorf("format %s: %w", filepath.Base(file), err)
		}
	}
	return os.WriteFile(file, out, 0o644)
}

var goModTmpl = template.Must(template.New("go.mod").Parse(`module {{.Module}}

go {{.Go}}
{{- if .Version}}

require {{.Zoidberg}} {{.Version}}
{{- end}}
{{- if .Replace}}

replace {{.Zoidberg}} => {{printf "%q" .Replace}}
{{- end}}
`))

var mainTmpl = template.Must(template.New("main.go").Parse(`// Command {{.Tool}} runs its processes as commands:
//
//	{{.Tool}} <system> <resource> <action> [--dry-run] [--resume]
//
// Add an action with: zoidberg new <system> <resource> <action>
package main

import (
	"os"

	"{{.Zoidberg}}/cli"
)

const name = "{{.Tool}}"

// descriptions holds the --help and DOCS.md text for systems, keyed by name
// ("app"), and for resources, keyed by system and resource ("app backup").
// zoidberg never edits this file.
var descriptions = map[string]string{}

func main() {
	os.Exit(cli.ExitCode(cli.New(name, systems()...).Execute()))
}
`))

var mainTestTmpl = template.Must(template.New("main_test.go").Parse(`package main

import (
	"io"
	"testing"

	"{{.Zoidberg}}/cli"
)

// TestDocs fails when DOCS.md no longer matches the code. To update it:
// go run . docs > DOCS.md
func TestDocs(t *testing.T) {
	root := cli.New(name, systems()...)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard) // the test reports the error
	root.SetArgs([]string{"docs", "--check", "DOCS.md"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Error(err)
	}
}
`))

var todoTmpl = template.Must(template.New("todo.go").Parse(`package main

import (
	"context"
	"fmt"

	"{{.Zoidberg}}/engine"
)

// todo stands in for steps that aren't written yet. Its check never passes
// and applying it fails, so an unfinished action can't succeed.
func todo(action string) engine.Step { return todoStep{action} }

type todoStep struct{ action string }

func (todoStep) Name() string { return "todo" }

func (todoStep) Check(context.Context, *engine.Env) (bool, error) { return false, nil }

func (s todoStep) Apply(context.Context, *engine.Env) error {
	return fmt.Errorf("%s is not implemented yet", s.action)
}
`))

var stubTmpl = template.Must(template.New("stub").Parse(`package main

import (
	"` + modulePath + `/cli"
	"` + modulePath + `/engine"
)

` + marker + `{{.System}} {{.Resource}} {{.Name}}

// {{.Func}} is the {{.System}} {{.Resource}} {{.Name}} action. Replace the
// todo step with the process's steps; each one's check runs before its apply.
// A step you can't automate yet can be an engine.Manual: the run shows its
// instruction and waits for the operator to say it's done.
func {{.Func}}() cli.Action {
	return cli.Action{
		Name:  "{{.Name}}",
		Short: "TODO: say what this action does",
		Steps: []engine.Step{
			todo("{{.System}} {{.Resource}} {{.Name}}"),
		},
	}
}
`))

var registryTmpl = template.Must(template.New("registry.go").Parse(`// Code generated by zoidberg new. DO NOT EDIT.

// zoidberg new rewrites this file from the "` + marker + `" lines in
// this directory, so edits here are lost. To remove an action, delete its
// file and its entry below.

package main

import "` + modulePath + `/cli"

func systems() []cli.System {
{{- if not .}}
	return nil
{{- else}}
	return []cli.System{
	{{- range .}}
		{
			Name:  "{{.Name}}",
			Short: descriptions["{{.Name}}"],
			Resources: []cli.Resource{
			{{- range .Resources}}
				{
					Name:  "{{.Name}}",
					Short: descriptions["{{.System}} {{.Name}}"],
					Actions: []cli.Action{
					{{- range .Actions}}
						{{.Func}}(),
					{{- end}}
					},
				},
			{{- end}}
			},
		},
	{{- end}}
	}
{{- end}}
}
`))
