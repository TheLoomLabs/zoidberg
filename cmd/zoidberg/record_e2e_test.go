//go:build integration && (darwin || linux)

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecordEndToEnd records a session in a real shell, builds the tool the
// recording makes and runs it: the steps run in the order and the folder of the
// session, the secret is in none of the tool's files and is read from the
// environment, a manual step stops the run for a person, and a dry run changes
// nothing. It needs the same setup as TestEndToEnd.
func TestRecordEndToEnd(t *testing.T) {
	for _, sc := range shellCases() {
		t.Run(sc.name, func(t *testing.T) { recordEndToEnd(t, sc.path) })
	}
}

func recordEndToEnd(t *testing.T, shell string) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	goEnv := func(name string) string {
		out, err := exec.Command("go", "env", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	// The shell is given a home of its own, so the go command is told where
	// the module and build caches are.
	modcache, gocache := goEnv("GOMODCACHE"), goEnv("GOCACHE")
	t.Chdir(t.TempDir())
	if err := initProject("ops", project{Tool: "ops", Module: "example.com/ops", Replace: repo}); err != nil {
		t.Fatal(err)
	}
	t.Chdir("ops")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELL", shell)
	work := t.TempDir()
	state := t.TempDir()
	secret := "Zq9-very-secret-9Zq"

	session := strings.Join([]string{
		"cd " + work,
		"export REGION=eu",
		"mkdir -p out",
		"echo first > out/one",
		"ls out",
		"false",
		"vim() { :; }",
		"vim out/one",
		`sh -c 'test "$1" = ` + secret + ` && echo ok > out/two' _ ` + secret + ` --password=` + secret,
		`echo "$REGION" > out/region`,
		"echo again >> out/one",
		"exit",
	}, "\n") + "\n"
	cmd := command()
	var made strings.Builder
	cmd.SetIn(strings.NewReader(session))
	cmd.SetOut(&made)
	cmd.SetErr(&made)
	cmd.SetArgs([]string{"record", "app", "release", "fix"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v\n%s", err, made.String())
	}
	// The same work again, with no session of a person in it: a tool that can run
	// to the end.
	var second strings.Builder
	cmd = command()
	cmd.SetIn(strings.NewReader(strings.NewReplacer("vim() { :; }\n", "", "vim out/one\n", "").Replace(session)))
	cmd.SetOut(&second)
	cmd.SetErr(&second)
	cmd.SetArgs([]string{"record", "app", "release", "again"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v\n%s", err, second.String())
	}
	_, ours, _ := strings.Cut(made.String(), "recorded ")
	if strings.Contains(ours, secret) {
		t.Errorf("the list has the secret:\n%s", ours)
	}
	for _, want := range []string{"left out: it only looks", "left out: it failed (exit 1)", "manual step", "${PASSWORD}"} {
		if !strings.Contains(ours, want) {
			t.Errorf("the output lacks %q:\n%s", want, ours)
		}
	}
	files, _ := filepath.Glob("*")
	for _, f := range files {
		if b, _ := os.ReadFile(f); strings.Contains(string(b), secret) {
			t.Errorf("%s holds the secret", f)
		}
	}

	env := append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOMODCACHE="+modcache, "GOCACHE="+gocache, "XDG_STATE_HOME="+state, "PASSWORD="+secret, "REGION=us")
	goCmd := func(args ...string) {
		t.Helper()
		c := exec.Command("go", args...)
		c.Env = env
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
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
	// The session itself made the folder; the tool is to make it again.
	if err := os.RemoveAll(filepath.Join(work, "out")); err != nil {
		t.Fatal(err)
	}
	if out, code := ops("app", "release", "fix", "--dry-run"); code != 0 || !strings.Contains(out, "would-apply") {
		t.Errorf("dry run: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(work, "out")); err == nil {
		t.Error("a dry run made a folder")
	}
	// The run does the steps in order, in the session's folder, and stops at the
	// interactive session for a person.
	out, code := ops("app", "release", "fix")
	if code == 0 || !strings.Contains(out, "by-hand-vim-one") {
		t.Fatalf("run: exit %d\n%s", code, out)
	}
	read := func(name string) string {
		t.Helper()
		b, _ := os.ReadFile(filepath.Join(work, "out", name))
		return string(b)
	}
	if read("one") != "first\n" || read("two") != "" {
		t.Errorf("one %q two %q", read("one"), read("two"))
	}
	// The other tool runs to the end: the secret comes from the environment the
	// run starts with, the session's own value of REGION wins over the run's, and
	// the secret is in nothing the run writes.
	if err := os.RemoveAll(filepath.Join(work, "out")); err != nil {
		t.Fatal(err)
	}
	if out, code := ops("app", "release", "again"); code != 0 {
		t.Fatalf("second run: exit %d\n%s", code, out)
	}
	// Without the secret in the environment a step stops and says which variable.
	noSecret := slicesWithout(env, "PASSWORD=")
	if err := os.RemoveAll(filepath.Join(work, "out")); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("./ops", "app", "release", "again")
	c.Env = noSecret
	if out, err := c.CombinedOutput(); err == nil || !strings.Contains(string(out), "PASSWORD is not set") {
		t.Errorf("a run without the secret: %v\n%s", err, out)
	}
	if err := os.RemoveAll(filepath.Join(work, "out")); err != nil {
		t.Fatal(err)
	}
	if out, code := ops("app", "release", "again"); code != 0 {
		t.Fatalf("second run again: exit %d\n%s", code, out)
	}
	if read("one") != "first\nagain\n" || read("two") != "ok\n" || read("region") != "eu\n" {
		t.Errorf("one %q two %q region %q", read("one"), read("two"), read("region"))
	}
	filepath.WalkDir(state, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), secret) {
				t.Errorf("%s holds the secret", p)
			}
		}
		return nil
	})
	t.Logf("first run: exit %d\n%s", code, out)
}

// slicesWithout is env without the entries that start with prefix.
func slicesWithout(env []string, prefix string) []string {
	var out []string
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return out
}
