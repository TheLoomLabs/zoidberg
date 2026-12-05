//go:build integration && (darwin || linux)

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

const e2eScript = `#!/bin/bash
# Put a release in place.
set -eu

cd "$WORK"

# Make the folder.
mkdir -p out
echo x >> counter
cd out

# Needs a file somebody has to provide.
cat "$WORK/needed" > copied
pwd > where
echo "$GREETING $1" > greet
echo "${SECRET_TOKEN:-none}" > token
for n in 1 2; do echo "n$n" >> loop; done
cat <<EOT > heredoc
greeting is $GREETING
EOT
`

// TestScriptEndToEnd makes an action from a script, builds the tool and runs
// it: the steps run in the order and the directory the script had, the values
// are parameters, a secret-looking variable stays in the environment and out of
// the audit log, a failure stops at its step and --resume goes on from there,
// and lint says the steps have no checks. It needs the same setup as
// TestEndToEnd.
func TestScriptEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("release.sh", []byte(e2eScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state := t.TempDir()
	work := t.TempDir()
	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+state, "SECRET_TOKEN=s3cr3t-value")
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	cmd := command()
	var made strings.Builder
	cmd.SetOut(&made)
	cmd.SetArgs([]string{"new", "app", "release", "put", "--from", "../release.sh"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"8 steps", "parameters: --work, --greeting, --arg1", "SECRET_TOKEN: looks like a credential, so not a parameter"} {
		if !strings.Contains(made.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, made.String())
		}
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")
	goCmd("vet", ".")

	ops := func(args ...string) (string, int) {
		t.Helper()
		c := exec.Command("./ops", args...)
		c.Env = env
		out, err := c.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		case err != nil:
			t.Fatal(err)
		}
		return string(out), 0
	}
	run := []string{"app", "release", "put", "--work", work, "--greeting", "hello", "--arg1", "world"}

	// lint says every step has no check, and the parameters are required by set -u.
	if out, code := ops("lint"); code != 1 || strings.Count(out, "no check yet: fill in the step's Check") < 8 {
		t.Errorf("lint: exit %d\n%s", code, out)
	}
	if out, code := ops(append([]string{"app", "release", "put"}, "--greeting", "hi")...); code == 0 || !strings.Contains(out, "--work") {
		t.Errorf("a missing parameter: exit %d\n%s", code, out)
	}

	// A dry run changes nothing and says the steps would run.
	if out, code := ops(append(slicesClone(run), "--dry-run")...); code != 0 || !strings.Contains(out, "would-apply") {
		t.Errorf("dry run: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(work, "counter")); err == nil {
		t.Error("a dry run made a file")
	}

	// The run stops at the step whose file is missing: the earlier steps ran.
	out, code := ops(run...)
	if code != 1 || !strings.Contains(out, `step "cat-work-needed-copied"`) && !strings.Contains(out, "cat") {
		t.Fatalf("first run: exit %d\n%s", code, out)
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(work, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if read("counter") != "x\n" {
		t.Errorf("counter %q", read("counter"))
	}
	if _, err := os.Stat(filepath.Join(work, "out", "greet")); err == nil {
		t.Error("a step after the failing one ran")
	}

	// Provide the file and resume: the finished steps are not run again.
	if err := os.WriteFile(filepath.Join(work, "needed"), []byte("from a person\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := ops(append(slicesClone(run), "--resume")...); code != 0 || !strings.Contains(out, "resumed") {
		t.Fatalf("resume: exit %d\n%s", code, out)
	}
	if read("counter") != "x\n" {
		t.Errorf("a finished step ran again: counter %q", read("counter"))
	}
	if got := read("out/copied"); got != "from a person\n" {
		t.Errorf("copied %q", got)
	}
	// cd out was carried to the steps below it, and cd "$WORK" to all of them.
	where := strings.TrimSpace(read("out/where"))
	wantDir, _ := filepath.EvalSymlinks(filepath.Join(work, "out"))
	if gotDir, _ := filepath.EvalSymlinks(where); gotDir != wantDir {
		t.Errorf("pwd %q, want %q", where, wantDir)
	}
	if read("out/greet") != "hello world\n" {
		t.Errorf("greet %q", read("out/greet"))
	}
	if read("out/token") != "s3cr3t-value\n" {
		t.Errorf("the secret-looking variable didn't reach the script from the environment: %q", read("out/token"))
	}
	if read("out/loop") != "n1\nn2\n" || read("out/heredoc") != "greeting is hello\n" {
		t.Errorf("a block or here-document: %q %q", read("out/loop"), read("out/heredoc"))
	}

	// The audit log has the parameters, and not the secret.
	audit, err := os.ReadFile(filepath.Join(state, "ops", "app", "release", "put"))
	if err == nil {
		_ = audit
	}
	var all strings.Builder
	filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			all.Write(b)
		}
		return nil
	})
	if strings.Contains(all.String(), "s3cr3t-value") {
		t.Error("the secret is in the audit log or state")
	}
	if !strings.Contains(all.String(), `"greeting":"hello"`) {
		t.Errorf("the audit log lacks the parameters:\n%s", all.String())
	}
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

const e2eCheckScript = `#!/bin/bash
# Put a file in place.
set -eu
DIR="$WORK/out"

# Make the folder.
mkdir -p "$DIR"

# Write the file.
echo hi > "$DIR/file"

# Needs a file that somebody provides.
[ -f "$DIR/provided" ] || { echo "no provided file in $DIR" >&2; exit 4; }
`

// TestScriptCheckEndToEnd fills in the Check of an imported step, in bash, as the guide says, with a
// variable the script set; builds the tool and runs it: a dry run says the step with the check
// is done once its work is, and a step that fails says what the script said and where, not the
// generated shell.
func TestScriptCheckEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("put.sh", []byte(e2eCheckScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state, work := t.TempDir(), t.TempDir()
	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+state)
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	cmd := command()
	cmd.SetOut(new(strings.Builder))
	cmd.SetArgs([]string{"new", "app", "release", "put", "--from", "../put.sh"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	// What the guide says to do: fill in the Check next to the command, in bash, with the script's variable.
	file := "app_release_put_action.go"
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	const todo = "Check: ``, // TODO: shell that exits 0 when this step's work is already done"
	fields := strings.Count(string(src), todo)
	if fields != 3 {
		t.Fatalf("%d checks to fill in in:\n%s", fields, src)
	}
	filled := strings.Replace(string(src), todo, "Check: `test -d \"$DIR\"`,", 1) // the first step: make the folder
	if err := os.WriteFile(file, []byte(filled), 0o644); err != nil {
		t.Fatal(err)
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")
	goCmd("vet", ".")

	ops := func(args ...string) (string, int) {
		t.Helper()
		c := exec.Command("./ops", args...)
		c.Env = env
		out, err := c.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		case err != nil:
			t.Fatal(err)
		}
		return string(out), 0
	}
	run := []string{"app", "release", "put", "--work", work}

	// The step's description, from the comment above it, is in the tool's docs.
	if docs, code := ops("docs"); code != 0 || !strings.Contains(docs, "Make the folder.") {
		t.Errorf("docs: exit %d, no description of the step:\n%s", code, docs)
	}

	// Before: the folder is not there, so the step would run. After a run: it is done.
	if out, code := ops(append(slicesClone(run), "--dry-run")...); code != 0 || !strings.Contains(out, "would-apply make-folder") {
		t.Fatalf("dry run: exit %d\n%s", code, out)
	}
	out, code := ops(run...)
	// The step that needs a file nobody provided fails, saying what the script said and where.
	if code != 1 || !strings.Contains(out, "no provided file in "+work) || !strings.Contains(out, "put.sh line 13, exit status 4") {
		t.Fatalf("run: exit %d\n%s", code, out)
	}
	// The error line has the script's words and where they are from, and none of the generated shell.
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "Error:") {
			for _, generated := range []string{"set -eu", "export ", "bash -c", "$DIR"} {
				if strings.Contains(line, generated) {
					t.Errorf("the failure carries the generated shell (%q): %s", generated, line)
				}
			}
		}
	}
	if _, err := os.Stat(filepath.Join(work, "out", "file")); err != nil {
		t.Errorf("the steps before the failing one ran: %v", err)
	}
	// The check ran with the script's variable: now that the folder is there, a dry run
	// of a new run says the step is done.
	out, code = ops(append(slicesClone(run), "--dry-run")...)
	if code != 0 || !strings.Contains(out, "would-skip  make-folder") || !strings.Contains(out, "would-apply write-file") {
		t.Errorf("a dry run after: exit %d\n%s", code, out)
	}
}

// TestScriptReservedFlagNamesEndToEnd imports a script that reads a variable named like every flag
// an action takes ($TARGET, $REASON, $DRY_RUN, ...), builds the tool and starts it: it must not
// panic at registration, each variable gets a parameter of its own (--target-name), and the script
// sees the values.
func TestScriptReservedFlagNamesEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	reserved := cli.ReservedFlagNames()
	var script strings.Builder
	script.WriteString("#!/bin/bash\n")
	for _, flag := range reserved {
		v := strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
		fmt.Fprintf(&script, "echo \"%s=$%s\" >> \"$OUT\"\n", v, v)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("names.sh", []byte(script.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state, out := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+state)
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = env
		if o, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, o)
		}
	}
	cmd := command()
	var made strings.Builder
	cmd.SetOut(&made)
	cmd.SetArgs([]string{"new", "app", "rel", "put", "--from", "../names.sh", "--notes"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(made.String(), "the variable TARGET is the parameter --target-name, since --target is a flag every action has") {
		t.Errorf("the import doesn't say a flag was renamed:\n%s", made.String())
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")
	ops := func(args ...string) (string, int) {
		t.Helper()
		c := exec.Command("./ops", args...)
		c.Env = env
		o, err := c.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			return string(o), exit.ExitCode()
		case err != nil:
			t.Fatal(err)
		}
		return string(o), 0
	}
	// The tool starts: no panic at registration, in the tool's help, an action's help and lint.
	for _, args := range [][]string{{"--help"}, {"app", "rel", "put", "--help"}} {
		if o, code := ops(args...); code != 0 || strings.Contains(o, "panic") {
			t.Fatalf("ops %s: exit %d\n%s", strings.Join(args, " "), code, o)
		}
	}
	if o, _ := ops("lint"); strings.Contains(o, "panic") {
		t.Fatalf("lint panics:\n%s", o)
	}
	// The script sees the values the renamed parameters were given.
	args := []string{"app", "rel", "put", "--out", out}
	for _, flag := range reserved {
		args = append(args, "--"+flag+"-name", "v-"+flag)
	}
	if o, code := ops(args...); code != 0 {
		t.Fatalf("run: exit %d\n%s", code, o)
	}
	seen, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range reserved {
		want := strings.ToUpper(strings.ReplaceAll(flag, "-", "_")) + "=v-" + flag + "\n"
		if !strings.Contains(string(seen), want) {
			t.Errorf("the script didn't see %q:\n%s", want, seen)
		}
	}
}

const e2eValuesScript = `#!/bin/bash
# Deploy a release to an environment.
set -euo pipefail
ENV="${ENV:-staging}"
VERSION=${VERSION:-latest}

# Make the release folder.
mkdir -p "$WORK/$ENV"

# Record the version.
echo "$VERSION" > "$WORK/$ENV/version"

# Drain traffic: fails unless the load balancer is ready.
if [ -z "${LB_READY:-}" ]; then echo "load balancer not ready (set LB_READY=1)" >&2; exit 1; fi

# Go live.
touch "$WORK/$ENV/live"
`

// TestScriptValuesEndToEnd is the Linux stranger's runbook: a setting with a default
// (ENV="${ENV:-staging}"), one that is a gate (LB_READY), a failure and a resume. The
// settings are options with their defaults; a value from the environment is recorded
// and is the one the step sees; a resume after a fix says what to do and the two ways
// work as it says.
func TestScriptValuesEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("deploy.sh", []byte(e2eValuesScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state, work := t.TempDir(), t.TempDir()
	base := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+state)
	// The shell this test runs in has none of the script's variables.
	var clean []string
	for _, kv := range base {
		if k, _, _ := strings.Cut(kv, "="); k != "ENV" && k != "VERSION" && k != "LB_READY" && k != "WORK" {
			clean = append(clean, kv)
		}
	}
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = clean
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	cmd := command()
	var made strings.Builder
	cmd.SetOut(&made)
	cmd.SetArgs([]string{"new", "app", "release", "put", "--from", "../deploy.sh", "--notes"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"parameters: --env, --version, --work, --lb-ready", "--env has the default staging, --version has the default latest", "then its default: the run records the value the steps get"} {
		if !strings.Contains(made.String(), want) {
			t.Errorf("the import's notes lack %q:\n%s", want, made.String())
		}
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")
	goCmd("vet", ".")

	ops := func(extra []string, args ...string) (string, int) {
		t.Helper()
		c := exec.Command("./ops", args...)
		c.Env = append(slicesClone(clean), extra...)
		out, err := c.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		case err != nil:
			t.Fatal(err)
		}
		return string(out), 0
	}
	put := func(args ...string) []string {
		return append([]string{"app", "release", "put", "--work", work}, args...)
	}
	read := func(file string) string {
		b, err := os.ReadFile(filepath.Join(work, file))
		if err != nil {
			return "(" + err.Error() + ")"
		}
		return strings.TrimSpace(string(b))
	}

	// The settings are options, with their defaults, and say where a value comes from.
	help, code := ops(nil, "app", "release", "put", "--help")
	for _, want := range []string{"--env string", "--version string", "$ENV if it is set, else staging", "$VERSION if it is set, else latest", "$LB_READY if it is set"} {
		if code != 0 || !strings.Contains(help, want) {
			t.Errorf("--help lacks %q (exit %d):\n%s", want, code, help)
		}
	}

	// With nothing given the defaults are what the step sees, and the record says so; the gate fails.
	out, code := ops(nil, put()...)
	if code != 1 || !strings.Contains(out, `with env=staging lb-ready="" version=latest work=`) || !strings.Contains(out, "load balancer not ready (set LB_READY=1) (deploy.sh line 14, exit status 1)") {
		t.Fatalf("a first run: exit %d\n%s", code, out)
	}
	if got := read("staging/version"); got != "latest" {
		t.Errorf("the step saw version %q, the record says latest", got)
	}

	// The hint after a fix by the environment: the run has other values, from which variable, and how to go on.
	out, code = ops([]string{"LB_READY=1"}, put("--resume")...)
	for _, want := range []string{`lb-ready was "", now "1" (from $LB_READY)`, "to start a new run with these values: the same command without --resume", "a step with no check runs again", "to go on with that run as it was:", "--lb-ready= ", " --resume (it has its own values"} {
		if code == 0 || !strings.Contains(out, want) {
			t.Errorf("the hint lacks %q (exit %d):\n%s", want, code, out)
		}
	}
	// Its first way, a new run: works, and the record shows the value the step saw.
	out, code = ops([]string{"LB_READY=1"}, put()...)
	if code != 0 || !strings.Contains(out, "(lb-ready from $LB_READY)") || !strings.Contains(out, "applied     go-live") {
		t.Fatalf("a new run with the value from the environment: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(work, "staging", "live")); err != nil {
		t.Errorf("the step did not go live: %v", err)
	}
	if runs, _ := ops(nil, "runs"); !strings.Contains(runs, "lb-ready=1") || strings.Count(runs, `lb-ready=""`) != 1 {
		t.Errorf("runs doesn't hold the value the step saw (the failed run's empty one, and 1):\n%s", runs)
	}
	// Its second way, the old run as it was: it has its own values, so the failure happens again.
	if out, code = ops([]string{"LB_READY=1"}, put("--lb-ready=", "--resume")...); code != 1 || !strings.Contains(out, "load balancer not ready") {
		t.Errorf("the old run with its own values: exit %d\n%s", code, out)
	}

	// A setting from the environment is the one the step sees and the record holds; the flag beats it, even when
	// the flag says the default.
	out, code = ops([]string{"ENV=prod", "LB_READY=1"}, put()...)
	if code != 0 || !strings.Contains(out, "env=prod") || !strings.Contains(out, "env from $ENV") || read("prod/version") != "latest" {
		t.Errorf("ENV=prod: exit %d, prod/version %q\n%s", code, read("prod/version"), out)
	}
	out, code = ops([]string{"ENV=prod", "LB_READY=1"}, put("--env", "staging", "--version", "2")...)
	if code != 0 || !strings.Contains(out, "env=staging") || strings.Contains(out, "env from $ENV") || read("staging/version") != "2" {
		t.Errorf("--env staging with ENV=prod: exit %d, staging/version %q\n%s", code, read("staging/version"), out)
	}
	// An empty value on the command line for a setting that has a default is refused, and says how to get the default.
	out, code = ops(nil, put("--env=")...)
	if code == 0 || !strings.Contains(out, "--env: an empty value is not allowed, since the default is staging: leave the flag out to get it") {
		t.Errorf("--env=: exit %d\n%s", code, out)
	}
}

const secretScript = `#!/bin/bash
set -eu
cd "$WORK"
echo "$CONN" > conn.txt
echo "$DBPW" > dbpw.txt
echo "connecting with $CONN"
echo "done"
`

// TestSecretParametersEndToEnd makes an action from a script with --secret: the script reads the
// resolved values, the run, runs and the audit log hold only the references, the output has
// the values taken out, and a literal given for a secret is refused without being shown.
func TestSecretParametersEndToEnd(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("deploy.sh", []byte(secretScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	state := t.TempDir()
	work := t.TempDir()
	const connValue, pwValue, otherValue = "postgres://u:conn-secret-1@h/db", "pw-secret-2", "other-secret-3"
	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "XDG_STATE_HOME="+state,
		"CONN="+connValue, "DBPW="+pwValue, "OTHER_PW="+otherValue)
	goCmd := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	cmd := command()
	var made strings.Builder
	cmd.SetOut(&made)
	cmd.SetArgs([]string{"new", "app", "release", "deploy", "--from", "../deploy.sh", "--secret", "CONN", "--secret", "DBPW"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(made.String(), "--conn (a secret reference, default env:CONN)") {
		t.Errorf("the import says:\n%s", made.String())
	}
	goCmd("mod", "tidy")
	goCmd("build", "-o", "ops", ".")
	goCmd("vet", ".")

	ops := func(args ...string) (string, int) {
		t.Helper()
		c := exec.Command("./ops", args...)
		c.Env = env
		out, err := c.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		case err != nil:
			t.Fatal(err)
		}
		return string(out), 0
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(work, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	// A literal is refused, whatever its form, without being shown, and nothing runs.
	for _, literal := range []string{connValue, "lit-secret-4"} {
		out, code := ops("app", "release", "deploy", "--work", work, "--conn", literal)
		if code != 2 || !strings.Contains(out, "--conn") || strings.Contains(out, literal) || strings.Contains(out, "conn-secret-1") {
			t.Errorf("a literal: exit %d\n%s", code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(work, "conn.txt")); err == nil {
		t.Error("a step ran after a literal was refused")
	}

	// The defaults are references to the environment: the script reads the values.
	out, code := ops("app", "release", "deploy", "--work", work, "--dbpw", "env:OTHER_PW")
	if code != 0 {
		t.Fatalf("run: exit %d\n%s", code, out)
	}
	if got := read("conn.txt"); got != connValue {
		t.Errorf("the script read CONN as %q, want the resolved value", got)
	}
	if got := read("dbpw.txt"); got != otherValue {
		t.Errorf("the script read DBPW as %q, want the value --dbpw env:OTHER_PW names", got)
	}
	if strings.Contains(out, "conn-secret-1") || !strings.Contains(out, "connecting with [redacted]") {
		t.Errorf("the output shows the value, or lacks the redaction:\n%s", out)
	}
	for _, want := range []string{"conn=env:CONN", "dbpw=env:OTHER_PW"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run's header lacks %q:\n%s", want, out)
		}
	}
	// What the tool kept (its state, audit log and every listing) holds the references and no value.
	listings := out
	for _, args := range [][]string{{"runs"}, {"runs", "show", "app", "release", "deploy"}} {
		o, _ := ops(args...)
		listings += o
	}
	filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			listings += string(b)
		}
		return nil
	})
	for _, secretValue := range []string{"conn-secret-1", pwValue, otherValue} {
		if strings.Contains(listings, secretValue) {
			t.Errorf("a record holds %q", secretValue)
		}
	}
	if !strings.Contains(listings, "env:CONN") {
		t.Error("no record holds the reference")
	}
}
