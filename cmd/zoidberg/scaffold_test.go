package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestCheckAction(t *testing.T) {
	tests := []struct {
		a    action
		want string // "" for valid
	}{
		{action{System: "app", Resource: "backup", Name: "run"}, ""},
		{action{System: "db2", Resource: "set-password", Name: "run-now-1"}, ""},
		{action{System: "app", Resource: "docs", Name: "config"}, ""}, // reserved only at other levels
		{action{System: "", Resource: "r", Name: "a"}, `system name ""`},
		{action{System: "App", Resource: "r", Name: "a"}, `system name "App"`},
		{action{System: "1app", Resource: "r", Name: "a"}, `system name "1app"`},
		{action{System: "s", Resource: "a_b", Name: "a"}, `resource name "a_b"`},
		{action{System: "s", Resource: "r", Name: "a--b"}, `action name "a--b"`},
		{action{System: "s", Resource: "r", Name: "a-"}, `action name "a-"`},
		{action{System: "s", Resource: "r", Name: "x y"}, `action name "x y"`},
		{action{System: "help", Resource: "r", Name: "a"}, `system name "help" is reserved`},
		{action{System: "completion", Resource: "r", Name: "a"}, `system name "completion" is reserved`},
		{action{System: "docs", Resource: "r", Name: "a"}, `system name "docs" is reserved`},
		{action{System: "runs", Resource: "r", Name: "a"}, `system name "runs" is reserved`},
		{action{System: "check", Resource: "r", Name: "a"}, `system name "check" is reserved`},
		{action{System: "plan", Resource: "r", Name: "a"}, `system name "plan" is reserved`},
		{action{System: "apply", Resource: "r", Name: "a"}, `system name "apply" is reserved`},
		{action{System: "lint", Resource: "r", Name: "a"}, `system name "lint" is reserved`},
		{action{System: "rot", Resource: "r", Name: "a"}, `system name "rot" is reserved`},
		{action{System: "rehearse", Resource: "r", Name: "a"}, `system name "rehearse" is reserved`},
		{action{System: "rules", Resource: "r", Name: "a"}, `system name "rules" is reserved`},
		{action{System: "s", Resource: "config", Name: "a"}, `resource name "config" is reserved`},
	}
	for _, tt := range tests {
		err := checkAction(tt.a)
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%s: %v", tt.a.path(), err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%q: err = %v, want %q", tt.a.path(), err, tt.want)
		}
	}
}

func TestFunc(t *testing.T) {
	a := action{System: "db", Resource: "set-password", Name: "run-2"}
	if got := a.Func(); got != "dbSetPasswordRun2" {
		t.Errorf("Func = %q", got)
	}
}

func TestGoVersionMatchesGoMod(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mod), "\ngo "+goVersion+"\n") {
		t.Errorf("goVersion %s isn't the go line of zoidberg's go.mod", goVersion)
	}
}

func TestInitProject(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Version: "v1.2.3"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"go.mod", "main.go", "main_test.go", "todo.go", "registry.go", "DOCS.md"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
	mod := read(t, dir, "go.mod")
	for _, want := range []string{"module example.com/ops\n", "go " + goVersion + "\n", "require github.com/TheLoomLabs/zoidberg v1.2.3\n"} {
		if !strings.Contains(mod, want) {
			t.Errorf("go.mod:\n%s\nwant %q", mod, want)
		}
	}
	if doc := read(t, dir, "DOCS.md"); !strings.HasPrefix(doc, "# ops\n") {
		t.Errorf("DOCS.md:\n%s", doc)
	}
	if reg := read(t, dir, "registry.go"); !strings.Contains(reg, "return nil") {
		t.Errorf("empty registry:\n%s", reg)
	}

	// No version: go mod tidy chooses it.
	dir2 := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir2, project{Tool: "ops", Module: "ops"}); err != nil {
		t.Fatal(err)
	}
	if mod := read(t, dir2, "go.mod"); strings.Contains(mod, "require") {
		t.Errorf("go.mod without a version:\n%s", mod)
	}
}

func TestInitReplace(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "ops", Version: "v1.2.3", Replace: "../.."}); err != nil {
		t.Fatal(err)
	}
	mod := read(t, dir, "go.mod")
	for _, want := range []string{"require github.com/TheLoomLabs/zoidberg v0.0.0\n", "replace github.com/TheLoomLabs/zoidberg => \"" + repo + "\"\n"} {
		if !strings.Contains(mod, want) {
			t.Errorf("go.mod:\n%s\nwant %q", mod, want)
		}
	}
	err = initProject(filepath.Join(t.TempDir(), "ops"), project{Tool: "ops", Module: "ops", Replace: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "is not a zoidberg checkout") {
		t.Errorf("replace with a non-checkout: err = %v", err)
	}
}

