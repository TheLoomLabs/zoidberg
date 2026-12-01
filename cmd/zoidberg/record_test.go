package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRecordCleaningReplacesEachKindOfSecret(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{`mysql -u root -pS3cretpw1 -e "select 1"`, `mysql -u root -p"${PASSWORD}" -e "select 1"`},
		{`mysql -pS3cretpw1 --token=abcdefgh1234 -u x`, `mysql -p"${PASSWORD}" --token="${TOKEN}" -u x`},
		{`mysql -p'S3cr3tpw' db`, `mysql -p"${PASSWORD}" db`},
		{`tool --token=abcdefgh1234`, `tool --token="${TOKEN}"`},
		{`tool --password hunter2xx`, `tool --password "${PASSWORD}"`},
		{`tool --api-key=zzzz9999`, `tool --api-key="${API_KEY}"`},
		{`tool --password='quoted1x'`, `tool --password=''"${PASSWORD}"''`},
		{`curl -H "Authorization: Bearer abcdefgh123" https://x`, `curl -H "Authorization: Bearer ${AUTH_TOKEN}" https://x`},
		{`curl -H 'Authorization: Bearer abcdefgh123' https://x`, `curl -H 'Authorization: Bearer '"${AUTH_TOKEN}"'' https://x`},
		{`git clone https://bob:pa55word@example.com/r.git`, `git clone https://bob:"${URL_PASSWORD}"@example.com/r.git`},
		{`DB_PASS=letmein1 ./run`, `DB_PASS="${DB_PASS}" ./run`},
		{`aws s3 ls --profile AKIAABCDEFGHIJKLMNOP`, `aws s3 ls --profile "${ACCESS_KEY}"`},
		{`curl -u x:ghp_abcdefghijklmnopqrstuvwxyz0123 u`, `curl -u x:"${TOKEN}" u`},
	} {
		got := newSecretNames().clean(tc.line)
		if got.Text != tc.want || got.Unsafe {
			t.Errorf("%s\n got  %s\n want %s", tc.line, got.Text, tc.want)
		}
		if strings.Contains(got.Text, "S3cret") || strings.Contains(got.Text, "hunter2") {
			t.Errorf("a secret is left in %q", got.Text)
		}
	}
	// A port mapping is not a password, and a line with nothing in it is as it was.
	for _, l := range []string{"docker run -p8080:80 img", "systemctl restart app", "echo $HOME"} {
		if got := newSecretNames().clean(l); got.Text != l || len(got.Names) != 0 {
			t.Errorf("%q became %q", l, got.Text)
		}
	}
}

func TestRecordCleanedLinesAreWhatTheScriptReadsAsOneWord(t *testing.T) {
	// The replacement is one word in any quote it lands in: the shell gives the
	// command the value as one argument.
	for _, l := range []string{`tool --password='quoted1x' x`, `tool "--password=abc def1x"`, `curl -H 'Authorization: Bearer abcdefgh123' u`} {
		text := newSecretNames().clean(l).Text
		if strings.Contains(text, "quoted1x") || strings.Contains(text, "abcdefgh123") {
			t.Errorf("%q: a secret is left in %q", l, text)
		}
	}
}

func TestRecordCredentialOnlyLines(t *testing.T) {
	for _, l := range []string{"export TOKEN=abcdef123456", "API_KEY=abcdef123456", "export DB_PASSWORD='abcdef123456'"} {
		if c := newSecretNames().clean(l); !c.CredentialOnly {
			t.Errorf("%q is not a line that only sets a credential: %+v", l, c)
		}
	}
	for _, l := range []string{"TOKEN=abcdef123456 make deploy", "export A=1 TOKEN=abcdef123456"} {
		if c := newSecretNames().clean(l); c.CredentialOnly || strings.Contains(c.Text, "abcdef123456") {
			t.Errorf("%q: %+v", l, c)
		}
	}
}

