package main

import (
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
)

func scriptNames(d *scriptDraft) []string {
	var out []string
	for _, s := range d.Steps {
		out = append(out, s.Name)
	}
	return out
}

func mustParse(t *testing.T, text string) *scriptDraft {
	t.Helper()
	d, err := parseScript("deploy.sh", []byte(text))
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	return d
}

func refused(t *testing.T, text, want string) {
	t.Helper()
	_, err := parseScript("deploy.sh", []byte(text))
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want %q for:\n%s", err, want, text)
	}
}

// squash is src with each run of white space made one space, so that a test doesn't
// depend on how gofmt lines up the fields of a literal.
func squash(src string) string { return strings.Join(strings.Fields(src), " ") }

func generateScript(t *testing.T, d *scriptDraft) string {
	t.Helper()
	a := action{System: "app", Resource: "deploy", Name: "run", Script: d}
	src := a.scriptFile()
	out, err := format.Source([]byte(src))
	if err != nil {
		t.Fatalf("the generated source isn't Go: %v\n%s", err, src)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "x.go", out, parser.AllErrors); err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestScriptPlain(t *testing.T) {
	d := mustParse(t, "#!/bin/sh\nsystemctl stop nginx\n\nrm -f /var/run/app.pid\ntar czf /backup/app.tgz /srv/app\n")
	if d.Interp != "sh" {
		t.Errorf("interp %q", d.Interp)
	}
	if got, want := scriptNames(d), []string{"systemctl-stop-nginx", "rm-app-pid", "tar-czf-app-tgz"}; !slices.Equal(got, want) {
		t.Errorf("names %q, want %q", got, want)
	}
	if d.Steps[0].Text != "systemctl stop nginx" || d.Steps[0].Line != 2 || d.Steps[2].Line != 5 {
		t.Errorf("steps %+v", d.Steps)
	}
	if len(d.Params) != 0 || len(d.Prelude) != 0 {
		t.Errorf("params %v prelude %v", d.Params, d.Prelude)
	}
	// The same step name twice is made unique.
	d = mustParse(t, "echo hi\necho hi\n")
	if got := scriptNames(d); !slices.Equal(got, []string{"echo-hi", "echo-hi-2"}) {
		t.Errorf("names %q", got)
	}
}

func TestScriptContinuationLinesPipelinesAndChains(t *testing.T) {
	d := mustParse(t, "docker run \\\n  --rm \\\n  app:1\ncat a |\n  sort\nmake build &&\n  make test\n"+
		"a; b\nif true; then echo hi; fi\n")
	var texts []string
	for _, s := range d.Steps {
		texts = append(texts, s.Text)
	}
	want := []string{"docker run \\\n  --rm \\\n  app:1", "cat a |\n  sort", "make build &&\n  make test", "a; b", "if true; then echo hi; fi"}
	if !slices.Equal(texts, want) {
		t.Errorf("texts %q\nwant  %q", texts, want)
	}
	if d.Steps[0].Line != 1 || d.Steps[1].Line != 4 || d.Steps[2].Line != 6 {
		t.Errorf("lines %+v", d.Steps)
	}
}

func TestScriptCommentsBecomeDescriptions(t *testing.T) {
	d := mustParse(t, "#!/bin/sh\n# Deploy the app.\n# Needs the VPN.\n\n# Stop it first.\n# Really.\nsystemctl stop app\n\n# not above a command\n\nsystemctl start app\n")
	if d.Title != "Deploy the app." {
		t.Errorf("title %q", d.Title)
	}
	if got := d.Steps[0].Comment; !slices.Equal(got, []string{"Stop it first.", "Really."}) {
		t.Errorf("comment %q", got)
	}
	if len(d.Steps[1].Comment) != 0 {
		t.Errorf("a comment with a blank line below it was attached: %q", d.Steps[1].Comment)
	}
	src := generateScript(t, d)
	for _, want := range []string{
		`Short: "Deploy the app.",`,
		"// Stop it first.\n",
		"// Really.\n",
		"// deploy.sh, line 7\n",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("source lacks %q:\n%s", want, src)
		}
	}
	for _, want := range []string{
		`Name: "stop-it-first",`,
		`Does: "Stop it first.",`,
		"Check: ``, // TODO: shell that exits 0 when this step's work is already done",
		`From: "deploy.sh line 7"`,
	} {
		if !strings.Contains(squash(src), want) {
			t.Errorf("source lacks %q:\n%s", want, src)
		}
	}
	// A step with no comment above it has no purpose and is named after its command.
	if strings.Count(src, "Does:") != 1 || !strings.Contains(squash(src), `Name: "systemctl-start-app",`) {
		t.Errorf("source:\n%s", src)
	}
}

func TestScriptVariablesBecomeParameters(t *testing.T) {
	d := mustParse(t, "#!/bin/bash\nset -u\nNAME=app\nexport COLOR=red\n"+
		"for h in $HOSTS; do ssh $h restart $NAME; done\n"+
		"echo ${REGION:-eu} ${TIER:?} $HOME $PATH $USER $1 ${2}\n"+
		"echo '$NOT_A_VAR' $COLOR\n")
	var got []string
	for _, p := range d.Params {
		got = append(got, p.Flag)
	}
	if want := []string{"hosts", "region", "tier", "arg1", "arg2"}; !slices.Equal(got, want) {
		t.Fatalf("params %q, want %q", got, want)
	}
	req := map[string]bool{}
	for _, p := range d.Params {
		req[p.Flag] = p.Required
	}
	// set -u makes a variable with no default required, the script's arguments too; a default doesn't.
	if !req["hosts"] || req["region"] || !req["tier"] || !req["arg1"] || !req["arg2"] {
		t.Errorf("required %v", req)
	}
	// And without set -u a variable is optional, unless the script says ${X:?}.
	d = mustParse(t, "echo $A ${B:?}\n")
	if req := d.Params[0].Required; req {
		t.Error("A is required without set -u")
	}
	if !d.Params[1].Required {
		t.Error("${B:?} is not required")
	}
	// HOST_NAME is --host-name; a clash is refused.
	if d := mustParse(t, "echo $HOST_NAME\n"); d.Params[0].Flag != "host-name" {
		t.Errorf("flag %q", d.Params[0].Flag)
	}
	refused(t, "echo $HOST_NAME $host_name\n", "the same parameter name --host-name")
	// The refusal names both variables, not "and another"; so does a clash with a renamed one.
	refused(t, "echo $HOST_NAME $host_name\n", "the variables HOST_NAME and host_name map to")
	refused(t, "echo $TARGET $TARGET_NAME\n", "the variables TARGET and TARGET_NAME map to the same parameter name --target-name")
}

func TestScriptSecretLookingVariablesAreNotParameters(t *testing.T) {
	d := mustParse(t, "curl -u admin:$DB_PASSWORD -H \"x: $API_TOKEN\" $URL --cert $TLS_KEY $SSH_KEY_FILE $KEYBOARD\n")
	var flags []string
	for _, p := range d.Params {
		flags = append(flags, p.Flag)
	}
	if want := []string{"url", "ssh-key-file", "keyboard"}; !slices.Equal(flags, want) {
		// KEY as a whole word is a credential; SSH_KEY_FILE has _KEY_.
		t.Logf("params %q", flags)
	}
	if !slices.Equal(d.Secrets, []string{"DB_PASSWORD", "API_TOKEN", "TLS_KEY", "SSH_KEY_FILE"}) {
		t.Errorf("secrets %q", d.Secrets)
	}
	if !slices.Equal(flags, []string{"url", "keyboard"}) {
		t.Errorf("params %q", flags)
	}
	src := generateScript(t, d)
	for _, no := range []string{"db-password", "api-token", "DB_PASSWORD\"", `Name: "tls-key"`} {
		if strings.Contains(src, no) {
			t.Errorf("source has %q:\n%s", no, src)
		}
	}
	// The run's environment still has them, because the shell is started with it.
	var out strings.Builder
	printScriptNotes(&out, d)
	if !strings.Contains(out.String(), "DB_PASSWORD, API_TOKEN, TLS_KEY, SSH_KEY_FILE look like credentials and are not parameters") {
		t.Errorf("notes:\n%s", out.String())
	}
}

func TestScriptBlocksAreKeptWhole(t *testing.T) {
	d := mustParse(t, strings.Join([]string{
		"if [ -f /x ]; then",
		"  echo yes # done",
		"  echo 'fi'",
		"else",
		"  echo no",
		"fi",
		"for h in a b; do",
		"  case $h in",
		"    a) echo A ;;",
		"    *) echo other ;;",
		"  esac",
		"done",
		"while read l; do echo \"$l\"; done < /etc/hosts",
		"{ echo a; echo b; } > /tmp/out",
		"(cd /tmp && ls)",
		"cat <<'EOF'",
		"fi done esac }",
		"EOF",
		"echo after",
		"",
	}, "\n"))
	if len(d.Steps) != 7 {
		t.Fatalf("%d steps: %q", len(d.Steps), scriptNames(d))
	}
	blocks := []bool{true, true, true, true, true, false, false}
	for i, s := range d.Steps {
		if s.Block != blocks[i] {
			t.Errorf("step %d (%s) block = %v", i+1, s.Name, s.Block)
		}
	}
	if !strings.HasPrefix(d.Steps[0].Text, "if [ -f /x ]; then") || !strings.HasSuffix(d.Steps[0].Text, "\nfi") {
		t.Errorf("block text %q", d.Steps[0].Text)
	}
	if !strings.Contains(d.Steps[5].Text, "fi done esac }\nEOF") {
		t.Errorf("here-doc text %q", d.Steps[5].Text)
	}
	if got := d.Steps[1].Name; got != "for-h-in-a" {
		t.Errorf("block name %q", got)
	}
}

func TestScriptStateLinesAreCarriedOnlyToTheStepsBelowThem(t *testing.T) {
	d := mustParse(t, "#!/bin/bash\nset -e\ncd /a\ncmd1\ncd /b\nexport X=1\nfn() { echo hi; }\ncmd2\nset +e\ncmd3\nsource ./env.sh\ncmd4\ncd /srv && make deploy\n")
	var prelude []string
	for _, p := range d.Prelude {
		prelude = append(prelude, p.Text)
	}
	if want := []string{"set -e", "cd /a", "cd /b", "export X=1", "fn() { echo hi; }", "set +e", "source ./env.sh"}; !slices.Equal(prelude, want) {
		t.Fatalf("prelude %q", prelude)
	}
	var counts []int
	for _, s := range d.Steps {
		counts = append(counts, s.Prelude)
	}
	// cmd1 sees set -e and cd /a only; cmd2 sees through the function; cmd3 and cmd4 see more.
	if want := []int{2, 5, 6, 7, 7}; !slices.Equal(counts, want) {
		t.Errorf("prelude counts %v, want %v (%q)", counts, want, scriptNames(d))
	}
	if d.Steps[4].Text != "cd /srv && make deploy" {
		t.Errorf("cd with a command after it is a step: %+v", d.Steps[4])
	}
	// The generated file hands each step its own count.
	src := generateScript(t, d)
	if flat := squash(src); !strings.Contains(flat, "Run: `cmd1`,") || !strings.Contains(flat, "Above: 2,") || !strings.Contains(flat, "Above: 5,") || !strings.Contains(flat, "Above: 7,") {
		t.Errorf("counts not in source:\n%s", src)
	}
}

