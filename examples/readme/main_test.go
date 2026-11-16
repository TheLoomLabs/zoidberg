package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := cli.New("ops", cli.System{Name: "app", Resources: []cli.Resource{{Name: "tenant", Actions: []cli.Action{tenantAdd}}}})
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"--state-dir", t.TempDir()}, args...))
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func TestTenantAdd(t *testing.T) {
	out, err := run(t, "app", "tenant", "add", "--name", "acme", "--root", t.TempDir(), "--dry-run")
	if err != nil || !strings.Contains(out, "would-apply tenant-dir") {
		t.Errorf("%v\n%s", err, out)
	}
	if _, err := run(t, "app", "tenant", "add", "--name", "../etc"); err == nil || err.Error() != `--name: "../etc" is not a tenant name: it would leave the root` || cli.ExitCode(err) != cli.ExitUsage {
		t.Errorf("err = %v", err)
	}
}

func TestSteps(t *testing.T) {
	for name, steps := range map[string]int{"http": len(httpSteps()), "ssh": len(sshSteps())} {
		if steps != 1 {
			t.Errorf("%s: %d steps", name, steps)
		}
	}
}