func TestRecordASecretFoundAnywhereIsReplacedEverywhere(t *testing.T) {
	lines := prepareRecording([]captured{
		{0, "curl -u admin:abcdef123456 https://early"}, // before it is found: replaced too
		{0, "export TOKEN=abcdef123456"},
		{0, "echo abcdef123456 | docker login --password-stdin"},
		{1, "failed abcdef123456"},    // a failed line is listed cleaned
		{0, "mysql -p'otherpass1' x"}, // another value: another name
		{0, "mysql -p'otherpass1' y"}, // the same value: the same name
		{0, "mysql --password=root1x z"},
		{0, "ssh root@h chown root:root /x"}, // "root" is under the length limit
	})
	var out []string
	for _, l := range lines {
		out = append(out, l.Text)
		if strings.Contains(l.Text, "abcdef123456") || strings.Contains(l.Text, "otherpass1") {
			t.Errorf("a secret is left in line %d: %s", l.Number, l.Text)
		}
	}
	want := []string{
		`curl -u admin:"${TOKEN}" https://early`,
		`export TOKEN="${TOKEN}"`,
		`echo "${TOKEN}" | docker login --password-stdin`,
		`failed "${TOKEN}"`,
		`mysql -p"${PASSWORD}" x`,
		`mysql -p"${PASSWORD}" y`,
		`mysql --password="${PASSWORD_2}" z`,
		`ssh root@h chown root:root /x`,
	}
	if !slices.Equal(out, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(out, "\n"), strings.Join(want, "\n"))
	}
	if lines[1].Use != useLeft || !strings.Contains(lines[1].Why, "credential") {
		t.Errorf("the line that only sets a credential: %+v", lines[1])
	}
}

func TestRecordALineStillLookingLikeASecretIsNotShown(t *testing.T) {
	// More secrets than the cleaning will go through: what is left is not shown.
	line := strings.Repeat("x --token=abcdef123456 ", 1) + strings.Repeat("-pAAAAAAA ", 70)
	got := prepareRecording([]captured{{0, line}})[0]
	if got.Use != useLeft || strings.Contains(got.Text, "AAAAAAA") || strings.Contains(got.Why, "could not be cleaned") == false {
		t.Errorf("%+v", got)
	}
}

