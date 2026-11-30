package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// These tests use folders under t.TempDir() for the home folder and the
// project, and never read or write the real ones.

// skillOf is a small skill of the given version, for tests that need two.
func skillOf(version string, files map[string]string) skillSource {
	m := fstest.MapFS{}
	for p, c := range files {
		m[p] = &fstest.MapFile{Data: []byte(c)}
	}
	return skillSource{files: m, version: version}
}

var skillV1 = skillOf("v1.0.0", map[string]string{"SKILL.md": "one", "references/a.md": "a", "references/b.md": "b"})
var skillV2 = skillOf("v2.0.0", map[string]string{"SKILL.md": "two", "references/a.md": "a2"})

func mkdirs(t *testing.T, base string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func slurp(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func present(p string) bool { _, err := os.Lstat(p); return err == nil }

func runInstall(t *testing.T, o installOptions) (string, error) {
	t.Helper()
	var out strings.Builder
	err := installSkill(&out, o)
	return out.String(), err
}

func claudeDest(home string) string { return filepath.Join(home, ".claude", "skills", "zoidberg") }
func codexDest(home string) string  { return filepath.Join(home, ".agents", "skills", "zoidberg") }

func TestSkillInstallBothAssistants(t *testing.T) {
	home := t.TempDir()
	mkdirs(t, home, ".claude", ".codex")
	out, err := runInstall(t, installOptions{Home: home, Own: skillV1})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, dest := range []string{claudeDest(home), codexDest(home)} {
		if got := slurp(t, filepath.Join(dest, "SKILL.md")); got != "one" {
			t.Errorf("%s: SKILL.md = %q", dest, got)
		}
		if got := slurp(t, filepath.Join(dest, "references", "b.md")); got != "b" {
			t.Errorf("%s: references/b.md = %q", dest, got)
		}
		if !strings.HasPrefix(slurp(t, filepath.Join(dest, markerFile)), markerHead+"version: v1.0.0\nfiles: sha256:") {
			t.Errorf("%s: marker = %q", dest, slurp(t, filepath.Join(dest, markerFile)))
		}
		if !strings.Contains(out, "to undo: rm -r "+dest) {
			t.Errorf("no undo line for %s in:\n%s", dest, out)
		}
	}
	if !strings.Contains(out, "Claude Code: installed") || !strings.Contains(out, "Codex: installed") {
		t.Errorf("output:\n%s", out)
	}
}

func TestSkillInstallOnlyAssistantsThatAreThere(t *testing.T) {
	for _, c := range []struct {
		have        string
		claude, cdx bool
	}{
		{".claude", true, false},
		{".codex", false, true},
		{".agents", false, true},
	} {
		home := t.TempDir()
		mkdirs(t, home, c.have)
		if out, err := runInstall(t, installOptions{Home: home, Own: skillV1}); err != nil {
			t.Fatalf("%s: %v\n%s", c.have, err, out)
		}
		if present(claudeDest(home)) != c.claude || present(codexDest(home)) != c.cdx {
			t.Errorf("with %s: claude installed %v, codex installed %v", c.have, present(claudeDest(home)), present(codexDest(home)))
		}
	}
}

func TestSkillInstallNeitherThereAndFlags(t *testing.T) {
	home := t.TempDir()
	_, err := runInstall(t, installOptions{Home: home, Own: skillV1})
	if err == nil || !strings.Contains(err.Error(), "--claude or --codex") {
		t.Fatalf("err = %v", err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("wrote %d entries into the home folder when it found neither", len(entries))
	}
	// A flag forces its assistant, and only it, creating the folders.
	if out, err := runInstall(t, installOptions{Home: home, Only: []string{"codex"}, Own: skillV1}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !present(codexDest(home)) || present(claudeDest(home)) {
		t.Errorf("--codex: codex %v, claude %v", present(codexDest(home)), present(claudeDest(home)))
	}
}

func TestSkillInstallProject(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	mkdirs(t, home, ".claude") // not used: a project install doesn't look at the home folder
	out, err := runInstall(t, installOptions{Home: home, Dir: dir, Project: true, Own: skillV1})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, p := range []string{".claude/skills/zoidberg/SKILL.md", ".agents/skills/zoidberg/SKILL.md"} {
		if got := slurp(t, filepath.Join(dir, p)); got != "one" {
			t.Errorf("%s = %q", p, got)
		}
	}
	if present(claudeDest(home)) {
		t.Error("a project install wrote into the home folder")
	}
	// A flag narrows it.
	dir2 := t.TempDir()
	if out, err := runInstall(t, installOptions{Home: home, Dir: dir2, Project: true, Only: []string{"claude"}, Own: skillV1}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !present(filepath.Join(dir2, ".claude/skills/zoidberg")) || present(filepath.Join(dir2, ".agents")) {
		t.Error("--claude with --project did not install for Claude Code alone")
	}
}

func TestSkillInstallRerunAndUpgrade(t *testing.T) {
	home := t.TempDir()
	mkdirs(t, home, ".claude")
	if out, err := runInstall(t, installOptions{Home: home, Own: skillV1}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	dest := claudeDest(home)
	before, _ := os.Stat(filepath.Join(dest, "SKILL.md"))

	out, err := runInstall(t, installOptions{Home: home, Own: skillV1})
	if err != nil || !strings.Contains(out, "Claude Code: unchanged, already v1.0.0") {
		t.Fatalf("rerun: %v\n%s", err, out)
	}
	if after, _ := os.Stat(filepath.Join(dest, "SKILL.md")); !after.ModTime().Equal(before.ModTime()) {
		t.Error("a rerun with nothing new rewrote the files")
	}

	out, err = runInstall(t, installOptions{Home: home, Own: skillV2})
	if err != nil || !strings.Contains(out, "Claude Code: updated, v1.0.0 to v2.0.0") {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	if got := slurp(t, filepath.Join(dest, "SKILL.md")); got != "two" {
		t.Errorf("SKILL.md = %q after the upgrade", got)
	}
	if present(filepath.Join(dest, "references", "b.md")) {
		t.Error("a file the new version doesn't have is still there")
	}
	// Nothing of the swap is left beside it.
	entries, _ := os.ReadDir(filepath.Dir(dest))
	if len(entries) != 1 {
		t.Errorf("the skills folder holds %d entries after an upgrade, want 1", len(entries))
	}
}

// What isn't ours is never changed: a folder with no marker, a link, a file, a
// marker that is a link, and a folder of ours that was edited.
func TestSkillInstallLeavesWhatIsNotOurs(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dest string)
		want  string // in the output
		check func(t *testing.T, dest string)
	}{
		{"a folder made by hand", func(t *testing.T, dest string) {
			mkdirs(t, dest, ".")
			os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("mine"), 0o644)
		}, "this command did not make", func(t *testing.T, dest string) {
			if slurp(t, filepath.Join(dest, "SKILL.md")) != "mine" {
				t.Error("the folder was changed")
			}
		}},
		{"a link to a folder", func(t *testing.T, dest string) {
			target := t.TempDir()
			os.WriteFile(filepath.Join(target, "SKILL.md"), []byte("theirs"), 0o644)
			mkdirs(t, filepath.Dir(dest), ".")
			if err := os.Symlink(target, dest); err != nil {
				t.Skip("no links here:", err)
			}
		}, "it is a link", func(t *testing.T, dest string) {
			if fi, err := os.Lstat(dest); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
				t.Error("the link was replaced")
			}
			if got := slurp(t, filepath.Join(dest, "SKILL.md")); got != "theirs" {
				t.Errorf("what the link points to was changed: %q", got)
			}
		}},
		{"a file", func(t *testing.T, dest string) {
			mkdirs(t, filepath.Dir(dest), ".")
			os.WriteFile(dest, []byte("a file"), 0o644)
		}, "it is a file", func(t *testing.T, dest string) {
			if slurp(t, dest) != "a file" {
				t.Error("the file was changed")
			}
		}},
		{"a marker that is a link", func(t *testing.T, dest string) {
			mkdirs(t, dest, ".")
			os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("mine"), 0o644)
			real := filepath.Join(t.TempDir(), "marker")
			os.WriteFile(real, []byte(markerHead+"version: v1.0.0\nfiles: sha256:x\n"), 0o644)
			if err := os.Symlink(real, filepath.Join(dest, markerFile)); err != nil {
				t.Skip("no links here:", err)
			}
		}, "this command did not make", func(t *testing.T, dest string) {
			if slurp(t, filepath.Join(dest, "SKILL.md")) != "mine" {
				t.Error("the folder was changed")
			}
		}},
		{"our folder with an edited file", func(t *testing.T, dest string) {
			installTo(t, dest, skillV1)
			os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("edited"), 0o644)
		}, "changed after they were installed", func(t *testing.T, dest string) {
			if slurp(t, filepath.Join(dest, "SKILL.md")) != "edited" {
				t.Error("the edit was lost")
			}
		}},
		{"our folder with an added file", func(t *testing.T, dest string) {
			installTo(t, dest, skillV1)
			os.WriteFile(filepath.Join(dest, "notes.md"), []byte("mine"), 0o644)
		}, "changed after they were installed", func(t *testing.T, dest string) {
			if slurp(t, filepath.Join(dest, "notes.md")) != "mine" {
				t.Error("the added file was lost")
			}
		}},
		{"our folder with a file removed", func(t *testing.T, dest string) {
			installTo(t, dest, skillV1)
			os.Remove(filepath.Join(dest, "references", "a.md"))
		}, "changed after they were installed", func(t *testing.T, dest string) {
			if present(filepath.Join(dest, "references", "a.md")) {
				t.Error("the removed file is back")
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			mkdirs(t, home, ".claude", ".codex")
			c.setup(t, claudeDest(home))
			out, err := runInstall(t, installOptions{Home: home, Own: skillV2})
			if err == nil || !strings.Contains(err.Error(), "left alone") {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if !strings.Contains(out, c.want) || !strings.Contains(out, "rm -r "+claudeDest(home)) {
				t.Errorf("output lacks %q and the rm -r line:\n%s", c.want, out)
			}
			c.check(t, claudeDest(home))
			// The other assistant is still done.
			if got := slurp(t, filepath.Join(codexDest(home), "SKILL.md")); got != "two" {
				t.Errorf("Codex was not installed: %q", got)
			}
		})
	}
}

func installTo(t *testing.T, dest string, src skillSource) {
	t.Helper()
	if err := writeSkill(dest, src); err != nil {
		t.Fatal(err)
	}
}

func TestSkillInstallDryRun(t *testing.T) {
	home := t.TempDir()
	mkdirs(t, home, ".claude", ".codex")
	out, err := runInstall(t, installOptions{Home: home, DryRun: true, Own: skillV1})
	if err != nil || !strings.Contains(out, "would be installed") || !strings.Contains(out, "nothing was written") {
		t.Fatalf("%v\n%s", err, out)
	}
	if present(filepath.Join(home, ".claude", "skills")) || present(filepath.Join(home, ".agents")) {
		t.Error("a dry run wrote something")
	}
	installTo(t, claudeDest(home), skillV1)
	out, _ = runInstall(t, installOptions{Home: home, DryRun: true, Own: skillV2})
	if !strings.Contains(out, "would be updated, v1.0.0 to v2.0.0") {
		t.Errorf("output:\n%s", out)
	}
	if slurp(t, filepath.Join(claudeDest(home), "SKILL.md")) != "one" {
		t.Error("a dry run changed an installed skill")
	}
}

// The new files are built beside the old folder and moved in, so a failure
// leaves the old folder, and a leftover of a failed run is cleared only when it
// is ours.
func TestSkillInstallSwapIsSafe(t *testing.T) {
	t.Run("a failed write keeps the old copy", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write into a read-only folder")
		}
		home := t.TempDir()
		dest := claudeDest(home)
		installTo(t, dest, skillV1)
		parent := filepath.Dir(dest)
		os.Chmod(parent, 0o555)
		defer os.Chmod(parent, 0o755)
		if err := writeSkill(dest, skillV2); err == nil {
			t.Fatal("writing into a read-only folder succeeded")
		}
		os.Chmod(parent, 0o755)
		if got := slurp(t, filepath.Join(dest, "SKILL.md")); got != "one" {
			t.Errorf("the old copy is %q after a failed write", got)
		}
		if present(filepath.Join(parent, stagingName)) || present(filepath.Join(parent, oldName)) {
			t.Error("a failed write left its staging folders")
		}
	})
	t.Run("a leftover of ours is cleared", func(t *testing.T) {
		home := t.TempDir()
		dest := claudeDest(home)
		installTo(t, dest, skillV1)
		leftover := filepath.Join(filepath.Dir(dest), stagingName)
		mkdirs(t, leftover, ".")
		os.WriteFile(filepath.Join(leftover, markerFile), []byte(markerHead+"version: v1.0.0\n"), 0o644)
		os.WriteFile(filepath.Join(leftover, "half"), []byte("x"), 0o644)
		if err := writeSkill(dest, skillV2); err != nil {
			t.Fatal(err)
		}
		if present(leftover) || slurp(t, filepath.Join(dest, "SKILL.md")) != "two" {
			t.Error("the leftover stayed, or the upgrade didn't happen")
		}
	})
	t.Run("something else with the staging name is not removed", func(t *testing.T) {
		home := t.TempDir()
		dest := claudeDest(home)
		installTo(t, dest, skillV1)
		stranger := filepath.Join(filepath.Dir(dest), oldName)
		mkdirs(t, stranger, ".")
		os.WriteFile(filepath.Join(stranger, "x"), []byte("x"), 0o644)
		err := writeSkill(dest, skillV2)
		if err == nil || !strings.Contains(err.Error(), "not ours") {
			t.Fatalf("err = %v", err)
		}
		if !present(filepath.Join(stranger, "x")) || slurp(t, filepath.Join(dest, "SKILL.md")) != "one" {
			t.Error("the stranger or the old copy was touched")
		}
	})
}

// A link above the zoidberg folder, such as a skills folder a dotfile manager
// links, is followed.
func TestSkillInstallFollowsALinkedSkillsFolder(t *testing.T) {
	home, real := t.TempDir(), t.TempDir()
	mkdirs(t, home, ".claude")
	if err := os.Symlink(real, filepath.Join(home, ".claude", "skills")); err != nil {
		t.Skip("no links here:", err)
	}
	if out, err := runInstall(t, installOptions{Home: home, Only: []string{"claude"}, Own: skillV1}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := slurp(t, filepath.Join(real, "zoidberg", "SKILL.md")); got != "one" {
		t.Errorf("SKILL.md in the linked folder = %q", got)
	}
}

func TestToolVersionNote(t *testing.T) {
	note := func(gomod, own string) string {
		dir := t.TempDir()
		if gomod != "" {
			os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644)
		}
		return toolVersionNote(dir, own)
	}
	const mod = "github.com/TheLoomLabs/zoidberg"
	for _, c := range []struct {
		name, gomod, own, want string // want is "" for no note, else a substring
	}{
		{"no go.mod", "", "v0.14.0", ""},
		{"not a zoidberg tool", "module x\n\nrequire example.com/y v1.0.0\n", "v0.14.0", ""},
		{"the same version", "module x\n\nrequire " + mod + " v0.14.0\n", "v0.14.0", ""},
		// v0.13.0 is the newest release without the command: for it and
		// older there is no `go run` line, only the way out.
		{"an older one, require line", "module x\n\nrequire " + mod + " v0.12.0\n", "v0.14.0", "no `skill install`"},
		{"v0.13.0 itself", "module x\n\nrequire " + mod + " v0.13.0\n", "v0.14.0", "no `skill install`"},
		{"an older one, require block", "module x\n\nrequire (\n\texample.com/y v1.0.0\n\t" + mod + " v0.12.0 // indirect\n)\n", "v0.14.0", "no `skill install`"},
		{"just after v0.13.0, a pseudo-version", "module x\n\nrequire " + mod + " v0.13.1-0.20261130160620-deb906d16cd8\n", "v0.14.0",
			"go run " + mod + "/cmd/zoidberg@v0.13.1-0.20261130160620-deb906d16cd8 skill install --project"},
		{"after v0.13.0, a release", "module x\n\nrequire " + mod + " v0.14.0\n", "v0.15.0",
			"go run " + mod + "/cmd/zoidberg@v0.14.0 skill install --project"},
		{"a newer one", "module x\n\nrequire " + mod + " v0.15.0\n", "v0.14.0", "upgrade this command first"},
		{"a replace line for zoidberg: no version to name", "module x\n\nrequire " + mod + " v0.12.0\nreplace " + mod + " => ../zoidberg\n", "v0.14.0", ""},
		{"a replace block", "module x\n\nrequire " + mod + " v0.12.0\nreplace (\n\t" + mod + " => ../zoidberg\n)\n", "v0.14.0", ""},
		{"a replace line is not the version", "module x\n\nrequire " + mod + " v0.14.0\nreplace " + mod + " v0.14.0 => ../zoidberg\n", "v0.14.0", ""},
		{"a development build, tool after v0.13.0", "module x\n\nrequire " + mod + " v0.14.0\n", "(devel)", "cmd/zoidberg@v0.14.0 skill install --project"},
		{"a development build, tool at v0.12.0", "module x\n\nrequire " + mod + " v0.12.0\n", "(devel)", "no `skill install`"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := note(c.gomod, c.own)
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Errorf("note = %q, want it to contain %q", got, c.want)
			}
		})
	}
	// It is in the output of a project install, and only there.
	dir, home := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n\nrequire "+mod+" v0.12.0\n"), 0o644)
	out, err := runInstall(t, installOptions{Home: home, Dir: dir, Project: true, Own: skillOf("v0.14.0", map[string]string{"SKILL.md": "x"})})
	if err != nil || !strings.Contains(out, "The tool here requires zoidberg v0.12.0") || strings.Contains(out, "go run") {
		t.Errorf("%v\n%s", err, out)
	}
	mkdirs(t, home, ".claude")
	out, _ = runInstall(t, installOptions{Home: home, Dir: dir, Own: skillOf("v0.14.0", map[string]string{"SKILL.md": "x"})})
	if strings.Contains(out, "The tool here requires") {
		t.Errorf("a user install talked about the tool in the current folder:\n%s", out)
	}
}