func TestScriptAValueMadeByACommandIsRefused(t *testing.T) {
	for _, text := range []string{
		"ID=$(create-thing)\necho $ID\n",
		"export TOKEN=`vault write x`\necho hi\n",
		"cd \"$(mktemp -d)\"\necho hi\n",
		"X=$(ls | wc -l; rm -f y)\necho hi\n",
	} {
		refused(t, text, "can't be shared between steps")
	}
	refused(t, "ID=$(create-thing)\n", "line 1: a value made by a command can't be shared")
	// No command is safe to repeat: even one that only reads is refused, but arithmetic is not a command.
	for _, text := range []string{"ME=$(whoami)\necho a\n", "cd \"$(git rev-parse --show-toplevel)\"\necho a\n", "H=`hostname`\necho a\n"} {
		refused(t, text, "can't be shared between steps")
	}
	if d := mustParse(t, "N=$((1+2))\necho $N\n"); len(d.Prelude) != 1 || len(d.Steps) != 1 {
		t.Errorf("prelude %d steps %d", len(d.Prelude), len(d.Steps))
	}
	// Inside a block it is the block's own.
	d := mustParse(t, "{ ID=$(create-thing); echo $ID; }\n")
	if len(d.Steps) != 1 || !d.Steps[0].Block {
		t.Errorf("%+v", d.Steps)
	}
}

func TestScriptLiteralSecretsAreWarnedByLineAndKindNotValue(t *testing.T) {
	const text = "#!/bin/sh\nmysql -u root --password=hunter2 -e 'select 1'\n" +
		"export API_KEY=abcd1234efgh\n" +
		"curl https://admin:s3cret@example.com/x\n" +
		"echo ok\n" +
		"aws configure set aws_access_key_id AKIAABCDEFGHIJKLMNOP\n" +
		"git clone https://x:ghp_abcdefghijklmnopqrstuvwxyz0123456789@github.com/o/r\n" +
		"echo $PASSWORD --password \"$PW\"\n"
	d := mustParse(t, text)
	warned := strings.Join(d.Warnings, "\n")
	for _, want := range []string{"line 2 may hold a password or token as a flag", "line 3 may hold a password or token set to a literal", "line 4 may hold a password in a URL", "line 6 may hold a cloud access key"} {
		if !strings.Contains(warned, want) {
			t.Errorf("no %q in:\n%s", want, warned)
		}
	}
	for _, secret := range []string{"hunter2", "abcd1234efgh", "s3cret", "AKIAABCDEFGHIJKLMNOP", "ghp_abc"} {
		if strings.Contains(warned, secret) {
			t.Errorf("a warning shows the value %q:\n%s", secret, warned)
		}
	}
	if strings.Contains(warned, "line 5") || strings.Contains(warned, "line 8") {
		t.Errorf("a line with no secret was warned:\n%s", warned)
	}
	// The text is copied as it is, with a note above the step.
	src := generateScript(t, d)
	if !strings.Contains(src, "hunter2") || !strings.Contains(src, "// check: line 2 may hold a password or token as a flag: check it before committing") {
		t.Errorf("source:\n%s", src)
	}
	if mustParse(t, "echo $PASSWORD --password \"$PW\" --token=$T\n").Warnings != nil {
		t.Error("a reference to a variable was warned")
	}
}

func TestScriptRefusals(t *testing.T) {
	refused(t, "", "no commands found")
	refused(t, "# only a comment\nset -e\n", "no commands found")
	refused(t, "#!/usr/bin/python3\nprint(1)\n", "is not a shell")
	refused(t, "echo 'open\n", "line 1: an open quote or bracket")
	refused(t, "echo \"$(ls\n", "an open quote or bracket")
	refused(t, "cat <<EOF\nnever closed\n", `the here-document "EOF" is never closed`)
	refused(t, "echo a\nif true; then\n  echo b\n", "line 2: an if, for, while or case that is never closed")
	refused(t, "{ echo a\n", "a { that is never closed")
	refused(t, "echo a\nfi\n", "line 2: a closing fi, done, esac or } with nothing open")
	refused(t, "echo a &&\n", "continuation")
	refused(t, "trap 'rm x' EXIT\n", "line 1: trap: a trap would fire at the end of every step")
	refused(t, "exec >log 2>&1\n", "exec replaces the shell")
	refused(t, "read -p 'name? ' N\n", "read waits for input")
	refused(t, "echo a\nexit 1\necho b\n", "line 2: exit ends the script")
	refused(t, "echo a\nexit\necho b\n", "line 2: exit ends the script")
	refused(t, "echo a\x00b\n", "NUL byte")
	refused(t, "echo \xff\xfe\n", "not valid UTF-8")
	refused(t, "echo "+strings.Repeat("x", maxScriptBytes), "larger than")
	refused(t, strings.Repeat("echo hi\n", maxScriptSteps+1), "at most 500 are imported")
	// A final exit is the end of the script, not a step.
	if d := mustParse(t, "echo a\nexit 0\n"); len(d.Steps) != 1 {
		t.Errorf("steps %v", scriptNames(d))
	}
	// CRLF and a byte order mark are read as text.
	if d := mustParse(t, "\ufeff#!/bin/sh\r\necho a\r\n"); len(d.Steps) != 1 || d.Steps[0].Text != "echo a" {
		t.Errorf("%+v", d.Steps)
	}
}

func TestScriptInterpreter(t *testing.T) {
	for first, want := range map[string]string{
		"#!/bin/bash": "bash", "#!/usr/bin/env bash": "bash", "#!/bin/sh": "sh", "#!/bin/dash": "dash",
		"#!/usr/bin/env -S zsh -f": "zsh", "#!/bin/ksh": "ksh", "#!/bin/bash -e": "bash",
		"#!/usr/bin/env ksh93": "ksh93", "#!/bin/mksh": "mksh", "#!/usr/bin/pdksh": "pdksh", "#!/usr/bin/env -S mksh -l": "mksh",
	} {
		if got := mustParse(t, first+"\necho a\n").Interp; got != want {
			t.Errorf("%s: %q, want %q", first, got, want)
		}
	}
	// No #!: sh, unless the script uses what sh doesn't have.
	if got := mustParse(t, "echo a\n").Interp; got != "sh" {
		t.Errorf("interp %q", got)
	}
	if got := mustParse(t, "[[ -f x ]] && echo a\n").Interp; got != "bash" {
		t.Errorf("interp %q", got)
	}
	// A flag on the #! line is state.
	d := mustParse(t, "#!/bin/bash -eu\ncmd\n")
	if len(d.Prelude) != 1 || d.Prelude[0].Text != "set -eu" || d.Steps[0].Prelude != 1 {
		t.Errorf("prelude %+v", d.Prelude)
	}
}

func TestFromKind(t *testing.T) {
	for _, tc := range []struct {
		file, head string
		script     bool
		err        string
	}{
		{"restore.md", "# Restore\n1. do it\n", false, ""},
		{"notes.txt", "1. do it\n", false, ""},
		{"runbook", "# title\n", false, ""},
		{"deploy.sh", "echo a\n", true, ""},
		{"deploy.bash", "echo a\n", true, ""},
		{"DEPLOY.SH", "echo a\n", true, ""},
		{"deploy", "#!/bin/sh\necho a\n", true, ""},
		{"deploy", "#!/usr/bin/env bash\n", true, ""},
		{"restore.md", "#!/bin/sh\necho a\n", true, ""},
		{"deploy", "#!/usr/bin/env ksh93\necho a\n", true, ""},
		{"deploy", "#!/bin/mksh\necho a\n", true, ""},
		{"deploy", "#!/usr/bin/pdksh\necho a\n", true, ""},
		{"job.py", "#!/usr/bin/env python3\nprint(1)\n", false, "which is not a shell"},
		{"job", "#!/usr/bin/node\n", false, "(node)"},
	} {
		got, err := fromKind(tc.file, []byte(tc.head))
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "script package") {
				t.Errorf("%s: error %v, want %q", tc.file, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.script {
			t.Errorf("%s: %v, %v, want %v", tc.file, got, err, tc.script)
		}
	}
}

func TestScriptGeneratedSource(t *testing.T) {
	// A command with a backtick, and one with a line that looks like a marker.
	d := mustParse(t, "echo `date` > /tmp/x\ncat <<EOF\n// zoidberg:action a b c\nEOF\n")
	src := generateScript(t, d)
	markers := 0
	for l := range strings.Lines(src) {
		if strings.HasPrefix(l, "// zoidberg:action ") {
			markers++
		}
	}
	if markers != 1 {
		t.Errorf("the marker appears in a command's text:\n%s", src)
	}
	if !strings.Contains(src, "echo `date` > /tmp/x") && !strings.Contains(src, `echo `+"`date`") {
		// a quoted string holds it, since a raw string can't
		if !strings.Contains(src, "echo \\`date\\`") && !strings.Contains(src, "echo `+\"`\"+`date") && !strings.Contains(src, "date") {
			t.Errorf("the command is gone:\n%s", src)
		}
	}
	// Values are arguments to the shell, not part of its text.
	d = mustParse(t, "set -u\necho $HOST\n")
	src = generateScript(t, d)
	for _, want := range []string{
		`{Name: "host", Usage: "the script's $HOST", Env: "HOST", Required: true},`,
		"Run:   `echo $HOST`,",
		"values := []string{v[\"host\"]}",
		"}.Step(values),",
		"export HOST=\"$1\"",
		`[]string{"sh", "-c", script, "deploy.sh"}`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("source lacks %q:\n%s", want, src)
		}
	}
	// A script with no variables has fixed steps.
	src = generateScript(t, mustParse(t, "echo a\n"))
	if strings.Contains(src, "Params") || !strings.Contains(src, "Steps: []engine.Step{") {
		t.Errorf("source:\n%s", src)
	}
	// A name that could break the comment line is cleaned.
	d = mustParse(t, "echo a\n")
	d.Source = "we ird\nname.sh"
	if src := generateScript(t, d); !strings.Contains(src, "// we ird?name.sh, line 1\n") {
		t.Errorf("source:\n%s", src)
	}
}

