package files

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func describe(t *testing.T, s engine.Step) string {
	t.Helper()
	text, err := s.(engine.Describer).Describe(t.Context(), &engine.Env{})
	if err != nil {
		t.Fatalf("%s: describe: %v", s.Name(), err)
	}
	return text
}

func TestDescribeDirAndAbsent(t *testing.T) {
	root := t.TempDir()
	if got := describe(t, Dir("d", filepath.Join(root, "a"))); got != "create directory "+filepath.Join(root, "a") {
		t.Errorf("Dir: %q", got)
	}
	file := filepath.Join(root, "f")
	if err := os.WriteFile(file, []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "tree")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		file: "remove file " + file + " (5 bytes)",
		dir:  "remove directory " + dir + " and the 2 entries in it",
		link: "remove symbolic link " + link,
	} {
		if got := describe(t, Absent("gone", path)); got != want {
			t.Errorf("Absent %s: %q, want %q", path, got, want)
		}
	}
}

func TestDescribeFile(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	motd := write("motd", "one\ntwo\nthree\n", 0o644)
	secret := write("env", "PASSWORD=old-hunter2\n", 0o600)
	bin := write("bin", "a\x00b", 0o644)
	for _, c := range []struct {
		name string
		step *FileStep
		want string
	}{
		{"changed", File("motd", motd, "one\n2\nthree\n"),
			"change " + motd + "\n@@ -1,3 +1,3 @@\n one\n-two\n+2\n three"},
		{"new with a mode", File("new", filepath.Join(root, "new"), "a\nb").WithMode(0o644),
			"create " + filepath.Join(root, "new") + " (2 lines)\n@@ -0,0 +1,2 @@\n+a\n+b  [no newline at end]"},

		{"secret", File("env", secret, "PASSWORD=new-hunter3\n"),
			"change " + secret + "\ncontent not shown: mode 0600 doesn't let everyone read it"},
		{"made secret", File("motd", motd, "PASSWORD=new-hunter3\n").WithMode(0o600),
			"change " + motd + "\nmode 0644 -> 0600\ncontent not shown: mode 0600 doesn't let everyone read it"},
		{"secret made readable", File("env", secret, "DB_HOST=db1\n").WithMode(0o644),
			"change " + secret + "\nmode 0600 -> 0644\ncontent not shown: mode 0600 doesn't let everyone read it"},
		{"mode only", File("motd", motd, "one\ntwo\nthree\n").WithMode(0o640),
			"mode 0644 -> 0640"},
		{"binary", File("bin", bin, "a\x00c"),
			"change " + bin + "\ncontent not shown: not text (3 bytes -> 3 bytes)"},
	} {
		got := describe(t, c.step)
		if got != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, got, c.want)
		}
		if strings.Contains(got, "hunter") {
			t.Errorf("%s shows a secret: %s", c.name, got)
		}
	}
}

// A secret-bearing file's content appears nowhere in a dry run, as text or
// as JSON: not when it is written, and not when it is about to be replaced
// by a file everyone can read.
func TestDryRunHidesSecretContent(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old-env")
	if err := os.WriteFile(old, []byte("DB_HOST=db1\nDB_PASSWORD=s3cret-old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []engine.Step{
		File("app-env", filepath.Join(dir, "env"), "DB_PASSWORD=s3cret-value\n").WithMode(0o600),
		File("old-env", old, "DB_HOST=db1\n").WithMode(0o644),
	} {
		var out bytes.Buffer
		var events []engine.Event
		for _, env := range []*engine.Env{{Out: &out, DryRun: true}, {DryRun: true, Events: func(e engine.Event) { events = append(events, e) }}} {
			if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), env); err != nil {
				t.Fatal(err)
			}
		}
		all := out.String() + fmt.Sprint(events)
		if strings.Contains(all, "s3cret") || !strings.Contains(out.String(), "content not shown: mode 0600") {
			t.Errorf("%s dry run:\n%s\nevents: %+v", step.Name(), out.String(), events)
		}
	}
}

// A long diff is cut in the dry run, with a note.
func TestDryRunCutsLongDiff(t *testing.T) {
	var old, new strings.Builder
	for i := range 200 {
		fmt.Fprintf(&old, "line %d\n", i)
		fmt.Fprintf(&new, "line %d changed\n", i)
	}
	path := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(path, []byte(old.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := (&engine.Runner{Steps: []engine.Step{File("big", path, new.String())}}).Run(t.Context(), &engine.Env{Out: &out, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 31 || !strings.HasPrefix(lines[30], "    [") || !strings.HasSuffix(lines[30], " more lines not shown]") {
		t.Errorf("%d lines, ending:\n%s", len(lines), strings.Join(lines[max(len(lines)-3, 0):], "\n"))
	}
}

func TestDiff(t *testing.T) {
	for _, c := range []struct{ old, new, want string }{
		// Changes far apart are separate hunks; close ones share one.
		{"1\n2\n3\n4\n5\n6\n7\n8\n9\n", "1\nX\n3\n4\n5\n6\n7\nY\n9\n",
			"@@ -1,4 +1,4 @@\n 1\n-2\n+X\n 3\n 4\n@@ -6,4 +6,4 @@\n 6\n 7\n-8\n+Y\n 9"},
		{"1\n2\n3\n4\n", "1\nX\n3\nY\n",
			"@@ -1,4 +1,4 @@\n 1\n-2\n+X\n 3\n-4\n+Y"},
		{"a\nb\n", "", "@@ -1,2 +0,0 @@\n-a\n-b"},
		{"a\n", "a", "@@ -1,1 +1,1 @@\n-a\n+a  [no newline at end]"},
	} {
		if got := strings.Join(diff(c.old, c.new), "\n"); got != c.want {
			t.Errorf("diff(%q, %q):\n%s\nwant:\n%s", c.old, c.new, got, c.want)
		}
	}
	// Too large to compare: said so, not computed.
	big := strings.Repeat("x\n", 3000)
	if got := diff(big, strings.ReplaceAll(big, "x", "y")); !slices.Equal(got, []string{"content not shown: too many changed lines to compare (3000 -> 3000)"}) {
		t.Errorf("big diff: %q", got)
	}
}

func TestDoc(t *testing.T) {
	for _, c := range []struct {
		s    engine.Documented
		want string
	}{
		{Dir("d", "/srv/site/releases").(engine.Documented), "directory: /srv/site/releases"},
		{File("f", "/etc/motd", "s3cret content"), "file: /etc/motd"},
		{File("f", "/etc/app/env", "DB_PASSWORD=s3cret").WithMode(0o600), "file: /etc/app/env, mode 0600"},
		{Absent("a", "/var/cache/site").(engine.Documented), "removes: /var/cache/site"},
	} {
		if got := c.s.Doc(); got != c.want {
			t.Errorf("Doc() = %q, want %q", got, c.want)
		}
	}
}