func TestInitRefuses(t *testing.T) {
	nonEmpty := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonEmpty, "keep"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, dir, tool, module, want string }{
		{"non-empty dir", nonEmpty, "ops", "ops", "is not empty"},
		{"bad tool name", filepath.Join(t.TempDir(), "x"), "Ops", "ops", `tool name "Ops"`},
		{"bad module", filepath.Join(t.TempDir(), "x"), "ops", "a b", `module path "a b"`},
		{"empty module", filepath.Join(t.TempDir(), "x"), "ops", "", `module path ""`},
		{"reserved module", filepath.Join(t.TempDir(), "x"), "tool", "tool", `module path "tool" is a name the go command reserves`},
		{"reserved module, other tool", filepath.Join(t.TempDir(), "x"), "ops", "std", "--module example.com/ops"},
		{"std package", filepath.Join(t.TempDir(), "x"), "log", "log", `module path "log" is a standard library package`},
		{"std package path", filepath.Join(t.TempDir(), "x"), "ops", "net/http", "--module example.com/ops"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := initProject(tt.dir, project{Tool: tt.tool, Module: tt.module})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
	if got := read(t, nonEmpty, "keep"); got != "mine" {
		t.Errorf("existing file changed to %q", got)
	}
	if entries, _ := os.ReadDir(nonEmpty); len(entries) != 1 {
		t.Errorf("init wrote into a non-empty dir: %d entries", len(entries))
	}

	// An empty directory is fine.
	if err := initProject(t.TempDir(), project{Tool: "ops", Module: "ops"}); err != nil {
		t.Errorf("empty dir: %v", err)
	}
}

func TestNewAction(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "ops"}); err != nil {
		t.Fatal(err)
	}
	addTo := func(s, r, a string) (string, error) {
		return add(dir, action{System: s, Resource: r, Name: a})
	}
	for _, a := range [][3]string{{"db", "dump", "create"}, {"app", "backup", "run"}, {"app", "backup", "verify"}, {"app", "logs", "rotate"}} {
		if _, err := addTo(a[0], a[1], a[2]); err != nil {
			t.Fatal(err)
		}
	}
	file, err := addTo("app", "set-up", "now")
	if err != nil || file != "app_set-up_now_action.go" {
		t.Fatalf("file = %q, %v", file, err)
	}
	stub := read(t, dir, file)
	for _, want := range []string{marker + "app set-up now\n", "func appSetUpNow() cli.Action {", `Name:  "now",`, `todo("app set-up now"),`} {
		if !strings.Contains(stub, want) {
			t.Errorf("stub:\n%s\nwant %q", stub, want)
		}
	}

	// Actions merge into one tree per system and resource, in name order.
	reg := read(t, dir, "registry.go")
	order := []string{`Name:  "app"`, `Name:  "backup"`, "appBackupRun()", "appBackupVerify()",
		`Name:  "logs"`, "appLogsRotate()", `Name:  "set-up"`, "appSetUpNow()", `Name:  "db"`, "dbDumpCreate()"}
	last := -1
	for _, s := range order {
		i := strings.Index(reg, s)
		if i < last {
			t.Fatalf("registry: %q missing or out of order:\n%s", s, reg)
		}
		last = i
	}
	if n := strings.Count(reg, `Name:  "app"`); n != 1 {
		t.Errorf("system app appears %d times", n)
	}

	// A hand edit to the registry is replaced by the next new.
	if err := os.WriteFile(filepath.Join(dir, "registry.go"), []byte("hand edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := addTo("app", "logs", "ship"); err != nil {
		t.Fatal(err)
	}
	if reg := read(t, dir, "registry.go"); !strings.Contains(reg, "appLogsShip()") || !strings.Contains(reg, "dbDumpCreate()") {
		t.Errorf("regenerated registry:\n%s", reg)
	}
}