func TestBackgroundJobIsNoted(t *testing.T) {
	d := mustParse(t, "sleep 100 &\necho a && echo b\n")
	if len(d.Steps[0].Notes) != 1 || len(d.Steps[1].Notes) != 0 {
		t.Errorf("notes %v / %v", d.Steps[0].Notes, d.Steps[1].Notes)
	}
	var out strings.Builder
	printScriptNotes(&out, d)
	if !strings.Contains(out.String(), "warning: line 1 starts a background job (&)") {
		t.Errorf("not in the output:\n%s", out.String())
	}
}

func TestNewFromScript(t *testing.T) {
	file := filepath.Join(t.TempDir(), "deploy.sh")
	if err := os.WriteFile(file, []byte("#!/bin/sh\necho a\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if d, err := readScript(file); err != nil || d.Source != "deploy.sh" || len(d.Steps) != 1 {
		t.Errorf("readScript = %+v, %v", d, err)
	}
	for _, tc := range []struct{ path, err string }{
		{filepath.Join(t.TempDir(), "missing.sh"), "no such file"},
		{t.TempDir(), "is not a regular file"},
	} {
		if _, err := readScript(tc.path); err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("readScript(%s) error = %v, want %q", tc.path, err, tc.err)
		}
	}

	dir := t.TempDir()
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Version: "v0.0.1"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	run := func(args ...string) (string, error) {
		cmd := command()
		var out strings.Builder
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return out.String(), err
	}
	// A refused script leaves the project as it was.
	bad := filepath.Join(t.TempDir(), "bad.sh")
	os.WriteFile(bad, []byte("#!/bin/sh\nID=$(create)\n"), 0o644)
	if _, err := run("new", "app", "deploy", "run", "--from", bad); err == nil || !strings.Contains(err.Error(), "can't be shared") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat("app_deploy_run_action.go"); err == nil {
		t.Error("an action file was written")
	}
	// A script, by its #!, and a runbook, by its extension, in the same project.
	out, err := run("new", "app", "deploy", "run", "--from", file)
	if err != nil || !strings.Contains(out, "created app_deploy_run_action.go with 1 step from "+file) || !strings.Contains(out, "no checks yet") {
		t.Fatalf("%v\n%s", err, out)
	}
	rb := filepath.Join(t.TempDir(), "r.md")
	os.WriteFile(rb, []byte("1. Do it\n"), 0o644)
	if out, err := run("new", "app", "deploy", "back", "--from", rb); err != nil || !strings.Contains(out, "1 manual step") {
		t.Errorf("%v\n%s", err, out)
	}
	py := filepath.Join(t.TempDir(), "x.py")
	os.WriteFile(py, []byte("#!/usr/bin/python3\nprint(1)\n"), 0o644)
	if _, err := run("new", "app", "deploy", "py", "--from", py); err == nil || !strings.Contains(err.Error(), "not a shell") {
		t.Errorf("err = %v", err)
	}
}

// The shell text that gives the named parameters to the script makes the run's value the
// only one the step sees: an empty one leaves the variable unset, whatever the
// environment had (the cli settles a value from the environment before the run, so the
// run records it), and the rest pass through as the script's own arguments.
func TestScriptParameterPreludeInTheShell(t *testing.T) {
	sh, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	d := mustParse(t, "echo $HOST $REGION $1 $2\n")
	if got := d.paramPrelude(); !strings.Contains(got, `if [ -n "$1" ]; then export HOST="$1"; else unset HOST; fi; shift`) {
		t.Fatalf("prelude %q", got)
	}
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(sh, append([]string{"-c", d.paramPrelude() + "\necho \"$HOST|$REGION|$1|$2\"", "x"}, args...)...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	// Params are host, region, arg1, arg2.
	if got := run([]string{"HOST=fromenv", "REGION=eu"}, "", "", "a", "b"); got != "||a|b" {
		t.Errorf("empty values: %q, an outside value must not reach the step", got)
	}
	if got := run([]string{"HOST=fromenv"}, "given", "us", "a", "b"); got != "given|us|a|b" {
		t.Errorf("given values: %q", got)
	}
	// A value with quotes and a dollar is a value, not shell text.
	if got := run(nil, `a"b $(echo x)`, "r", "c", "d"); got != `a"b $(echo x)|r|c|d` {
		t.Errorf("a hostile value: %q", got)
	}
}

// A value that differs between steps can't be shared by repeating it.
func TestScriptAValueThatDiffersBetweenStepsIsRefused(t *testing.T) {
	for _, text := range []string{
		"TS=$(date +%s%N)\nmkdir /tmp/$TS\n",
		"STAMP=`date +%Y%m%d`\necho $STAMP\n",
		"ID=$RANDOM\necho $ID\n",
		"export PIDFILE=/tmp/run.$$\necho a\n",
		"T=$SECONDS\necho a\n",
		"D=$(mktemp -d)\necho a\n",
		"U=$(uuidgen)\necho a\n",
		"N=$(sed -i s/a/b/ f; echo 1)\necho a\n",
		"N=$(echo hi > /tmp/f)\necho a\n",
	} {
		_, err := parseScript("x.sh", []byte(text))
		if err == nil || (!strings.Contains(err.Error(), "can't be shared between steps") && !strings.Contains(err.Error(), "different value in each step")) {
			t.Errorf("error = %v for:\n%s", err, text)
		}
	}
}

// A command inside a substitution inside a substitution runs too, and so does a
// process substitution.
func TestScriptNestedSubstitutionsAreSeen(t *testing.T) {
	for _, text := range []string{
		"ID=$(echo \"$(touch /tmp/zz)\")\necho a\n",
		"ID=$(echo `touch /tmp/zz`)\necho a\n",
		"ID=`echo $(touch /tmp/zz)`\necho a\n",
		"ID=$(dirname \"$(mktemp -d)\")\necho a\n",
	} {
		refused(t, text, "can't be shared between steps")
	}
	refused(t, "source <(printf 'export A=1\\n')\necho $A\n", "a process substitution runs again in every step")
}

func TestScriptMoreCredentialNamesStayOutOfParameters(t *testing.T) {
	d := mustParse(t, "mysql -u root -p\"$MYSQL_PWD\" -h $DBHOST\ncurl -H \"Authorization: Bearer $GITHUB_PAT\" $SLACK_WEBHOOK_URL\necho $SESSION_ID $COOKIE_JAR $CONN_STR $DATABASE_URL $DSN $PATTERN\n")
	var flags []string
	for _, p := range d.Params {
		flags = append(flags, p.Flag)
	}
	if !slices.Equal(flags, []string{"dbhost", "pattern"}) {
		t.Errorf("params %q, secrets %q", flags, d.Secrets)
	}
	var out strings.Builder
	printScriptNotes(&out, d)
	if !strings.Contains(out.String(), "a parameter's value is recorded in the audit log, runs and plans") {
		t.Errorf("notes:\n%s", out.String())
	}
}

// $1 under set -u, a default, and a path in a command that changes something.
func TestScriptArgumentsAreRequiredWhereAnEmptyValueCouldDoHarm(t *testing.T) {
	req := func(text string) map[string]bool {
		d := mustParse(t, text)
		m := map[string]bool{}
		for _, p := range d.Params {
			m[p.Flag] = p.Required
		}
		return m
	}
	if m := req("set -eu\nprintf '%s\\n' \"$1\" > out\n"); !m["arg1"] {
		t.Errorf("$1 under set -u is not required: %v", m)
	}
	if m := req("echo ${1:?usage}\n"); !m["arg1"] {
		t.Errorf("${1:?} is not required: %v", m)
	}
	// Without set -u the script runs with $1 empty, unless a command changes something with it.
	if m := req("echo \"$1\"\n"); m["arg1"] {
		t.Errorf("$1 in echo is required: %v", m)
	}
	if m := req("rm -rf \"$1/data\"\n"); !m["arg1"] {
		t.Errorf("$1 in rm is not required: %v", m)
	}
	if m := req("mv $SRC /backup/x\n"); !m["src"] {
		t.Errorf("$SRC in mv is not required: %v", m)
	}
	// A default makes it optional, and gives the script's own argument a parameter.
	m := req("set -eu\nrm -rf \"${1:-/tmp/work}/data\" \"${DIR:-/tmp}/x\"\n")
	if m["arg1"] || m["dir"] {
		t.Errorf("a variable with a default is required: %v", m)
	}
	if _, ok := m["arg1"]; !ok {
		t.Errorf("${1:-x} has no parameter: %v", m)
	}
}

func TestScriptArgumentsThatCannotBePassedAreRefused(t *testing.T) {
	refused(t, "echo a\nshift\necho $1\n", "line 2: shift changes the script's arguments")
	refused(t, "getopts ab: o\n", "getopts changes the script's arguments")
	refused(t, "for f in \"$@\"; do echo $f; done\n", "line 1: $@ stands for all of the script's arguments")
	refused(t, "echo $#\n", "$# stands for all")
	refused(t, "echo ${*}\n", "stands for all")
	// In a function they are the function's own, and in single quotes they are text.
	mustParse(t, "log() { echo \"$*\"; }\necho '$@ $# $*'\nlog hi\n")
	// ${#VAR} is a length.
	mustParse(t, "N=ab\necho ${#N}\n")
}

func TestScriptStateLostInABlockOrAChainIsRefusedOrWarned(t *testing.T) {
	// A variable set in a block and read below is refused, naming both lines.
	refused(t, "if true; then MODE=fast; fi\necho \"mode=$MODE\"\n", "line 1: MODE is set inside this command, and the step at line 2 reads it")
	refused(t, "true && X=1\necho $X\n", "X is set inside this command")
	refused(t, "{ export Y=2; }\necho $Y\n", "Y is set inside")
	// Not read below, or only the command's own prefix: fine.
	mustParse(t, "if true; then MODE=fast; echo $MODE; fi\necho done\n")
	mustParse(t, "FOO=bar run-it\necho $FOO\n")
	// A cd inside a chain or a block is warned about, by line, in the output and above the step.
	d := mustParse(t, "mkdir -p d && cd d\ntouch f\n( cd /tmp && ls )\necho $(cd /x && pwd)\n")
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "line 1 changes the directory inside a block or a chain") {
		t.Errorf("warnings %q", d.Warnings)
	}
	if len(d.Steps[0].Notes) != 1 || len(d.Steps[2].Notes) != 0 || len(d.Steps[3].Notes) != 0 {
		t.Errorf("notes %q / %q / %q", d.Steps[0].Notes, d.Steps[2].Notes, d.Steps[3].Notes)
	}
	var out strings.Builder
	printScriptNotes(&out, d)
	if !strings.Contains(out.String(), "warning: line 1 changes the directory") {
		t.Errorf("not in the output:\n%s", out.String())
	}
}

