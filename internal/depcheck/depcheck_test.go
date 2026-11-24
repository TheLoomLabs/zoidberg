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

// A tool that uses only MySQL or only SQL Server neither compiles the
// PostgreSQL driver nor needs it for its tests: sqlstep, the steps and the
// fake, has no driver, and mysqlexec and mssqlexec import nothing from sqlexec.
func TestOtherDatabasesHaveNoPostgresDriver(t *testing.T) {
	const module = "github.com/TheLoomLabs/zoidberg/"
	for _, pkg := range []string{"sqlstep", "mysqlexec", "mssqlexec"} {
		for _, c := range []struct {
			name string
			test bool
			tags string
		}{
			{"build", false, ""},
			{"tests", true, ""},
			{"integration tests", true, "integration"},
		} {
			t.Run(pkg+" "+c.name, func(t *testing.T) {
				for _, dep := range listDeps(t, c.test, c.tags, module+pkg) {
					if strings.HasPrefix(dep, pgx) || dep == module+"sqlexec" {
						t.Errorf("%s needs %s", pkg, dep)
					}
				}
			})
		}
	}
	// And the control: PostgreSQL's executor does need its driver, so the
	// check can fail.
	found := false
	for _, dep := range listDeps(t, false, "", module+"sqlexec") {
		found = found || strings.HasPrefix(dep, pgx)
	}
	if !found {
		t.Error("sqlexec doesn't need pgx; this test would pass whatever the others import")
	}
}