func TestNewActionRefuses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "ops"}); err != nil {
		t.Fatal(err)
	}
	if _, err := add(dir, action{System: "app", Resource: "backup", Name: "run"}); err != nil {
		t.Fatal(err)
	}
	// A file in the way, without a marker line.
	taken := filepath.Join(dir, "app_backup_verify_action.go")
	if err := os.WriteFile(taken, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stub := read(t, dir, "app_backup_run_action.go")
	reg := read(t, dir, "registry.go")

	tests := []struct {
		name string
		dir  string
		a    action
		want string
	}{
		{"existing action", dir, action{System: "app", Resource: "backup", Name: "run"}, "app backup run already exists, in app_backup_run_action.go"},
		{"file in the way", dir, action{System: "app", Resource: "backup", Name: "verify"}, "file exists"},
		{"bad name", dir, action{System: "help", Resource: "r", Name: "a"}, `system name "help" is reserved`},
		{"not a project", t.TempDir(), action{System: "a", Resource: "b", Name: "c"}, "no registry.go in"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := add(tt.dir, tt.a)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
	if read(t, dir, "app_backup_run_action.go") != stub || read(t, dir, "registry.go") != reg {
		t.Error("a refused new changed the project")
	}
	if got := read(t, dir, "app_backup_verify_action.go"); got != "package main\n" {
		t.Errorf("file in the way was overwritten: %q", got)
	}

	// "app backup-run x" and "app-backup run x" both map to appBackupRunX.
	if _, err := add(dir, action{System: "app", Resource: "backup-run", Name: "x"}); err != nil {
		t.Fatal(err)
	}
	_, err := add(dir, action{System: "app-backup", Resource: "run", Name: "x"})
	if err == nil || !strings.Contains(err.Error(), "same Go function name appBackupRunX") {
		t.Errorf("Go name clash: err = %v", err)
	}
}

func TestScanRejectsBadMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "ops"}); err != nil {
		t.Fatal(err)
	}
	for content, want := range map[string]string{
		"package main\n\n" + marker + "app backup\n":      "should name a system, a resource and an action",
		"package main\n\n" + marker + "help backup run\n": `system name "help" is reserved`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := add(dir, action{System: "a", Resource: "b", Name: "c"})
		if err == nil || !strings.Contains(err.Error(), "x.go: ") || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want x.go and %q", err, want)
		}
	}
}

// add is newAction for tests that don't care whether the file existed.
func add(dir string, a action) (string, error) {
	file, _, err := newAction(dir, a)
	return file, err
}

// TestNewRegistersExisting covers an action file the registry lacks, as when
// two zoidberg new runs rewrite the registry at once.
func TestNewRegistersExisting(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "ops"}); err != nil {
		t.Fatal(err)
	}
	a := action{System: "app", Resource: "backup", Name: "run"}
	if _, err := add(dir, a); err != nil {
		t.Fatal(err)
	}
	stub := read(t, dir, "app_backup_run_action.go")
	if err := writeRegistry(dir, nil); err != nil { // lose it from the registry
		t.Fatal(err)
	}

	file, existing, err := newAction(dir, a)
	if err != nil || !existing || file != "app_backup_run_action.go" {
		t.Fatalf("newAction = %q, %v, %v; want the existing file", file, existing, err)
	}
	if reg := read(t, dir, "registry.go"); !strings.Contains(reg, "appBackupRun(),") {
		t.Errorf("registry:\n%s", reg)
	}
	if read(t, dir, "app_backup_run_action.go") != stub {
		t.Error("the existing file changed")
	}
	// Now it is registered, so the same command refuses.
	if _, err := add(dir, a); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("err = %v, want already exists", err)
	}
	// A registered action whose Go name ends another's isn't mistaken for it.
	if _, err := add(dir, action{System: "myapp", Resource: "backup", Name: "run"}); err != nil {
		t.Fatal(err)
	}
	if err := writeRegistry(dir, []action{{System: "myapp", Resource: "backup", Name: "run"}}); err != nil {
		t.Fatal(err)
	}
	if _, existing, err := newAction(dir, a); err != nil || !existing {
		t.Errorf("with only myapp registered: existing = %v, err = %v", existing, err)
	}
}

func TestNewRemovesStubWhenRegistryFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write a read-only file")
	}
	dir := filepath.Join(t.TempDir(), "ops")
	if err := initProject(dir, project{Tool: "ops", Module: "ops"}); err != nil {
		t.Fatal(err)
	}
	reg := filepath.Join(dir, "registry.go")
	if err := os.Chmod(reg, 0o444); err != nil {
		t.Fatal(err)
	}
	a := action{System: "app", Resource: "backup", Name: "run"}
	if _, err := add(dir, a); err == nil {
		t.Fatal("new succeeded with a read-only registry")
	}
	if _, err := os.Stat(filepath.Join(dir, "app_backup_run_action.go")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stub left behind: %v", err)
	}
	// Once the registry is writable, the same command works.
	if err := os.Chmod(reg, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := add(dir, a); err != nil {
		t.Errorf("retry: %v", err)
	}
	if !strings.Contains(read(t, dir, "registry.go"), "appBackupRun(),") {
		t.Error("retry didn't register the action")
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestVersion covers the two ways a binary knows its version: a release
// build has the tag set by the linker; a test binary, like any build from a
// checkout, has no module Sum, so init leaves the version to go mod tidy.
func TestVersion(t *testing.T) {
	if got := version(); got != "" {
		t.Errorf("version() from a checkout = %q, want empty", got)
	}
	if got := displayVersion(); got == "" {
		t.Error("displayVersion() from a checkout is empty")
	}

	old := releaseTag
	t.Cleanup(func() { releaseTag = old })
	releaseTag = "v1.2.3"
	if got := version(); got != "v1.2.3" {
		t.Errorf("version() of a release = %q, want v1.2.3", got)
	}
	var out strings.Builder
	cmd := command()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--version"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "zoidberg version v1.2.3\n" {
		t.Errorf("--version printed %q", got)
	}

	t.Chdir(t.TempDir())
	if err := initProject("ops", project{Tool: "ops", Module: "ops", Version: version()}); err != nil {
		t.Fatal(err)
	}
	mod, err := os.ReadFile(filepath.Join("ops", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mod), modulePath+" v1.2.3") {
		t.Errorf("go.mod doesn't require the release version:\n%s", mod)
	}
}

// TestReservedModulesMatchGo checks reservedModules against the go command:
// a module with one of those names fails go test, and a module with another
// dotless name, or a path that only starts with a reserved one, passes.
func TestReservedModulesMatchGo(t *testing.T) {
	try := func(module string) error {
		dir := t.TempDir()
		files := map[string]string{
			"go.mod":       "module " + module + "\n\ngo 1.24\n",
			"main.go":      "package main\n\nfunc main() {}\n",
			"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestNothing(t *testing.T) {}\n",
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("go", "test", ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return nil
	}
	for name := range reservedModules {
		if err := try(name); err == nil {
			t.Errorf("module %q works with go test; it needn't be refused", name)
		}
	}
	// A module named after a standard library package finds two of it.
	if err := try("log"); err == nil {
		t.Error(`module "log" works with go test; init needn't refuse std package names`)
	}
	for _, name := range []string{"ops", "tool/ops"} {
		if err := try(name); err != nil {
			t.Errorf("module %q: %v", name, err)
		}
	}
}

// stdPackages asks the go command, so it knows a package as soon as the
// toolchain has it.
func TestStdPackages(t *testing.T) {
	std, err := stdPackages()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"log", "time", "net/http", "iter"} {
		if !std[path] {
			t.Errorf("%s is missing", path)
		}
	}
	if std["ops"] || std["example.com/log"] {
		t.Error("a non-std path is listed")
	}
}

// A module path with a dot in its first element is never std, so init
// doesn't even ask the go command.
func TestStdCheckOnlyForDotless(t *testing.T) {
	asked := 0
	old := stdPackages
	stdPackages = func() (map[string]bool, error) { asked++; return map[string]bool{"log": true}, nil }
	t.Cleanup(func() { stdPackages = old })
	if err := initProject(filepath.Join(t.TempDir(), "x"), project{Tool: "log", Module: "example.com/log"}); err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Errorf("asked the go command %d times for a dotted path", asked)
	}
	if err := initProject(filepath.Join(t.TempDir(), "y"), project{Tool: "log", Module: "log"}); err == nil || asked != 1 {
		t.Errorf("err = %v, asked %d", err, asked)
	}
}

// A module path typed where the tool's name goes is refused with what to
// type instead.
func TestInitModulePathAsToolName(t *testing.T) {
	for _, c := range []struct{ tool, want string }{
		{"example.com/ops", "zoidberg init ops --module example.com/ops"},
		{"github.com/acme/ops/", "zoidberg init ops --module github.com/acme/ops"},
		{"example.com/Ops", "zoidberg init ops --module example.com/Ops"},
		{"example.com/o_ps", "zoidberg init ops --module example.com/o_ps"},
	} {
		dir := filepath.Join(t.TempDir(), "x")
		err := initProject(dir, project{Tool: c.tool, Module: c.tool})
		if err == nil || !strings.Contains(err.Error(), "tool name") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("init %s: err = %v, want a hint %q", c.tool, err, c.want)
		}
		if _, statErr := os.Stat(dir); statErr == nil {
			t.Errorf("init %s created %s", c.tool, dir)
		}
	}
	// A directory path isn't a module path: init makes ./ops itself.
	for _, c := range []struct{ tool, want string }{
		{"./ops", "zoidberg init ops"},
		{"../work/ops", "zoidberg init ops"},
		{"/tmp/ops", "zoidberg init ops"},
		{"./Ops", "zoidberg init ops"},
	} {
		err := initProject(filepath.Join(t.TempDir(), "x"), project{Tool: c.tool, Module: c.tool})
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "--module") {
			t.Errorf("init %s: err = %v, want the hint %q and no --module", c.tool, err, c.want)
		}
	}
	// A name that is bad for another reason has no module path hint.
	if err := initProject(filepath.Join(t.TempDir(), "x"), project{Tool: "Ops", Module: "Ops"}); err == nil || strings.Contains(err.Error(), "--module") {
		t.Errorf("init Ops: err = %v", err)
	}
}