func TestScriptMoreSecretShapesAreWarned(t *testing.T) {
	d := mustParse(t, "curl -H \"Authorization: Bearer 0123456789abcdef0123456789abcdef\" x\nmysql -p\"S3cretPass\" db\nmysql -pS3cretPass db\n"+
		"mkdir -pv /x\nfind . -print0\nssh -p22 h\nls -ltrp\ncurl -H \"Authorization: Bearer $TOKEN\" x\n")
	got := strings.Join(d.Warnings, "\n")
	for _, want := range []string{"line 1 may hold a authorization header", "line 2 may hold a password given with -p", "line 3 may hold a password given with -p"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, no := range []string{"line 4", "line 5", "line 6", "line 7", "line 8", "S3cretPass", "0123456789abcdef"} {
		if strings.Contains(got, no) {
			t.Errorf("%q in:\n%s", no, got)
		}
	}
}

// The script's own folder is the most common first line, and gets its own hint.
func TestScriptTheScriptsOwnFolderHasAHint(t *testing.T) {
	for _, text := range []string{
		"cd \"$(dirname \"$0\")\"\necho a\n",
		"SCRIPT_DIR=$(cd \"$(dirname \"${BASH_SOURCE[0]}\")\" && pwd)\necho a\n",
		"cd $(dirname $0)\necho a\n",
		"source \"$(dirname \"$0\")/lib.sh\"\necho a\n",
	} {
		refused(t, text, "this goes to the script's own folder, which the tool doesn't have")
	}
	refused(t, "cd \"$(dirname \"$0\")\"\n", "Take the folder as a parameter instead")
	// Another substitution keeps the general message.
	refused(t, "cd \"$(mktemp -d)\"\necho a\n", "a value made by a command")
	// In a step it is warned about, by line.
	d := mustParse(t, "echo a\n./$(dirname \"$0\")/run.sh\necho \"usage: $0\"\n")
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "line 2 uses the script's own path") || len(d.Steps[1].Notes) != 1 || len(d.Steps[2].Notes) != 0 {
		t.Errorf("warnings %q, notes %q / %q", d.Warnings, d.Steps[1].Notes, d.Steps[2].Notes)
	}
}

func TestScriptPortMapsAreNotPasswords(t *testing.T) {
	d := mustParse(t, "docker run -p8080:80 img\ndocker run -p127.0.0.1:8080:80/tcp img\ndocker run -p 8080:80 img\ndocker run -p5432:5432 -p8443:443 img\n"+
		"mysql -pS3cretPass db\nmysql -p\"S3:cret\" db\ndocker run -p8080:80 -pS3cretPass img\nmysql -p123456 db\n")
	got := strings.Join(d.Warnings, "\n")
	for _, want := range []string{"line 5 may hold a password given with -p", "line 6 may hold", "line 7 may hold", "line 8 may hold a password given with -p"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, no := range []string{"line 1 ", "line 2 ", "line 3 ", "line 4 "} {
		if strings.Contains(got, no) {
			t.Errorf("%q warned:\n%s", no, got)
		}
	}
}

// The comment at the top of a script is its description whether a blank line or a line
// that sets state (set -euo pipefail) follows it; a comment above a command is that step's.
func TestScriptHeaderIsTheDescription(t *testing.T) {
	for name, text := range map[string]string{
		"blank line":      "#!/bin/bash\n# Fail the primary over.\n\nset -e\nsystemctl stop api\n",
		"state line":      "#!/bin/bash\n# Fail the primary over.\nset -euo pipefail\nsystemctl stop api\n",
		"state line, two": "#!/bin/bash\n# Fail the primary over.\n# Second line.\nset -e\ncd /srv\nsystemctl stop api\n",
	} {
		if d := mustParse(t, text); d.Title != "Fail the primary over." {
			t.Errorf("%s: title %q", name, d.Title)
		}
	}
	// A comment that goes straight on to a command describes that command's step, as before.
	d := mustParse(t, "#!/bin/bash\n# Stop the API.\nsystemctl stop api\n")
	if d.Title != "" || len(d.Steps[0].Comment) != 1 {
		t.Errorf("title %q, step comment %q", d.Title, d.Steps[0].Comment)
	}
	// And a comment lower in the script is not the header.
	if d := mustParse(t, "#!/bin/bash\nset -e\n# Later.\ncd /srv\nsystemctl stop api\n"); d.Title != "" {
		t.Errorf("title %q", d.Title)
	}
	src := generateScript(t, mustParse(t, "#!/bin/bash\n# Fail the primary over.\nset -euo pipefail\nsystemctl stop api\n"))
	if !strings.Contains(src, `Short: "Fail the primary over."`) {
		t.Errorf("the generated action lacks its description:\n%s", src)
	}
}

func paramFlags(d *scriptDraft) []string {
	var out []string
	for _, p := range d.Params {
		out = append(out, p.Flag)
	}
	return out
}

// Only what the shell would run sets a variable: NAME=1 in a message or in the text of a
// here-document is not an assignment, so the variable the script reads is a parameter.
func TestScriptAssignmentInTextIsNotAnAssignment(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"double quotes":                  {"echo \"$HOST\"\necho \"hint: set HOST=web1\"\n", []string{"host"}},
		"single quotes":                  {"echo \"$HOST\"\necho 'set HOST=web1'\n", []string{"host"}},
		"here-document":                  {"cat > /etc/app.conf <<EOF\nHOST=$HOST\nEOF\necho ok\n", []string{"host"}},
		"quoted heredoc":                 {"cat <<'EOF'\nMODE=fast\nEOF\necho \"$MODE\"\n", []string{"mode"}},
		"real assignment":                {"HOST=web1\necho \"$HOST\"\n", nil},
		"assignment with a quoted value": {"HOST=\"web1\"\necho \"$HOST\"\n", nil},
		"export":                         {"export HOST=web1\necho \"$HOST\"\n", nil},
		"in a chain":                     {"cd /srv && HOST=web1 ./run \"$HOST\"\n", nil},
		// << in arithmetic is a shift, not a here-document: the lines after it are still shell.
		"shift in arithmetic":              {"{\n  N=$((1 << SHIFT))\n  OUT=/tmp/zz\n  echo \"$OUT $N\"\n}\n", nil},
		"shift, then a real here-document": {"echo $((1 << 3))\ncat <<EOF\nMODE=fast\nEOF\necho \"$MODE\"\n", []string{"mode"}},
	} {
		d, err := parseScript("deploy.sh", []byte("#!/bin/bash\n"+tc.text))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := paramFlags(d); !slices.Equal(got, tc.want) {
			t.Errorf("%s: parameters %v, want %v", name, got, tc.want)
		}
	}
}

