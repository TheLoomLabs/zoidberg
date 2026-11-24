//go:build integration

package depcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A module that imports cli and httpexec, as a tool does, and only mysqlexec,
// or only mssqlexec, for SQL, doesn't need the
// PostgreSQL driver: go mod tidy leaves it out of go.mod and go mod why finds
// no import path to it. It runs the go command with GOPROXY=off, so the
// module cache must already hold the dependencies (any earlier build of this
// repository does that); run it with
//
//	go test -tags integration ./internal/depcheck
func TestTidyWithoutPostgresDriver(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// The go line of the repository's own go.mod, so the app builds with the
	// Go the repository needs.
	mod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	var goVersion string
	for line := range strings.SplitSeq(string(mod), "\n") {
		if v, ok := strings.CutPrefix(line, "go "); ok {
			goVersion = strings.TrimSpace(v)
		}
	}
	if goVersion == "" {
		t.Fatal("no go line in go.mod")
	}
	for _, c := range []struct{ pkg, use string }{
		{"mysqlexec", `var _ sqlstep.Executor = (*mysqlexec.DB)(nil)`},
		{"mssqlexec", `var _ sqlstep.Executor = (*mssqlexec.DB)(nil)`},
	} {
		t.Run(c.pkg, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("go.mod", "module example.com/app\n\ngo "+goVersion+"\n\nrequire github.com/TheLoomLabs/zoidberg v0.0.0\n\nreplace github.com/TheLoomLabs/zoidberg => "+repo+"\n")
			write("main.go", "package main\n\nimport (\n\t\"github.com/TheLoomLabs/zoidberg/cli\"\n\t\"github.com/TheLoomLabs/zoidberg/httpexec\"\n\t\"github.com/TheLoomLabs/zoidberg/"+c.pkg+"\"\n\t\"github.com/TheLoomLabs/zoidberg/sqlstep\"\n)\n\n"+c.use+"\n\nvar _ = cli.New\n\nvar _ = httpexec.NewClient\n\nfunc main() {}\n")
			goCmd := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("go", args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
				}
				return string(out)
			}
			goCmd("mod", "tidy")
			goCmd("build", ".")
			tidied, err := os.ReadFile(filepath.Join(dir, "go.mod"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(tidied), "jackc/pgx") {
				t.Errorf("go.mod after tidy needs pgx:\n%s", tidied)
			}
			// go.sum lists a module whose files go mod download would fetch.
			if sum, err := os.ReadFile(filepath.Join(dir, "go.sum")); err != nil || strings.Contains(string(sum), "jackc/pgx") {
				t.Errorf("go.sum (%v) names pgx:\n%s", err, sum)
			}
			if out := goCmd("mod", "why", "-m", "github.com/jackc/pgx/v5"); !strings.Contains(out, "does not need module") {
				t.Errorf("go mod why -m pgx:\n%s", out)
			}
			for _, dep := range strings.Fields(goCmd("list", "-deps", ".")) {
				if strings.Contains(dep, "jackc/pgx") {
					t.Errorf("the app builds %s", dep)
				}
			}
		})
	}
}
