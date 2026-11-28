package main

import (
	"bytes"
	"os"
	"path/filepath"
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

// publishScript is the script the example's last step calls: it fails until
// PUBLISH_OK is set, as a publish target that is down does.
const publishScript = `#!/bin/sh
[ -n "$PUBLISH_OK" ] || { echo "publish target unavailable" >&2; exit 1; }
touch "$1/PUBLISHED"
`

// TestReadmeExample holds the terminal output at the top of the README to what
// the example tool prints. The directory is a temporary one; the README shows
// /srv/site in its place, and there is nothing else in the output that varies.
func TestReadmeExample(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "publish-site"), []byte(publishScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PUBLISH_OK", "")
	dir := filepath.Join(t.TempDir(), "site")
	state := t.TempDir()

	var b strings.Builder
	step := func(shown string, args ...string) {
		t.Helper()
		root := cli.New("ops", siteSystem(dir))
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"--state-dir", state}, args...))
		root.ExecuteContext(t.Context()) // the failing run's error is part of the output
		b.WriteString("$ " + shown + "\n" + strings.ReplaceAll(out.String(), dir, "/srv/site"))
	}
	step("ops site page publish --dry-run", "site", "page", "publish", "--dry-run")
	step("ops site page publish", "site", "page", "publish")
	t.Setenv("PUBLISH_OK", "1")
	step("PUBLISH_OK=1 ops site page publish --resume", "site", "page", "publish", "--resume")

	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "```console\n"+b.String()+"```\n") {
		t.Errorf("the README lacks this terminal output:\n%s", b.String())
	}
}