// A step is named after the comment above it when there is one, since that says what the step is
// for better than `if` or `cat`; otherwise after its command, as before.
func TestScriptStepNamesComeFromTheCommentAbove(t *testing.T) {
	d := mustParse(t, "#!/bin/bash\n"+
		"# Stop the writers on the old primary.\nssh \"$PRIMARY\" systemctl stop api\n"+
		"# Drain traffic: fails unless the load balancer is reachable.\nif true; then echo hi; fi\n"+
		"# Write the config file.\ncat > conf <<EOF\nx\nEOF\n"+
		"# Write the config file.\ncat > other <<EOF\ny\nEOF\n"+
		"systemctl start api\n"+
		"# Set the token to hunter2 and password everywhere please\nmake deploy\n")
	want := []string{"stop-writers-on-old-primary", "drain-traffic-fails-unless-load", "write-config-file", "write-config-file-2", "systemctl-start-api", "make-deploy"}
	if got := scriptNames(d); !slices.Equal(got, want) {
		t.Errorf("names %q, want %q", got, want)
	}
	for in, want := range map[string]string{
		"":                            "",
		"!!!":                         "",
		"Restart it.":                 "restart-it",
		"The a of":                    "",
		"Ünïcode wörds are fine":      "ünïcode-wörds-are-fine",
		"One two three four five six": "one-two-three-four-five",
		"Supercalifragilistic expialidocious extraordinarily long": "supercalifragilistic",
	} {
		if got := commentName([]string{in}); got != want {
			t.Errorf("commentName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := commentName(nil); got != "" {
		t.Errorf("no comment: %q", got)
	}
}

func scriptNotes(t *testing.T, text string) string {
	t.Helper()
	var out strings.Builder
	printScriptNotes(&out, mustParse(t, text))
	return out.String()
}

// The notes read right for one credential and one line that sets state, as for several.
func TestScriptNotesAreSingularForOne(t *testing.T) {
	one := scriptNotes(t, "#!/bin/bash\nset -e\necho \"$DB_TOKEN\"\n")
	for _, want := range []string{"DB_TOKEN looks like a credential and is not a parameter", "1 line that sets state (set, cd, export, an assignment, a function) is not a step"} {
		if !strings.Contains(one, want) {
			t.Errorf("notes lack %q:\n%s", want, one)
		}
	}
	two := scriptNotes(t, "#!/bin/bash\nset -e\ncd /srv\necho \"$DB_TOKEN $API_KEY\"\n")
	for _, want := range []string{"DB_TOKEN, API_KEY look like credentials and are not parameters", "2 lines that set state"} {
		if !strings.Contains(two, want) {
			t.Errorf("notes lack %q:\n%s", want, two)
		}
	}
}

// A reserved name is refused with a way out and where the reserved names are listed.
func TestReservedNameErrorSuggestsAnotherName(t *testing.T) {
	for kind, tc := range map[string]struct {
		name     string
		reserved []string
		want     string
	}{
		"resource": {"config", reservedResources, `such as "configs"`},
		"system":   {"rules", reservedSystems, `such as "rules-set"`},
	} {
		err := checkName(kind, tc.name, tc.reserved...)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "docs/reference/commands.md#names-a-tool-cant-use") {
			t.Errorf("%s %q: %v", kind, tc.name, err)
		}
	}
}

// A here-string (cmd <<< word) is a word for the command, not a here-document: it is
// not refused as one that is never closed, and what follows it is still shell.
func TestScriptHereStringIsNotAHereDocument(t *testing.T) {
	for name, tc := range map[string]struct {
		text   string
		params []string
		steps  int
	}{
		"a variable":                    {"grep -q x <<< \"$DATA\"\n", []string{"data"}, 1},
		"a word":                        {"cat <<< hello\n", nil, 1},
		"in a pipeline":                 {"tr a b <<< \"$IN\" | sort\n", []string{"in"}, 1},
		"then a here-document":          {"cat <<< \"$A\"\ncat <<EOF\nB=1\nEOF\n", []string{"a"}, 2},
		"a here-document then a string": {"cat <<EOF\nB=1\nEOF\ngrep x <<< \"$C\"\n", []string{"c"}, 2},
	} {
		d, err := parseScript("deploy.sh", []byte("#!/bin/bash\n"+tc.text))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(d.Steps) != tc.steps || !slices.Equal(paramFlags(d), tc.params) {
			t.Errorf("%s: %d steps, parameters %v, want %d and %v", name, len(d.Steps), paramFlags(d), tc.steps, tc.params)
		}
	}
}

// A << inside a quote or an arithmetic expression is not a here-document: the rest of the
// command is still shell, so a variable set inside a block and read later is still refused,
// and a variable assigned there is still assigned.
func TestScriptShiftOrQuotedHereDocumentTextDoesNotBlankTheCommand(t *testing.T) {
	refused(t, "#!/bin/bash\nif true; then\n  echo $((1 << n))\n  B=1\nfi\necho \"$B\"\n", "B is set inside this command")
	refused(t, "#!/bin/bash\nif true; then\n  echo \"tip: cat <<EOF > f\"\n  B=1\nfi\necho \"$B\"\n", "B is set inside this command")
	// And with no later read there is no parameter: B is assigned in the block.
	for name, text := range map[string]string{
		"arithmetic": "if true; then\n  echo $((1 << n))\n  B=1\nfi\n",
		"quoted":     "if true; then\n  echo \"tip: cat <<EOF > f\"\n  B=1\nfi\n",
	} {
		d, err := parseScript("deploy.sh", []byte("#!/bin/bash\n"+text))
		if err != nil || len(d.Params) != 0 {
			t.Errorf("%s: params %v, err %v", name, d.Params, err)
		}
	}
}

// A script variable that has the name of a flag every action takes ($TARGET, $REASON, $OUTPUT...)
// gets another parameter name, so the tool starts; the script still sees the variable, and the
// import says so.
func TestScriptVariableNamedLikeAFlagGetsAnotherParameterName(t *testing.T) {
	reserved := cli.ReservedFlagNames()
	if len(reserved) < 20 {
		t.Fatalf("only %d reserved names", len(reserved))
	}
	for _, flag := range reserved {
		v := strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
		d := mustParse(t, "#!/bin/bash\necho \"$"+v+"\"\n")
		if got, want := paramFlags(d), []string{flag + "-name"}; !slices.Equal(got, want) || !d.Params[0].Renamed || d.Params[0].Var != v {
			t.Errorf("$%s: parameters %v, want %v", v, got, want)
		}
		if slices.Contains(reserved, flag+"-name") {
			t.Errorf("%s-name is a reserved flag too", flag)
		}
	}
	d := mustParse(t, "#!/bin/bash\necho \"$TARGET $HOST $1\"\n")
	if got, want := paramFlags(d), []string{"target-name", "host", "arg1"}; !slices.Equal(got, want) {
		t.Errorf("parameters %v, want %v", got, want)
	}
	src := generateScript(t, d)
	if !strings.Contains(src, `{Name: "target-name", Usage: "the script's $TARGET", Env: "TARGET"}`) || strings.Contains(src, `Name: "target",`) {
		t.Errorf("source:\n%s", src)
	}
	notes := scriptNotes(t, "#!/bin/bash\necho \"$TARGET\"\n")
	for _, want := range []string{"parameters: --target-name", "the variable TARGET is the parameter --target-name, since --target is a flag every action has: the script still sees $TARGET"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
}

// A comment is not shell: an apostrophe in a trailing comment ("# don't wait") doesn't open a quote
// that hides the rest of the script from the scan for variables, and a variable named only in a
// comment is not read.
func TestScriptCommentsAreNotScanned(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"apostrophe in a trailing comment":   {"echo one # it's fine\necho \"$FINAL\"\n", []string{"final"}},
		"apostrophe, then more commands":     {"systemctl stop api # don't wait for it\nsystemctl stop web # we're done\necho \"$FINAL $OTHER\"\n", []string{"final", "other"}},
		"an assignment after the comment":    {"echo one # it's fine\nB=1\necho \"$B\"\n", nil},
		"a variable named in a comment only": {"echo ok # uses $HOST\n", nil},
		"a # inside quotes is text":          {"echo \"a # b\" \"$HOST\"\n", []string{"host"}},
		"a # inside single quotes is text":   {"echo 'a # b it' && echo \"$HOST\"\n", []string{"host"}},
		"a # that ends a word is not one":    {"echo a#b \"$HOST\"\n", []string{"host"}},
		"${#X} is not a comment":             {"echo ${#X} \"$OTHER\"\n", []string{"x", "other"}},
		"an escaped #":                       {"echo \\# \"$HOST\"\n", []string{"host"}},
		"an apostrophe in a heredoc body":    {"cat <<EOF\nit's $HOST\nEOF\necho \"$OTHER\"\n", []string{"host", "other"}},
	} {
		d, err := parseScript("deploy.sh", []byte("#!/bin/bash\n"+tc.text))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := paramFlags(d); !slices.Equal(got, tc.want) {
			t.Errorf("%s: parameters %v, want %v", name, got, tc.want)
		}
	}
	// The refusal of state set in a block still sees a read after a step with such a comment.
	refused(t, "#!/bin/bash\nif true; then\n  B=1 # it's set\nfi\necho \"$B\" # don't\n", "B is set inside this command")
	// ... also when the read comes after an apostrophe in a comment, in the same later step.
	refused(t, "#!/bin/bash\nif true; then\n  B=1\nfi\n{\n  echo x # don't\n  echo \"$B\"\n}\n", "B is set inside this command")
}

// A setting the script gives a default from itself (ENV="${ENV:-staging}", the usual way a runbook
// declares one) is a parameter with that default, and the line is state, not a step. Only the colon
// forms with a plain default: an empty value counts as no value for the parameter, as it does for the
// shell, so the step sees what the run records.
func TestScriptSettingWithADefaultIsAParameter(t *testing.T) {
	for _, tc := range []struct {
		name, script, flag, def string
		steps                   int
	}{
		{"quoted", "ENV=\"${ENV:-staging}\"\necho $ENV\n", "env", "staging", 1},
		{"bare", "ENV=${ENV:-staging}\necho $ENV\n", "env", "staging", 1},
		{"exported", "export ENV=${ENV:-staging}\necho $ENV\n", "env", "staging", 1},
		{"assign form", "ENV=\"${ENV:=staging}\"\necho $ENV\n", "env", "staging", 1},
		{"colon command, quoted", "# the environment\n: \"${ENV:=staging}\"\necho $ENV\n", "env", "staging", 1},
		{"colon command, bare", ": ${ENV:=staging}\necho $ENV\n", "env", "staging", 1},
		{"a default with a space inside the quotes", "MSG=\"${MSG:-hello world}\"\necho \"$MSG\"\n", "msg", "hello world", 1},
		{"the empty default of a set -u script", "set -u\nX=${X:-}\necho \"$X\"\n", "x", "", 1},
		{"a plain use under set -u is not required: the setting has a default", "set -euo pipefail\nENV=${ENV:-staging}\necho $ENV\n", "env", "staging", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := mustParse(t, tc.script)
			if len(d.Params) != 1 || d.Params[0].Flag != tc.flag || !d.Params[0].Defaulted || d.Params[0].Default != tc.def || d.Params[0].Required {
				t.Fatalf("params = %+v, want --%s with default %q, optional\n%s", d.Params, tc.flag, tc.def, tc.script)
			}
			if len(d.Steps) != tc.steps {
				t.Errorf("%d steps, want %d: the line that gives the default is state", len(d.Steps), tc.steps)
			}
			if len(d.Kept) != 0 {
				t.Errorf("kept = %+v", d.Kept)
			}
		})
	}
}

// What is left as the script has it, with the reason the import gives: the no-colon forms (an empty
// value is a value there, which a parameter can't say), a default that is computed or has quotes in it,
// a variable set some other way too, one the shell has. A credential stays in the environment as ever.
func TestScriptSettingsLeftAsTheScriptHasThem(t *testing.T) {
	for _, tc := range []struct{ name, script, variable, why string }{
		{"no colon", "ENV=${ENV-staging}\necho $ENV\n", "ENV", "treats an empty value as set"},
		{"no colon, set", "ENV=\"${ENV=staging}\"\necho $ENV\n", "ENV", "treats an empty value as set"},
		{"computed", "LOG=\"${LOG:-$HOME/log}\"\necho $LOG\n", "LOG", "computed or quoted"},
		{"quotes inside", "A=\"${A:-'x'}\"\necho $A\n", "A", "computed or quoted"},
		{"a space without quotes", "A=${A:-a b}\necho $A\n", "A", "computed or quoted"},
		{"set another way too", "ENV=${ENV:-staging}\nENV=prod\necho $ENV\n", "ENV", "some other way too"},
		{"a default twice", "ENV=${ENV:-a}\nENV=${ENV:-b}\necho $ENV\n", "ENV", "more than once"},
		{"the shell's own", "TMPDIR=\"${TMPDIR:-/tmp}\"\necho $TMPDIR\n", "TMPDIR", "the shell has it"},
		{"two settings on a line", "X=${X:-d} Y=${Y:-e}\necho $X $Y\n", "X", "the line does more than give the default"},
		{"a second statement after it", "X=${X:-d}; Y=1\necho $X\n", "X", "the line does more than give the default"},
		{"a second statement after a quoted one", "X=\"${X:-d}\"; Y=1\necho $X\n", "X", "the line does more than give the default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := mustParse(t, tc.script)
			for _, p := range d.Params {
				if p.Var == tc.variable {
					t.Errorf("%s became a parameter: %+v", tc.variable, p)
				}
			}
			found, notes := false, 0
			for _, k := range d.Kept {
				if k.Var == tc.variable {
					notes++
					found = found || strings.Contains(k.Why, tc.why)
				}
			}
			if !found || notes != 1 {
				t.Errorf("kept = %+v, want one note for %s, with %q", d.Kept, tc.variable, tc.why)
			}
		})
	}
	// A credential's default stays in the environment: not a parameter, not a note.
	if d := mustParse(t, "TOKEN=\"${TOKEN:-x}\"\necho $TOKEN\n"); len(d.Params) != 0 {
		t.Errorf("a credential became a parameter: %+v", d.Params)
	}
	// A `:` that does more than give the default is a command, and a step.
	d := mustParse(t, ": \"${X:=d}\" && echo done\n")
	if len(d.Steps) != 1 || len(d.Params) != 0 {
		t.Errorf("steps %d, params %+v for a : with && after it", len(d.Steps), d.Params)
	}
}

