//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// recordIn runs zoidberg record in the project in the current directory, with
// the lines as the shell's input.
func recordIn(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	cmd := command()
	var out strings.Builder
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"record"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func recordProject(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Version: "v0.0.1"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("SHELL", "/bin/bash")
}

func TestRecordMakesTheAction(t *testing.T) {
	recordProject(t)
	out, err := recordIn(t, "cd /tmp\nexport REGION=eu\nls /dev/null\nfalse\nvim() { :; }\ntrue -u root -pS3cretpw1\nvim /etc/app.conf\necho restart app\nexit\n", "app", "db", "rebuild")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"recorded ", "left out: it only looks", "left out: it failed (exit 1)",
		`true -u root -p"${PASSWORD}"`, "a secret on a command line was replaced by ${PASSWORD}",
		"read the list: a secret in a form no pattern knows is not replaced",
		"created app_db_rebuild_action.go with ", "manual step", "no checks yet",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	src, err := os.ReadFile("app_db_rebuild_action.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "S3cretpw1") || !strings.Contains(string(src), "engine.Manual{") || !strings.Contains(string(src), "`cd /tmp`") {
		t.Errorf("the source:\n%s", src)
	}
	reg, _ := os.ReadFile(registry)
	if !strings.Contains(string(reg), "appDbRebuild()") {
		t.Errorf("not registered:\n%s", reg)
	}
	// Nothing was left in the temporary folder, and nothing was kept of the secret.
	if dirs, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "*")); len(dirs) != 0 {
		t.Errorf("left behind: %v", dirs)
	}
	// Doing it again for the same action is refused before a shell starts.
	if out, err := recordIn(t, "exit\n", "app", "db", "rebuild"); err == nil || !strings.Contains(err.Error(), "already exists") || strings.Contains(out, "recording ") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestRecordSaveWritesTheCleanedList(t *testing.T) {
	recordProject(t)
	file := filepath.Join(t.TempDir(), "list.sh")
	out, err := recordIn(t, "cd /tmp\nexport T_TOKEN=abcdef123456\ntrue -u a:abcdef123456 x\nexit\n", "app", "db", "rebuild", "--save", file)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "abcdef123456") || !strings.Contains(string(b), `true -u a:"${T_TOKEN}" x`) {
		t.Errorf("the saved list:\n%s", b)
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if _, err := os.Stat("app_db_rebuild_action.go"); err == nil {
		t.Error("--save made the action")
	}
	if !strings.Contains(out, "zoidberg new app db rebuild --from "+file) {
		t.Errorf("no way on:\n%s", out)
	}
	// It does not write over a file.
	if _, err := recordIn(t, "exit\n", "app", "db", "x", "--save", file); err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Errorf("err = %v", err)
	}
	// And the list is a script new --from reads as slice 1 does.
	if _, err := readScript(file); err != nil {
		t.Errorf("readScript: %v", err)
	}
}

func TestRecordWithNothingToMakeWritesNothing(t *testing.T) {
	recordProject(t)
	out, err := recordIn(t, "ls /dev/null\nfalse\nexit\n", "app", "db", "rebuild")
	if err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Errorf("err = %v\n%s", err, out)
	}
	if _, err := os.Stat("app_db_rebuild_action.go"); err == nil {
		t.Error("an action was written")
	}
}

func TestRecordWithOnlyStateWritesNothing(t *testing.T) {
	recordProject(t)
	out, err := recordIn(t, "cd /tmp\nexport A=1\nexit\n", "app", "db", "rebuild")
	if err == nil || !strings.Contains(err.Error(), "only lines of state") {
		t.Errorf("err = %v\n%s", err, out)
	}
	if _, err := os.Stat("app_db_rebuild_action.go"); err == nil {
		t.Error("an action was written")
	}
}

func TestRecordRefusals(t *testing.T) {
	recordProject(t)
	for _, tc := range []struct {
		args []string
		env  string
		want string
	}{
		{[]string{"app", "db", "rebuild", "--shell", "fish"}, "", "--shell bash"},
		{[]string{"app", "db", "rebuild"}, "/usr/bin/fish", "--shell bash"},
		{[]string{"help", "db", "rebuild"}, "", "reserved"},
	} {
		if tc.env != "" {
			t.Setenv("SHELL", tc.env)
		}
		if out, err := recordIn(t, "exit\n", tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(out, "recording ") {
			t.Errorf("%v: err = %v\n%s", tc.args, err, out)
		}
	}
	// Outside a project nothing is recorded.
	t.Chdir(t.TempDir())
	if out, err := recordIn(t, "exit\n", "app", "db", "rebuild"); err == nil || !strings.Contains(err.Error(), "zoidberg init") || strings.Contains(out, "recording ") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

func TestRecordASecretAnywhereIsNotInTheListOrTheFiles(t *testing.T) {
	recordProject(t)
	secret := "Zq9-very-secret-9Zq"
	out, err := recordIn(t, "export DB_PASSWORD="+secret+"\ntrue -u u -p"+secret+"\ntrue "+secret+"\nexit\n", "app", "db", "rebuild")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The shell shows what was typed, as a terminal does; what the tool prints after
	// the session does not.
	_, ours, _ := strings.Cut(out, "recorded ")
	if strings.Contains(ours, secret) || !strings.Contains(ours, "${DB_PASSWORD}") {
		t.Errorf("the list has the secret:\n%s", ours)
	}
	files, _ := filepath.Glob("*")
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if strings.Contains(string(b), secret) {
			t.Errorf("%s has the secret", f)
		}
	}
}

// The list says what a here-document is in each shell: whatever the shell hands
// over, a step when the body is there and a manual step when it is not.
func TestRecordAHereDocumentInEachShell(t *testing.T) {
	for _, sc := range shellCases() {
		t.Run(sc.name, func(t *testing.T) {
			recordProject(t)
			s, _, _ := startSession(t, sc.path)
			s.type_("cat > /dev/null <<EOF", "name=a", "EOF")
			probe := s.finish()
			hasBody := false
			for _, c := range probe.caps {
				hasBody = hasBody || strings.Contains(c.Command, "name=a")
			}
			recordProject(t)
			file := filepath.Join(t.TempDir(), "conf")
			out, err := recordIn(t, "cat > "+file+" <<EOF\nname=a\nEOF\necho after\nexit\n", "app", "db", "rebuild", "--shell", sc.path)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			_, ours, _ := strings.Cut(out, "recorded ")
			want := "manual step: a here-document"
			if hasBody {
				want = "(2 more lines)\n        step\n"
			}
			if !strings.Contains(ours, want) {
				t.Errorf("the shell hands over the body: %v; the list lacks %q:\n%s", hasBody, want, ours)
			}
			if b, _ := os.ReadFile(file); string(b) != "name=a\n" {
				t.Errorf("the session itself did not write the file: %q", b)
			}
		})
	}
}

func TestRecordNotes(t *testing.T) {
	recordProject(t)
	out, err := recordIn(t, "echo a\nexit\n", "app", "db", "quick", "--notes")
	if err != nil || !strings.Contains(out, "lint lists the 1 step without one") {
		t.Fatalf("%v\n%s", err, out)
	}
}