// The skill the command carries is the files under skills/zoidberg.
func TestEmbeddedSkillIsTheFilesOnDisk(t *testing.T) {
	disk := map[string]string{}
	root := "../../skills/zoidberg"
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		disk[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := installFiles(ownSkill())
	if err != nil {
		t.Fatal(err)
	}
	delete(files, markerFile)
	if len(files) != len(disk) || len(disk) < 3 {
		t.Errorf("the command carries %d files, skills/zoidberg has %d", len(files), len(disk))
	}
	for p, want := range disk {
		if string(files[p]) != want {
			t.Errorf("%s differs from the embedded copy", p)
		}
	}
}

// The command itself, through its flags, with the home folder and the current
// folder in a temp folder.
func TestSkillInstallCommand(t *testing.T) {
	home := t.TempDir()
	mkdirs(t, home, ".claude")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(t.TempDir())
	run := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := command()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run("skill", "install", "--dry-run")
	if err != nil || !strings.Contains(out, "Claude Code: would be installed") || present(claudeDest(home)) {
		t.Fatalf("--dry-run: %v\n%s", err, out)
	}
	out, err = run("skill", "install")
	if err != nil || !present(filepath.Join(claudeDest(home), "SKILL.md")) {
		t.Fatalf("%v\n%s", err, out)
	}
	if present(codexDest(home)) {
		t.Error("installed for Codex, which isn't in the home folder")
	}
	out, err = run("skill", "install", "--project")
	if err != nil || !present(filepath.Join(".claude", "skills", "zoidberg", "SKILL.md")) || !present(filepath.Join(".agents", "skills", "zoidberg", "SKILL.md")) {
		t.Fatalf("--project: %v\n%s", err, out)
	}
	if _, err := run("skill", "install", "extra"); err == nil {
		t.Error("an argument was accepted")
	}
}

// The output says who was installed, and only what was written: no undo line,
// and no "find it" line, for a dry run or for folders left alone.
func TestSkillInstallOutputIsTrue(t *testing.T) {
	home := t.TempDir()
	mkdirs(t, home, ".claude")
	out, err := runInstall(t, installOptions{Home: home, Own: skillV1})
	if err != nil || !strings.Contains(out, "Claude Code finds it the next time it starts.") || strings.Contains(out, "Codex") {
		t.Errorf("one assistant:\n%s", out)
	}
	mkdirs(t, home, ".codex")
	out, _ = runInstall(t, installOptions{Home: home, Own: skillV2})
	if !strings.Contains(out, "Claude Code and Codex find it the next time they start.") {
		t.Errorf("two assistants:\n%s", out)
	}
	out, _ = runInstall(t, installOptions{Home: home, Own: skillV2})
	if strings.Contains(out, "find it") || strings.Contains(out, "to undo") {
		t.Errorf("nothing was written, but:\n%s", out)
	}
	out, _ = runInstall(t, installOptions{Home: home, Own: skillV1, DryRun: true})
	if strings.Contains(out, "to undo") || strings.Contains(out, "find it") {
		t.Errorf("a dry run says it wrote:\n%s", out)
	}
	// An edited copy: the reason is given once, and the summary doesn't claim
	// the folder was not ours.
	os.WriteFile(filepath.Join(claudeDest(home), "SKILL.md"), []byte("edited"), 0o644)
	out, err = runInstall(t, installOptions{Home: home, Own: skillV2, Only: []string{"claude"}})
	if err == nil || strings.Contains(err.Error(), "not ours") || !strings.Contains(out, "changed after they were installed") {
		t.Errorf("edited copy: err = %v\n%s", err, out)
	}
}

// When moving the new folder into place fails, the old one is put back.
func TestSkillInstallRollsBackAFailedMove(t *testing.T) {
	home := t.TempDir()
	dest := claudeDest(home)
	installTo(t, dest, skillV1)
	defer func(f func(string, string) error) { renameFile = f }(renameFile)
	renameFile = func(from, to string) error {
		if to == dest && filepath.Base(from) == stagingName {
			return os.ErrPermission
		}
		return os.Rename(from, to)
	}
	if err := writeSkill(dest, skillV2); err == nil {
		t.Fatal("the failed move was not reported")
	}
	if got := slurp(t, filepath.Join(dest, "SKILL.md")); got != "one" {
		t.Errorf("the old copy is %q after a failed move", got)
	}
	if present(filepath.Join(filepath.Dir(dest), stagingName)) || present(filepath.Join(filepath.Dir(dest), oldName)) {
		t.Error("a failed move left its staging folders")
	}
}

// The lines a person pastes are quoted: a path with a space or a quote in it
// is one argument of rm -r.
func TestSkillInstallQuotesPaths(t *testing.T) {
	home := filepath.Join(t.TempDir(), "My Docs", "it's me")
	mkdirs(t, home, ".claude")
	out, err := runInstall(t, installOptions{Home: home, Own: skillV1})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	dest := claudeDest(home)
	want := "to undo: rm -r '" + strings.ReplaceAll(dest, "'", `'\''`) + "'"
	if !strings.Contains(out, want) {
		t.Errorf("the undo line is not quoted; want %q in:\n%s", want, out)
	}
	os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("edited"), 0o644)
	out, _ = runInstall(t, installOptions{Home: home, Own: skillV1})
	if !strings.Contains(out, "to replace it: rm -r '"+strings.ReplaceAll(dest, "'", `'\''`)+"'") {
		t.Errorf("the replace line is not quoted:\n%s", out)
	}
	// A path with nothing odd in it is shown as it is.
	plain := t.TempDir()
	mkdirs(t, plain, ".claude")
	out, _ = runInstall(t, installOptions{Home: plain, Own: skillV1})
	if !strings.Contains(out, "to undo: rm -r "+claudeDest(plain)+"\n") {
		t.Errorf("a plain path is quoted:\n%s", out)
	}
}

// A staging name that is a link is never followed or removed.
func TestSkillInstallLeftoverLink(t *testing.T) {
	home := t.TempDir()
	dest := claudeDest(home)
	installTo(t, dest, skillV1)
	target := t.TempDir()
	os.WriteFile(filepath.Join(target, markerFile), []byte(markerHead), 0o644)
	os.WriteFile(filepath.Join(target, "keep"), []byte("k"), 0o644)
	link := filepath.Join(filepath.Dir(dest), stagingName)
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no links here:", err)
	}
	err := writeSkill(dest, skillV2)
	if err == nil || !strings.Contains(err.Error(), "not ours") {
		t.Fatalf("err = %v", err)
	}
	if fi, e := os.Lstat(link); e != nil || fi.Mode()&fs.ModeSymlink == 0 || !present(filepath.Join(target, "keep")) {
		t.Error("the link or what it points to was touched")
	}
	if slurp(t, filepath.Join(dest, "SKILL.md")) != "one" {
		t.Error("the installed copy was touched")
	}
}