// The generated action gives each named parameter the variable of the script's name to take its
// value from when the flag is left out, and a default where the script has one; the note says so.
func TestScriptGeneratedParametersTakeTheEnvironmentAndTheDefault(t *testing.T) {
	d := mustParse(t, "set -u\nENV=\"${ENV:-staging}\"\necho $ENV $LB_READY\n")
	a := action{System: "app", Resource: "deploy", Name: "run", Script: d}
	src := squash(a.scriptFile())
	for _, want := range []string{
		`{Name: "env", Usage: "the script's $ENV", Env: "ENV", Default: "staging"},`,
		`{Name: "lb-ready", Usage: "the script's $LB_READY", Env: "LB_READY", Required: true},`,
		`else unset ENV; fi; shift`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("source lacks %q:\n%s", want, a.scriptFile())
		}
	}
	var out strings.Builder
	printScriptNotes(&out, d)
	if strings.Contains(out.String(), "keep it in the environment") {
		t.Errorf("the notes tell a person to keep a secret in the environment, which a parameter records:\n%s", out.String())
	}
	for _, want := range []string{
		"the settings the script gives a default and the variables it reads and never sets are parameters: --env, --lb-ready",
		"--env has the default staging",
		"when a flag is left out a parameter takes the environment variable of the script's name, then its default: the run records the value the steps get",
		// A secret in the environment is recorded when its variable is a parameter: the note says what keeps it out.
		"whether it came from the flag or from the environment: if one of these holds a secret, it must not be a parameter: name the variable like a credential in the script",
		"or give the step Secrets from a target's secret reference",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the notes lack %q:\n%s", want, out.String())
		}
	}
}

// A variable whose name looks like a credential is never a parameter, since a parameter's value is
// recorded, now from the environment as well as from a flag. Each name, alone, whole or part of one.
func TestScriptCredentialNamesAreNeverParameters(t *testing.T) {
	for _, name := range []string{
		"PW", "DB_PW", "PW_FILE", "PSW", "PSWD", "ADMIN_PSWD", "PASSWD", "DB_PASSWD", "PASSWORD", "PASSPHRASE",
		"JWT", "AUTH_JWT", "BEARER", "BEARER_TOKEN", "SIGNING", "SIGNING_KEY", "PRIVATE_KEY", "PRIV_KEY", "PRIVATEKEY",
		"API_KEY", "APIKEY", "ENCRYPTION_KEY", "MASTER_KEY", "LICENSE_KEY", "SSH_KEY", "GPG_KEY", "HMAC", "HMAC_SECRET",
		"ENCRYPTIONKEY", "SIGNINGKEY", "MASTERKEY", "LICENSEKEY", "SSHKEY", "GPGKEY", "PRIVKEY", "HMACKEY",
		"OTP", "TOTP", "MFA", "CREDS", "CRED", "CREDENTIALS", "TOKEN", "SECRET", "KEY", "DSN", "PAT", "COOKIE", "SESSION", "WEBHOOK",
	} {
		d := mustParse(t, "echo \"$"+name+"\"\n")
		if len(d.Params) != 0 || !slices.Contains(d.Secrets, name) {
			t.Errorf("%s: params %+v, secrets %v: a credential must stay out of the parameters", name, d.Params, d.Secrets)
		}
	}
	// A credential with a default from itself is still not a parameter.
	if d := mustParse(t, "DB_PW=\"${DB_PW:-x}\"\necho \"$DB_PW\"\n"); len(d.Params) != 0 {
		t.Errorf("a credential with a default became a parameter: %+v", d.Params)
	}
	// Names that only have the letters inside a word are not credentials.
	for _, name := range []string{"UPWARD", "SNOWPLOW", "POWER", "DESIGNING", "OTHER", "PAWS", "HOSTS", "REGION", "VERSION", "LB_READY", "OUTPUT_DIR"} {
		d := mustParse(t, "echo \"$"+name+"\"\n")
		if len(d.Params) != 1 || len(d.Secrets) != 0 {
			t.Errorf("%s: params %+v, secrets %v, want a parameter", name, d.Params, d.Secrets)
		}
	}
}

// What a machine, a login or a terminal commonly exports is not a parameter either: a parameter takes the
// environment's variable of its name when the flag is left out, so one of these would always be filled in
// silently. PWD is the directory, not a password.
func TestScriptMachineVariablesAreNotParameters(t *testing.T) {
	for _, name := range []string{
		"HOME", "USER", "LOGNAME", "HOSTNAME", "NAME", "USERNAME", "COMPUTERNAME", "PWD", "OLDPWD", "SHELL", "TERM", "LANG",
		"LANGUAGE", "LC_CTYPE", "LC_MESSAGES", "SHLVL", "COLUMNS", "LINES", "TERM_PROGRAM", "COLORTERM", "PAGER", "TMPDIR", "TEMP", "TMP",
		"SUDO_USER", "SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY", "XDG_RUNTIME_DIR", "XDG_SESSION_ID", "XDG_DATA_DIRS", "DBUS_SESSION_BUS_ADDRESS",
		"LS_COLORS", "HISTSIZE", "WAYLAND_DISPLAY", "_",
	} {
		d := mustParse(t, "echo \"$"+name+"\"\n")
		if len(d.Params) != 0 || len(d.Secrets) != 0 {
			t.Errorf("%s: params %+v, secrets %v: the machine's own variable is neither a parameter nor a credential to warn about", name, d.Params, d.Secrets)
		}
	}
	// A variable of the script's own is.
	if d := mustParse(t, "echo \"$SERVICE\"\n"); len(d.Params) != 1 {
		t.Errorf("SERVICE: %+v", d.Params)
	}
}

// What zoidberg new --from a script prints after "created": a few short lines, every one
// that needs a look before a run, and --notes for the rest, which the action's file also
// says of parameters.
func TestNewFromScriptShortOutput(t *testing.T) {
	dir := t.TempDir()
	if err := initProject(dir, project{Tool: "ops", Module: "example.com/ops", Version: "v0.0.1"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	run := func(args ...string) string {
		cmd := command()
		var out strings.Builder
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		return out.String()
	}
	script := filepath.Join(t.TempDir(), "roll.sh")
	os.WriteFile(script, []byte("#!/bin/bash\n# Roll it out.\nset -euo pipefail\nENV=\"${ENV:-staging}\"\n# Drain.\nlbctl drain \"web-$ENV\" \"$TOKEN\"\n# Switch.\ndeployctl switch \"web-$ENV\"\n"), 0o755)
	out := run("new", "app", "roll", "out", "--from", script)
	for _, want := range []string{
		"created app_roll_out_action.go with 2 steps from ",
		"parameters: --env (default staging)\n",
		"values are recorded in runs and the audit log: keep secrets out of them (new --notes)\n",
		"TOKEN: looks like a credential, so not a parameter: it stays in the environment\n",
		"no checks yet: without a Check, a new run does every step again (zoidberg lint lists them)\n",
		"next: check the draft for anything not to commit, then: go run . docs > DOCS.md\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the short output lacks %q:\n%s", want, out)
		}
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(l, "created ") && len(l) > 90 {
			t.Errorf("a line of %d characters wraps in a terminal: %q", len(l), l)
		}
	}
	if strings.Contains(out, "unlike the script") {
		t.Errorf("the script has set -euo pipefail, and the output says it differs:\n%s", out)
	}
	if strings.Contains(out, "set -e") || strings.Contains(out, "environment variable of the script's name") {
		t.Errorf("the notes that --notes prints are in the short output:\n%s", out)
	}
	src, _ := os.ReadFile("app_roll_out_action.go")
	if !strings.Contains(string(src), "// A parameter's value is recorded in the audit log, runs and plans") || !strings.Contains(string(src), "docs/guides/secrets.md") {
		t.Errorf("the action's file doesn't carry the note about parameters:\n%s", src)
	}
	// --notes: all of it, as before.
	os.Remove("app_roll_out_action.go")
	registryText, _ := os.ReadFile(registry)
	os.WriteFile(registry, []byte(strings.ReplaceAll(string(registryText), "\tappRollOut(),\n", "")), 0o644)
	full := run("new", "app", "roll", "out", "--from", script, "--notes")
	for _, want := range []string{"set -e", "environment variable of the script's name", "a parameter's value is recorded in the audit log, runs and plans", "lint lists the 2 steps without one"} {
		if !strings.Contains(full, want) {
			t.Errorf("--notes lacks %q:\n%s", want, full)
		}
	}
	// A script with no parameter: no paragraph about them in the file.
	plain := filepath.Join(t.TempDir(), "plain.sh")
	os.WriteFile(plain, []byte("#!/bin/sh\necho a\n"), 0o755)
	if out := run("new", "app", "plain", "run", "--from", plain); strings.Contains(out, "parameters:") || strings.Contains(out, "keep secrets out") || !strings.Contains(out, "unlike the script, a failing command stops the action (the script has no set -e)\n") {
		t.Errorf("no parameters and no set -e, and the output says otherwise:\n%s", out)
	}
	if src, _ := os.ReadFile("app_plain_run_action.go"); strings.Contains(string(src), "A parameter's value is recorded") {
		t.Errorf("the file has the note about parameters though it has none:\n%s", src)
	}
}

// Each line of the short summary appears when it applies, and a renamed parameter is on the
// parameters line, since it changes what a person types.
func TestScriptSummaryLines(t *testing.T) {
	d := mustParse(t, "REGION=${REGION-eu}\necho $TARGET $REGION\nlbctl drain web\n")
	d.Steps[1].Manual = "do it by hand"
	d.Warnings = []string{"something to look at"}
	var out strings.Builder
	printScriptSummary(&out, d, "record --notes")
	for _, want := range []string{
		"parameters: --target-name (for $TARGET)\n",
		"(record --notes)\n",
		"REGION keeps its default: not a parameter (record --notes says why)\n",
		"1 manual step stops the run for a person\n",
		"warning: something to look at\n",
		"no checks yet: ",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the summary lacks %q:\n%s", want, out.String())
		}
	}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if !strings.HasPrefix(l, "parameters: ") && len(l) > 90 {
			t.Errorf("a line of %d characters wraps in a terminal: %q", len(l), l)
		}
	}
	// A renamed parameter that has a default says both.
	if d2 := mustParse(t, "TARGET=${TARGET:-web}\necho $TARGET\n"); true {
		var o strings.Builder
		printScriptSummary(&o, d2, "x")
		if !strings.Contains(o.String(), "parameters: --target-name (for $TARGET, default web)\n") {
			t.Errorf("renamed with a default:\n%s", o.String())
		}
	}
	d.Steps[0].Manual = "by hand too"
	out.Reset()
	printScriptSummary(&out, d, "x")
	if !strings.Contains(out.String(), "2 manual steps stop the run for a person\n") || strings.Contains(out.String(), "no checks yet") {
		t.Errorf("all steps manual:\n%s", out.String())
	}
}