func TestRecordOnlyLooks(t *testing.T) {
	for line, want := range map[string]bool{
		"ls -l":                              true,
		"cat /etc/hosts | grep a | wc -l":    true,
		"git status":                         true,
		"git log --oneline -5":               true,
		"git branch":                         true,
		"git branch -D old":                  false,
		"git branch new":                     false,
		"git push":                           false,
		"kubectl get pods -n x":              true,
		"kubectl -n x describe pod p":        false, // a flag before the subcommand: a step, the safe way
		"kubectl delete pod p":               false,
		"kubectl get cm x -o yaml > cm.yaml": false,
		"cat a > /etc/x":                     false,
		"head -c 32 /dev/urandom >> key":     false,
		"cat a | tee /etc/x":                 false,
		"date":                               true,
		"date -s 12:00":                      false,
		"env FOO=1 make deploy":              false,
		"FOO=1 ls":                           false,
		"ls $(rm -rf x)":                     false,
		"ls && systemctl restart app":        false,
		"docker ps -a":                       true,
		"docker rm c":                        false,
		"docker run img":                     false,
		"systemctl status app":               false, // not on the list: a step
		"echo done":                          false,
		"sed -i s/a/b/ f":                    false,
		"watch -n1 ls":                       true,
	} {
		if got := onlyLooks(line); got != want {
			t.Errorf("onlyLooks(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestRecordInteractive(t *testing.T) {
	for line, want := range map[string]string{
		"vim /etc/nginx/nginx.conf":       "vim",
		"sudo vim /etc/hosts":             "vim",
		"sudo -u app nano x":              "nano",
		"psql":                            "psql",
		"psql -h db -U app prod":          "psql",
		"mysql -u root -p\"${PASSWORD}\"": "mysql",
		"ssh prod-1":                      "ssh",
		"ssh -i key -p 2222 prod-1":       "ssh",
		"sudo -i":                         "a shell",
		"sudo su":                         "su",
		"docker exec -it web bash":        "docker exec",
		"kubectl exec -ti pod -- sh":      "kubectl exec",
		"python3":                         "python3",
		"bash":                            "bash",
		"redis-cli -h cache":              "redis-cli",
		"sqlite3 app.db":                  "sqlite3",
		"cd /x && vim f":                  "vim",
		"env EDITOR=x vim f":              "vim",
		// A command is given: it is a step.
		"psql -c 'select 1'":               "",
		"psql -f fix.sql":                  "",
		"mysql -e 'select 1'":              "",
		"ssh prod-1 systemctl restart app": "",
		"ssh -p 22 prod-1 uptime":          "",
		"docker exec web ls":               "",
		"python3 fix.py":                   "",
		"python3 -c 'print(1)'":            "",
		"bash -c 'x'":                      "",
		"redis-cli -h cache flushall":      "",
		"sqlite3 app.db 'select 1'":        "",
		"psql app < fix.sql":               "",
		"systemctl restart app":            "",
	} {
		got, ok := interactive(line)
		if want == "" && ok || want != "" && (!ok || got != want) {
			t.Errorf("interactive(%q) = %q, %v; want %q", line, got, ok, want)
		}
	}
}

func uses(lines []recLine) string {
	var b []string
	for _, l := range lines {
		b = append(b, fmt.Sprintf("%d:%s", l.Number, l.Use))
	}
	return strings.Join(b, " ")
}

func TestRecordWhatBecomesOfEachCommand(t *testing.T) {
	lines := prepareRecording([]captured{
		{0, "cd /srv/app"},           // 1 state, kept
		{0, "export REGION=eu"},      // 2 state, kept
		{0, "ls"},                    // 3 looks
		{2, "systemctl stop app"},    // 4 failed
		{0, "systemctl stop app"},    // 5 retried: a step
		{0, "vim /etc/app.conf"},     // 6 manual
		{0, "read -r X"},             // 7 slice 1 refuses it
		{0, "systemctl restart app"}, // 8
		{0, "systemctl restart app"}, // 9 on purpose, twice
		{0, "ID=$(create)"},          // 10 refused
		{0, "  "},                    // 11 empty
	})
	if got, want := uses(lines), "1:step 2:step 3:left 4:left 5:step 6:manual 7:left 8:step 9:step 10:left 11:left"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if !strings.Contains(lines[3].Why, "failed (exit 2)") || !strings.Contains(lines[6].Why, "read") || !strings.Contains(lines[9].Why, "can't be shared") {
		t.Errorf("the reasons: %q, %q, %q", lines[3].Why, lines[6].Why, lines[9].Why)
	}
}

func TestRecordedDraftIsTheDraftTheScriptMakes(t *testing.T) {
	caps := []captured{
		{0, "cd /srv/app"}, {0, "export REGION=eu"}, {0, "systemctl stop app"}, {1, "oops"},
		{0, "tar czf /tmp/b.tgz data"}, {0, "systemctl start app"},
	}
	lines := prepareRecording(caps)
	d, err := recordedDraft("app db rebuild", "bash", lines)
	if err != nil {
		t.Fatal(err)
	}
	// The same commands as a script file, through slice 1's reading.
	text := "cd /srv/app\nexport REGION=eu\nsystemctl stop app\ntar czf /tmp/b.tgz data\nsystemctl start app\n"
	want, err := parseScript("recording", []byte("#!/usr/bin/env bash\n# app db rebuild, recorded from a shell session\n\n"+text))
	if err != nil {
		t.Fatal(err)
	}
	want.Recorded = true
	got := generateScript(t, d)
	if exp := generateScript(t, want); got != exp {
		t.Errorf("the recording makes another draft than the script:\n%s\nvs\n%s", got, exp)
	}
	if !slices.Equal(scriptNames(d), []string{"systemctl-stop-app", "tar-czf-b-tgz", "systemctl-start-app"}) {
		t.Errorf("names %v", scriptNames(d))
	}
	if len(d.Prelude) != 2 || d.Steps[0].Prelude != 2 {
		t.Errorf("cd and export are carried as state: %+v", d.Prelude)
	}
	for _, want := range []string{"recorded from a shell session", `StepName: "systemctl-stop-app"`, "bash"} {
		if !strings.Contains(got, want) {
			t.Errorf("the source lacks %q:\n%s", want, got)
		}
	}
}

func TestRecordedDraftHasAManualStepWhereTheSessionWas(t *testing.T) {
	lines := prepareRecording([]captured{
		{0, "systemctl stop app"},
		{0, "vim /etc/app.conf"},
		{0, "psql -U app"},
		{0, "systemctl start app"},
	})
	d, err := recordedDraft("app db rebuild", "bash", lines)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := d.Steps[1].Manual, manualInstruction("vim /etc/app.conf"); got != want {
		t.Errorf("the manual step shows %q, want %q", got, want)
	}
	var manual []string
	for _, s := range d.Steps {
		if s.Manual != "" {
			manual = append(manual, s.Name)
		}
	}
	if !slices.Equal(scriptNames(d), []string{"systemctl-stop-app", "by-hand-vim-app-conf", "by-hand-psql-app", "systemctl-start-app"}) || len(manual) != 2 {
		t.Errorf("steps %v, manual %v", scriptNames(d), manual)
	}
	src := generateScript(t, d)
	if strings.Count(src, "engine.Manual{") != 2 || !strings.Contains(src, "the same by hand and say what you did") && !strings.Contains(src, "Do the same by hand and say what you did") {
		t.Errorf("manual steps are not written:\n%s", src)
	}
	if !strings.Contains(src, "The recording had an interactive session here:") || !strings.Contains(src, "vim /etc/app.conf") {
		t.Errorf("the instruction lacks the command:\n%s", src)
	}
	// The cleaned text is what a manual step shows.
	lines = prepareRecording([]captured{{0, "mysql -u root -pS3cretpw1"}})
	d, err = recordedDraft("a b c", "bash", lines)
	if err != nil {
		t.Fatal(err)
	}
	if src := generateScript(t, d); strings.Contains(src, "S3cretpw1") || !strings.Contains(src, "${PASSWORD}") {
		t.Errorf("a manual step shows the secret:\n%s", src)
	}
}

func TestRecordedSecretsStayInTheEnvironment(t *testing.T) {
	lines := prepareRecording([]captured{{0, "mysql -u root -pS3cretpw1 -e 'drop table t'"}, {0, "export REGION=eu"}})
	d, err := recordedDraft("a b c", "bash", lines)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range d.Params {
		t.Errorf("%s became a parameter, which the audit log records", p.Flag)
	}
	if !slices.Contains(d.Secrets, "PASSWORD") || len(d.Warnings) != 0 {
		t.Errorf("secrets %v, warnings %v", d.Secrets, d.Warnings)
	}
	if src := generateScript(t, d); strings.Contains(src, "S3cretpw1") {
		t.Error("the secret is in the source")
	}
}

func TestRecordingScriptForAFile(t *testing.T) {
	lines := prepareRecording([]captured{{0, "cd /x"}, {0, "vim f"}, {0, "make"}, {1, "no"}})
	text := recordingScript("a b c", "zsh", lines, false)
	want := "#!/usr/bin/env zsh\n# a b c, recorded from a shell session\n\ncd /x\n# by hand (an interactive session): vim f\nmake\n"
	if text != want {
		t.Errorf("got %q want %q", text, want)
	}
	// What it makes with new --from is the same as slice 1 makes of any script.
	d, err := parseScript("l.sh", []byte(text))
	if err != nil || d.Interp != "zsh" || len(d.Steps) != 1 {
		t.Errorf("%+v %v", d, err)
	}
}

func TestSweepRecordingsRemovesOnlyTheDeadOnes(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	mk := func(name string) string {
		p := filepath.Join(tmp, name)
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dead := mk(fmt.Sprintf("%s%d-abc", recordDirPrefix, 2147483000))
	alive := mk(fmt.Sprintf("%s%d-abc", recordDirPrefix, os.Getpid()))
	other := mk("zoidberg-record-notapid-abc")
	unrelated := mk("something-else")
	sweepRecordings()
	for p, wantExists := range map[string]bool{dead: false, alive: true, other: true, unrelated: true} {
		if _, err := os.Stat(p); (err == nil) != wantExists {
			t.Errorf("%s: exists = %v, want %v", filepath.Base(p), err == nil, wantExists)
		}
	}
}

func TestRecordLearnedValuesNeedSixCharacters(t *testing.T) {
	lines := prepareRecording([]captured{
		{0, "mysql -p'abcdef' x"}, {0, "echo abcdef"},
		{0, "mysql -p'vwxyz' x"}, {0, "echo vwxyz"},
	})
	if got := lines[1].Text; got != `echo "${PASSWORD}"` {
		t.Errorf("a value of six characters: %q", got)
	}
	if got := lines[3].Text; got != "echo vwxyz" {
		t.Errorf("a value of five characters: %q", got)
	}
}

func TestRecordFiveWaysAWordIsNotASecret(t *testing.T) {
	// What looks like a secret by name but is a variable, a flag without a value
	// or a path is left as it is.
	for _, l := range []string{`echo "$TOKEN"`, `tool --password "$PASS"`, `ls /etc/passwd`, `tool --token`, `grep password file`} {
		if got := newSecretNames().clean(l); got.Text != l {
			t.Errorf("%q became %q", l, got.Text)
		}
	}
}

func TestRecordManualInstruction(t *testing.T) {
	want := "The recording had an interactive session here:\n\n    vim /etc/a.conf\n\nDo the same by hand and say what you did, or replace this step with one that does the work."
	if got := manualInstruction("vim /etc/a.conf"); got != want {
		t.Errorf("got %q", got)
	}
	if got := manualInstruction("a \\\n  b"); !strings.Contains(got, "    a \\\n      b\n") {
		t.Errorf("a command of two lines: %q", got)
	}
}

func TestWriteNewNeverWritesOverAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.sh")
	if err := writeNew(file, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := writeNew(file, []byte("two")); err == nil {
		t.Error("it wrote over a file")
	}
	if b, _ := os.ReadFile(file); string(b) != "one" {
		t.Errorf("the file is %q", b)
	}
}