// registers says whether a tool with this system is accepted.
func registers(sys cli.System) (ok bool) {
	defer func() { ok = recover() == nil }()
	cli.New("tool", sys)
	return true
}

// The reference lists the names a tool's systems and resources can't have: the ones zoidberg
// new refuses, which are the ones the tool's registration refuses.
func TestReservedNamesAreDocumentedAndReal(t *testing.T) {
	doc, err := os.ReadFile("../../docs/reference/commands.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(doc), "## Names a tool can't use")
	section, _, _ = strings.Cut(section, "\n## ")
	tool := func(system, resource string) cli.System {
		act := cli.Action{Name: "a", Steps: []engine.Step{&fakeStepForReserved{}}}
		return cli.System{Name: system, Resources: []cli.Resource{{Name: resource, Actions: []cli.Action{act}}}}
	}
	if !registers(tool("fine", "things")) {
		t.Fatal("the control tool is refused: the test proves nothing")
	}
	for kind, names := range map[string][]string{"system": reservedSystems, "resource": reservedResources} {
		var line string
		for l := range strings.Lines(section) {
			if strings.Contains(l, "A **"+kind+"**") {
				line = l
			}
		}
		for _, name := range names {
			if !strings.Contains(line, "`"+name+"`") {
				t.Errorf("the reference doesn't list the %s name %q:\n%s", kind, name, section)
			}
			sys := tool(name, "things")
			if kind == "resource" {
				sys = tool("fine", name)
			}
			if registers(sys) {
				t.Errorf("a tool with a %s called %q is accepted", kind, name)
			}
		}
	}
}

type fakeStepForReserved struct{}

func (*fakeStepForReserved) Name() string                                     { return "x" }
func (*fakeStepForReserved) Check(context.Context, *engine.Env) (bool, error) { return true, nil }
func (*fakeStepForReserved) Apply(context.Context, *engine.Env) error         { return nil }

// A module path without a dot can't be imported by another module or fetched by go install, so init says so;
// a path with a dot has nothing to say.
func TestInitNotesAModulePathWithNoDot(t *testing.T) {
	initOut := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		cmd := command()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	t.Chdir(t.TempDir())
	// The dot Go wants is in the first element of the path: acme/ops.v2 has none, so it gets the note too.
	for _, tc := range []struct{ tool, module string }{
		{"ops", ""}, {"ops2", "ops2"}, {"ops3", "acme/ops3"}, {"ops4", "acme/ops4.v2"}, {"ops5", "localhost/ops5"},
	} {
		args := []string{"init", tc.tool}
		path := tc.tool
		if tc.module != "" {
			args, path = append(args, "--module", tc.module), tc.module
		}
		out := initOut(args...)
		for _, want := range []string{`the module path "` + path + `" has no dot`, "cd " + tc.tool + " && go mod edit -module github.com/you/" + tc.tool} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: no %q in:\n%s", args, want, out)
			}
		}
	}
	for _, args := range [][]string{{"init", "dotted", "--module", "example.com/dotted"}, {"init", "hub", "--module", "github.com/you/hub"}, {"init", "bare", "--module", "example.com"}} {
		if out := initOut(args...); strings.Contains(out, "has no dot") {
			t.Errorf("%v: a note for a path with a dot:\n%s", args, out)
		}
	}
}