// set -e and set +e in any of their forms: whether the script turns errexit on, and whether it
// turns it off anywhere.
func TestScriptErrexit(t *testing.T) {
	for _, tc := range []struct {
		script  string
		on, off bool
	}{
		{"echo a\n", false, false},
		{"set -e\necho a\n", true, false},
		{"set -euo pipefail\necho a\n", true, false},
		{"set -o errexit\necho a\n", true, false},
		{"set -o pipefail\necho a\n", false, false},
		{"set -u\necho a\n", false, false},
		{"set --\necho a\n", false, false},
		{"cd /tmp\necho a\n", false, false},
		{"set -e\nset +e\nfalse\necho b\n", true, true},
		{"set +e\nfalse\necho b\n", false, true},
		{"set +eu\nfalse\n", false, true},
		{"set +o errexit\nfalse\n", false, true},
		{"set -e\nrm x\nset +e\nfalse\nset -e\necho b\n", true, true},
		{"set +u\necho a\n", false, false},
	} {
		on, off := errexitIn(mustParse(t, tc.script))
		if on != tc.on || off != tc.off {
			t.Errorf("errexitIn(%q) = %v, %v, want %v, %v", tc.script, on, off, tc.on, tc.off)
		}
	}
	// Any set +e is said, and set -e then set +e is not told as "no set -e".
	for script, want := range map[string]string{
		"set -e\nset +e\nfalse\necho b\n": "(the script has set +e)",
		"set -e\necho a\n":                "",
		"echo a\n":                        "(the script has no set -e)",
	} {
		var o strings.Builder
		printScriptSummary(&o, mustParse(t, script), "new --notes")
		got := o.String()
		if want == "" && strings.Contains(got, "unlike the script") || want != "" && !strings.Contains(got, "unlike the script, a failing command stops the action "+want+"\n") {
			t.Errorf("%q:\n%s", script, got)
		}
	}
	// A recorded session is not a script with or without set -e.
	rec := mustParse(t, "echo a\n")
	rec.Recorded = true
	var o strings.Builder
	printScriptSummary(&o, rec, "record --notes")
	if strings.Contains(o.String(), "unlike the script") {
		t.Errorf("a recording:\n%s", o.String())
	}
	// Two credentials are both named.
	d := mustParse(t, "curl -u $API_TOKEN:$DB_PASSWORD x\n")
	var out strings.Builder
	printScriptSummary(&out, d, "new --notes")
	if !strings.Contains(out.String(), "API_TOKEN, DB_PASSWORD: looks like a credential") {
		t.Errorf("both credentials:\n%s", out.String())
	}
}

// What a machine exports never becomes a parameter, by prefix: XDG_, LC_ and SUDO_, and the SSH_
// names that ssh and its agent set. A runbook's own SSH_HOST is a setting like any other.
func TestScriptMachineVariablesByPrefix(t *testing.T) {
	d := mustParse(t, "echo $XDG_STATE_HOME $XDG_CONFIG_HOME $LC_FOO $SUDO_COMMAND $SSH_AUTH_SOCK $SSH_ORIGINAL_COMMAND $SSH_AGENT_PID $SSH_HOST $SSH_USER $MY_XDG_X $XDGX\n")
	var flags []string
	for _, p := range d.Params {
		flags = append(flags, p.Flag)
	}
	if want := []string{"ssh-host", "ssh-user", "my-xdg-x", "xdgx"}; !slices.Equal(flags, want) {
		t.Errorf("params %q, want %q", flags, want)
	}
	// A default a script gives one of them is left to the script, with the reason.
	d = mustParse(t, "XDG_STATE_HOME=${XDG_STATE_HOME:-/x}\necho $XDG_STATE_HOME\n")
	if len(d.Params) != 0 || len(d.Kept) != 1 || d.Kept[0].Var != "XDG_STATE_HOME" || !strings.Contains(d.Kept[0].Why, "the shell has it") {
		t.Errorf("params %+v, kept %+v", d.Params, d.Kept)
	}
}

// A credential-looking name that gives itself a default stays out of the parameters, and the
// short output says so like it does for any other credential.
func TestScriptCredentialSelfDefaultIsSaid(t *testing.T) {
	for _, script := range []string{
		"TOKEN=${TOKEN:-x}\necho hi\n",
		"API_TOKEN=\"${API_TOKEN:-}\"\ncurl -H \"$API_TOKEN\" x\n",
	} {
		d := mustParse(t, script)
		if len(d.Params) != 0 || len(d.Secrets) != 1 {
			t.Errorf("%q: params %+v, secrets %q", script, d.Params, d.Secrets)
			continue
		}
		var o strings.Builder
		printScriptSummary(&o, d, "new --notes")
		if !strings.Contains(o.String(), d.Secrets[0]+": looks like a credential, so not a parameter: it stays in the environment\n") {
			t.Errorf("%q:\n%s", script, o.String())
		}
	}
	// Named twice, once in the default and once as a read: said once.
	if d := mustParse(t, "DB_PASSWORD=${DB_PASSWORD:-}\nmysql -p$DB_PASSWORD\n"); len(d.Secrets) != 1 {
		t.Errorf("secrets %q", d.Secrets)
	}
}

// A warning is as long as its text, and the short output keeps every line to 90 characters:
// it wraps, and --notes has the line whole.
func TestScriptWarningsWrapInTheShortOutput(t *testing.T) {
	long := "line 5 may hold a password given as user:password: the script's text is copied as it is, so check it, and move the value to a secret (docs/guides/secrets.md) before committing"
	d := mustParse(t, "echo a\n")
	d.Warnings = []string{long, "short"}
	var short, full strings.Builder
	printScriptSummary(&short, d, "new --notes")
	printScriptNotes(&full, d)
	words := ""
	for _, l := range strings.Split(strings.TrimSpace(short.String()), "\n") {
		if len(l) > 90 {
			t.Errorf("a line of %d characters: %q", len(l), l)
		}
		if after, ok := strings.CutPrefix(l, "warning: "); ok {
			words += after + " "
		} else if strings.HasPrefix(l, "  ") {
			words += strings.TrimSpace(l) + " "
		}
	}
	if !strings.Contains(words, long) || !strings.Contains(short.String(), "warning: short\n") {
		t.Errorf("the warning is not all there:\n%s", short.String())
	}
	if !strings.Contains(full.String(), "warning: "+long+"\n") {
		t.Errorf("--notes has not the whole line:\n%s", full.String())
	}
}

func TestSecretFlagMakesAVariableAReferenceParameter(t *testing.T) {
	text := "#!/bin/bash\nset -eu\npsql \"$CONN\" -c \"$SQL\"\ncurl -u u:$API_TOKEN \"$URL\"\n"
	d := mustParse(t, text)
	if err := d.applySecrets([]string{"CONN", "API_TOKEN", "CONN"}); err != nil {
		t.Fatal(err)
	}
	var flags []string
	for _, p := range d.Params {
		flags = append(flags, p.Flag)
		if p.Secret && (p.Required || p.Default != "env:"+p.Var) {
			t.Errorf("%s: required %v, default %q", p.Flag, p.Required, p.Default)
		}
	}
	if want := []string{"conn", "sql", "url", "api-token"}; !slices.Equal(flags, want) {
		t.Errorf("params %q, want %q", flags, want)
	}
	if len(d.Secrets) != 0 {
		t.Errorf("a variable asked for is still listed as a credential kept in the environment: %q", d.Secrets)
	}
	src := generateScript(t, d)
	flat := strings.Join(strings.Fields(src), " ") // gofmt aligns the map's values
	for _, want := range []string{
		`{Name: "conn", Usage: "a secret reference to the script's $CONN`, `Default: "env:CONN", Validate: secret.RequireRef}`,
		`"CONN": v["conn"],`, `"API_TOKEN": v["api-token"],`, `Secrets: secrets, Resolver: &secret.Local{}`,
		`values := []string{v["sql"], v["url"]}`,
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("source lacks %q:\n%s", want, src)
		}
	}
	// A secret is not one of the arguments the shell gets and does not set the variable itself.
	if strings.Contains(src, "export CONN=") || strings.Contains(src, "export API_TOKEN=") || strings.Contains(src, `Env: "CONN"`) {
		t.Errorf("the prelude or an Env gives the secret:\n%s", src)
	}
	// Without --secret nothing changes: no import of secret, no secrets in the step.
	plain := generateScript(t, mustParse(t, text))
	if strings.Contains(plain, "secret.Local") || strings.Contains(plain, "Secrets:") {
		t.Errorf("a script without --secret makes secrets:\n%s", plain)
	}
}

func TestSecretFlagRefusesWhatIsNotAVariableTheCallerGives(t *testing.T) {
	d := mustParse(t, "#!/bin/bash\nHOST=web1\necho \"$HOST $WHO\"\n")
	for _, name := range []string{"HOST", "NOPE", "1ABC", "A-B", ""} {
		if err := d.applySecrets([]string{name}); err == nil {
			t.Errorf("--secret %q was accepted", name)
		}
	}
	if err := d.applySecrets([]string{"WHO"}); err != nil {
		t.Errorf("WHO: %v", err)
	}
}

