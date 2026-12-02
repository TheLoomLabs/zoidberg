// Package depcheck only has tests: they check that a process using one SQL
// database doesn't pull in another's driver.
package depcheck

import (
	"os/exec"
	"strings"
	"testing"
)

const pgx = "github.com/jackc/pgx"

// listDeps returns every package pkg needs to build, and with test set its
// tests need, with the build tags given.
func listDeps(t *testing.T, test bool, tags, pkg string) []string {
	t.Helper()
	args := []string{"list", "-deps"}
	if test {
		args = append(args, "-test")
	}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	out, err := exec.Command("go", append(args, pkg)...).CombinedOutput()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.Fields(string(out))
}

// pgxUsers are the packages that may need the PostgreSQL driver: its executor
// and the examples that use it. Every other package, tests included, must not,
// or a tool that imports it, cli most of all, downloads the driver whatever
// database it uses.
var pgxUsers = map[string]bool{
	"sqlexec":                         true,
	"internal/leasetest":              true, // PostgreSQL behind Vault's database engine, for the tests of credentials made for a run
	"examples/guide":                  true,
	"examples/postgres":               true,
	"examples/gallery/pgfailover":     true,
	"examples/gallery/passwordrotate": true,
	"examples/gallery/clientonboard":  true,
	"examples/gallery/restoredrill":   true,
}

// A tool that uses only MySQL or only SQL Server neither compiles the
// PostgreSQL driver nor needs it for any test of a package it imports:
// sqlstep, the steps and the fake, has no driver, and nothing but sqlexec and
// the examples imports sqlexec.
func TestOnlyPostgresNeedsItsDriver(t *testing.T) {
	const module = "github.com/TheLoomLabs/zoidberg"
	out, err := exec.Command("go", "list", module+"/...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	pkgs := strings.Fields(string(out))
	if len(pkgs) < 10 {
		t.Fatalf("only %d packages listed:\n%s", len(pkgs), out)
	}
	for _, pkg := range pkgs {
		short := strings.TrimPrefix(pkg, module+"/")
		if pgxUsers[short] {
			continue
		}
		for _, c := range []struct {
			name string
			test bool
			tags string
		}{
			{"build", false, ""},
			{"tests", true, ""},
			{"integration tests", true, "integration"},
		} {
			t.Run(short+" "+c.name, func(t *testing.T) {
				for _, dep := range listDeps(t, c.test, c.tags, pkg) {
					if strings.HasPrefix(dep, pgx) || dep == module+"/sqlexec" {
						t.Errorf("%s needs %s", short, dep)
					}
				}
			})
		}
	}
	// And the control: PostgreSQL's executor does need its driver, so the
	// check can fail.
	found := false
	for _, dep := range listDeps(t, false, "", module+"/sqlexec") {
		found = found || strings.HasPrefix(dep, pgx)
	}
	if !found {
		t.Error("sqlexec doesn't need pgx; this test would pass whatever the others import")
	}
}