func TestSecretFlagNeedsAScript(t *testing.T) {
	for _, args := range [][]string{
		{"new", "app", "release", "put", "--secret", "X"},
	} {
		cmd := command()
		cmd.SetArgs(args)
		cmd.SetOut(&strings.Builder{})
		cmd.SetErr(&strings.Builder{})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--secret needs --from a script") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func paramVars(d *scriptDraft) []string {
	var out []string
	for _, p := range d.Params {
		out = append(out, p.Var)
	}
	return out
}

// A shell's own variables are the shell's, not parameters: one a script reads and never sets would
// otherwise be passed as an empty value (KSH_VERSION="") and the script would take another branch.
func TestOtherShellsOwnVariablesAreNotParameters(t *testing.T) {
	for name, text := range map[string]string{
		"zsh":      "#!/bin/zsh\necho \"zsh $ZSH_VERSION $ZSH_NAME $ZSH_ARGZERO $ZSH_EVAL_CONTEXT $ZSH_SUBSHELL\"\necho $HOST $path $status $argv $pipestatus\n",
		"env zsh":  "#!/usr/bin/env zsh\necho $ZSH_VERSION\n",
		"ksh":      "#!/bin/ksh\necho \"ksh $KSH_VERSION $ERRNO $HISTCMD $SECONDS $RANDOM\"\n",
		"bash":     "#!/bin/bash\necho $BASH_VERSINFO ${BASH_ARGV[0]} $BASHPID $EPOCHSECONDS $SRANDOM $BASH_COMMAND\n",
		"no shell": "echo $KSH_VERSION $ZSH_VERSION $BASHPID\n",
	} {
		if d := mustParse(t, text); len(d.Params) != 0 {
			t.Errorf("%s: parameters %v for:\n%s", name, paramVars(d), text)
		}
	}
	// The plain names are the shell's in the script of that shell only: a bash runbook's VENDOR, TTY or GID
	// is a setting of its own, and one with a default stays a parameter with it.
	runbook := "VENDOR=${VENDOR:-acme}\necho \"for $VENDOR on $TTY\"\nchown \"$UID:$GID\" /srv/$VENDOR\necho $ERRNO $HOST $WORDCHARS\n"
	for interp, want := range map[string][]string{
		"#!/bin/bash\n": {"VENDOR", "TTY", "GID", "ERRNO", "HOST", "WORDCHARS"},
		"#!/bin/ksh\n":  {"VENDOR", "TTY", "GID", "HOST", "WORDCHARS"},
		"#!/bin/sh\n":   {"VENDOR", "TTY", "GID", "ERRNO", "HOST", "WORDCHARS"},
		"#!/bin/zsh\n":  nil,
		"":              {"VENDOR", "TTY", "GID", "ERRNO", "HOST", "WORDCHARS"},
	} {
		d := mustParse(t, interp+runbook)
		if got := paramVars(d); !slices.Equal(got, want) {
			t.Errorf("%q: parameters %v, want %v", interp, got, want)
		}
		if interp == "#!/bin/bash\n" && (len(d.Params) == 0 || d.Params[0].Default != "acme" || len(d.Kept) != 0) {
			t.Errorf("bash: VENDOR should be a parameter with the default acme: %+v, kept %v", d.Params, d.Kept)
		}
		if interp == "#!/bin/zsh\n" && (len(d.Kept) != 1 || d.Kept[0].Var != "VENDOR") {
			t.Errorf("zsh: VENDOR gives itself a default and is the shell's: kept %v", d.Kept)
		}
	}
	// ksh93, mksh and pdksh are ksh's family: its names are theirs, and a step runs in the one the script names.
	for _, sh := range []string{"ksh93", "mksh", "pdksh"} {
		d := mustParse(t, "#!/usr/bin/env "+sh+"\necho $KSH_VERSION $ERRNO $FPATH $VENDOR\n")
		if got := paramVars(d); !slices.Equal(got, []string{"VENDOR"}) || d.Interp != sh {
			t.Errorf("%s: parameters %v, interpreter %q", sh, got, d.Interp)
		}
	}
	// sh has none of bash's: a #!/bin/sh script (or one with no #! line) that reads them has parameters.
	if got := paramVars(mustParse(t, "#!/bin/sh\necho $GROUPS $DIRSTACK $EPOCHSECONDS $HISTCMD\n")); !slices.Equal(got, []string{"GROUPS", "DIRSTACK", "EPOCHSECONDS", "HISTCMD"}) {
		t.Errorf("sh: parameters %v", got)
	}
	// bash's own, which a bash script reads and never sets.
	if d := mustParse(t, "#!/bin/bash\necho $GROUPS $DIRSTACK $CDPATH $TMOUT $HISTCMD $EPOCHSECONDS\n"); len(d.Params) != 0 {
		t.Errorf("bash's own: parameters %v", paramVars(d))
	}
	// The lower-case names are zsh's only: another shell's script that reads them gets a parameter,
	// and so does a zsh variable of the script's own.
	for text, want := range map[string][]string{
		"#!/bin/bash\necho $path $status\n":    {"path", "status"},
		"#!/bin/ksh\necho $HOST\n":             {"HOST"},
		"#!/bin/zsh\necho $HOSTNAME2 $mine\n":  {"HOSTNAME2", "mine"},
		"#!/bin/zsh\necho ${paths} $statusx\n": {"paths", "statusx"},
	} {
		if got := paramVars(mustParse(t, text)); !slices.Equal(got, want) {
			t.Errorf("parameters %v, want %v for:\n%s", got, want, text)
		}
	}
}

// An array is not a parameter: its elements are set and read by subscript, and the environment
// can't carry an array.
func TestAnArrayElementIsNotAParameter(t *testing.T) {
	for name, text := range map[string]string{
		"zsh assoc":            "#!/bin/zsh\ntypeset -A m\nm[a]=1\nm[b]=2\necho \"${m[a]} $m[b]\"\n",
		"zsh element":          "#!/bin/zsh\nm[a]=1\necho $m[a]\n",
		"bash assoc":           "#!/bin/bash\ndeclare -A m\nm[a]=1\necho ${m[a]} ${m[@]} ${#m[@]} ${!m[@]}\n",
		"ksh array":            "#!/bin/ksh\ntypeset -a list\nlist[0]=a\necho ${list[0]} ${list[@]}\n",
		"zsh read, never set":  "#!/bin/zsh\necho $items[2]\n",
		"declared, read whole": "#!/bin/ksh\ntypeset -a list\necho $list\n",
		"declared several":     "#!/bin/bash\nlocal -A one two\necho $one $two\n",
		"declared only":        "#!/bin/bash\ndeclare -a items\necho ${items[1]}\n",
		"read, never set":      "#!/bin/bash\necho ${items[1]} ${#items[@]}\n",
		"appended":             "#!/bin/bash\nlist+=(a)\nlist[2]=b\necho ${list[2]}\n",
	} {
		if d := mustParse(t, text); len(d.Params) != 0 {
			t.Errorf("%s: parameters %v for:\n%s", name, paramVars(d), text)
		}
	}
	// Setting an element is state for the steps after it, as setting a variable is.
	d := mustParse(t, "#!/bin/zsh\ntypeset -A m\nm[a]=1\nm[b]=2\necho ${m[a]} $m[b]\n")
	if len(d.Prelude) != 3 || len(d.Steps) != 1 {
		t.Errorf("prelude %v, steps %v: want the declaration and both elements as state, and the echo as the step", d.Prelude, scriptNames(d))
	}
	// A scalar followed by text in brackets is still a parameter, in a shell where $x[b] is $x and "[b]".
	if got := paramVars(mustParse(t, "#!/bin/bash\necho $host[b]\n")); !slices.Equal(got, []string{"host"}) {
		t.Errorf("bash $host[b]: parameters %v", got)
	}
}

// function name { ...; } is a function whether it is on one line or several, as name() { ...; } is.
func TestAFunctionWrittenWithTheKeywordIsAccepted(t *testing.T) {
	// steps is how many steps the script has: the call; the definition is state for the steps after it.
	for name, tc := range map[string]struct {
		text  string
		steps int
	}{
		"one line":           {"function hello { echo hi; }\nhello\n", 1},
		"several lines":      {"function hello {\n  echo hi\n}\nhello\n", 1},
		"brace on next line": {"function hello\n{\n  echo hi\n}\nhello\n", 1},
		"with parens":        {"function hello() { echo hi; }\nhello\n", 1},
		"with parens, lines": {"function hello() {\n  echo hi\n}\nhello\n", 1},
		"ksh style":          {"#!/bin/ksh\nfunction hello { print hi; }\nhello\n", 1},
		"nested":             {"function a { if true; then echo a; fi; }\nfunction b { a; }\nb\n", 1},
		"in a body":          {"function a { function b { echo b; }; b; }\na\n", 1},
		"a note after":       {"function hello # says hi\n{\n  echo hi\n}\nhello\n", 1},
		"a note after, line": {"function hello { # says hi\n  echo hi\n}\nhello\n", 1},
		"redirect after":     {"function hello { echo hi; } >/dev/null\nhello\n", 1},
		"redirect, a space":  {"function hello { echo hi; } > /dev/null\nhello\n", 1},
		"redirect, append":   {"f() { echo r; } >> res.txt\nf\nf\n", 2},
		"redirect, 2>&1":     {"function hello { echo hi; } 2>&1\nhello\n", 1},
		"redirect, two":      {"function hello { echo hi; } > /tmp/x 2>> /tmp/y\nhello\n", 1},
		// What the review ran: the call on the definition's line goes with the definition (backlog), and
		// a later call has the definition above it.
		"defined, called, called again": {"#!/bin/bash\nf() { echo hi; }; f\nf\necho end\n", 2},
		"redirect, space, called":       {"f() { echo hi; } > /tmp/x\nf\n", 1},
	} {
		d, err := parseScript("deploy.sh", []byte(tc.text))
		if err != nil {
			t.Errorf("%s: %v for:\n%s", name, err, tc.text)
			continue
		}
		if len(d.Steps) != tc.steps {
			t.Errorf("%s: steps %v, want %d for:\n%s", name, scriptNames(d), tc.steps, tc.text)
		}
		if len(d.Steps) > 0 && len(d.Prelude) > 0 && d.Steps[0].Prelude == 0 {
			t.Errorf("%s: the first step has no definition above it (prelude %v)", name, d.Prelude)
		}
	}
	// Text in quotes that looks like a definition is a message, not a definition (dev-review).
	for name, text := range map[string]string{
		"double quotes": "#!/bin/bash\necho \"usage: run; f() { stuff }\"\nf() { echo hi; }\nf\n",
		"single quotes": "#!/bin/bash\necho 'usage: run; function f { stuff; }'\nf() { echo hi; }\nf\n",
	} {
		d, err := parseScript("deploy.sh", []byte(text))
		if err != nil {
			t.Errorf("%s: %v for:\n%s", name, err, text)
		} else if len(d.Steps) != 2 {
			t.Errorf("%s: steps %v, want 2 for:\n%s", name, scriptNames(d), text)
		}
	}
	// A definition inside another command exists only while that command runs: later steps can't call it, so the
	// script is refused, with the line and what to do.
	for _, text := range map[string]string{
		"after &&":           "true && function f { echo f; }\nf\n",
		"after ||":           "false || f() { echo f; }\nf\n",
		"after then":         "if true; then function f { echo f; }; f; fi\necho end\n",
		"in a loop":          "for i in 1 2; do function f { echo $i; }; f; done\n",
		"after a command":    "echo a; function f { echo f; }\nf\n",
		"keyword, in a body": "echo a && { function f { echo f; }; f; }\n",
	} {
		refused(t, text, "a function defined inside another command")
	}
	// The same refusal as before for a } with nothing open.
	refused(t, "function hello { echo hi; }\n}\n", "line 2: a closing fi, done, esac or } with nothing open")
}

func TestAnUnclosedBraceSaysHowToWriteOneOnOneLine(t *testing.T) {
	refused(t, "#!/bin/zsh\nfunction hello { echo hi }\nhello\n", "line 2: a { that is never closed (a group or function body on one line is written { command; }, with the ; before the })")
}
