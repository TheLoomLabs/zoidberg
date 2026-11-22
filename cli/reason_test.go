package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

const reasonTargets = `{
  "targets": {
    "prod": {"require_reason": true, "webhook": "env:TEST_RUN_WEBHOOK",
             "settings": {"host": "db.prod"}, "secrets": {"dsn": "keychain:tool/prod"}},
    "dev": {"settings": {"host": "db.dev"}}
  }
}`

// reasonTool is one action, s r deploy, taking --host, --dsn and --name;
// its second step fails while fail is set.
type reasonTool struct {
	first, second *fakeStep
}

func newReasonTool() *reasonTool {
	return &reasonTool{first: &fakeStep{name: "first"}, second: &fakeStep{name: "second"}}
}

func (rt *reasonTool) systems() []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "deploy",
		Params: []Param{{Name: "host"}, {Name: "dsn"}, {Name: "name"}},
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{rt.first, rt.second}, nil
		},
	}}}}}}
}

// hookServer records the messages a webhook gets.
type hookServer struct {
	*httptest.Server
	mu       sync.Mutex
	messages []runMessage
	raw      []string
	status   int
	delay    time.Duration
}

func newHookServer(t *testing.T) *hookServer {
	h := &hookServer{status: http.StatusOK}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m runMessage
		if err := json.Unmarshal(body, &m); err != nil || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s: %s: %v", r.Method, r.Header.Get("Content-Type"), body, err)
		}
		h.mu.Lock()
		h.messages, h.raw = append(h.messages, m), append(h.raw, string(body))
		status, delay := h.status, h.delay
		h.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *hookServer) got() []runMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]runMessage(nil), h.messages...)
}

// --reason is recorded in the start event, the audit log, runs and runs
// show, for the run and for each resume.
func TestReasonRecorded(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, rt := t.TempDir(), newReasonTool()
	rt.second.applyErr = errors.New("boom")
	cfg := writeConfig(t, reasonTargets)
	t.Setenv("TEST_RUN_WEBHOOK", newHookServer(t).URL)

	out, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "dev", "s", "r", "deploy", "--reason", "  CHG-1234 rotate the keys ", "--output", "json")
	if ExitCode(err) != ExitFailed || !strings.Contains(out, `"event":"start"`) || !strings.Contains(out, `"reason":"CHG-1234 rotate the keys"`) {
		t.Fatalf("exit %d, output:\n%s", ExitCode(err), out)
	}
	rt.second.applyErr = nil
	if _, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "dev", "s", "r", "deploy", "--resume", "--reason", "CHG-1235 after the fix"); err != nil {
		t.Fatalf("resume: %v\n%s", err, errOut)
	}

	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-dev", "*", "audit.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("audit logs: %v", matches)
	}
	audit, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var starts []string
	for line := range strings.Lines(string(audit)) {
		var l auditLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if l.Run == "start" {
			starts = append(starts, l.Reason)
		}
	}
	if len(starts) != 2 || starts[0] != "CHG-1234 rotate the keys" || starts[1] != "CHG-1235 after the fix" {
		t.Errorf("start lines' reasons = %q", starts)
	}

	out, _, err = execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs")
	if err != nil || !strings.Contains(out, "REASON") || !strings.Contains(out, "CHG-1234 rotate the keys") {
		t.Errorf("runs: %v\n%s", err, out)
	}
	out, _, err = execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "--output", "json")
	if err != nil || !strings.Contains(out, `"reason":"CHG-1234 rotate the keys"`) {
		t.Errorf("runs --output json: %v\n%s", err, out)
	}
	out, _, err = execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "runs", "show", latestRun(t, dir, rt.systems()))
	user := engine.Operator()
	for _, want := range []string{
		"reason   CHG-1234 rotate the keys\n",
		"started     by " + user + ": CHG-1234 rotate the keys\n",
		"resumed     by " + user + ": CHG-1235 after the fix\n",
	} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("runs show lacks %q: %v\n%s", want, err, out)
		}
	}
}

// --reason must be one line of text, of at most 500 bytes.
func TestReasonChecked(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, reason := range []string{"two\nlines", "esc \x1b[2J", strings.Repeat("x", 501),
		"CHG-1 \u202eko", "line\u2028break", "para\u2029break", "zero\u200bwidth", "bad \xff utf-8", "c1 \u0085 x"} {
		rt := newReasonTool()
		_, errOut, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "s", "r", "deploy", "--reason", reason)
		if ExitCode(err) != ExitUsage || !strings.Contains(errOut+err.Error(), "--reason must be one line of text, at most 500 bytes") || rt.first.checks != 0 {
			t.Errorf("reason %q: exit %d, %v, %d checks", reason, ExitCode(err), err, rt.first.checks)
		}
	}
	rt := newReasonTool()
	if _, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "s", "r", "deploy", "--reason", strings.Repeat("é", 250)); err != nil {
		t.Errorf("500 bytes: %v", err)
	}
}

// A target with require_reason refuses a run without --reason before any
// check, with exit code 2; a dry run doesn't need one.
func TestReasonRequired(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TEST_RUN_WEBHOOK", "http://127.0.0.1:1/unused")
	cfg := writeConfig(t, reasonTargets)
	for _, reason := range []string{"", "   "} {
		dir, rt := t.TempDir(), newReasonTool()
		args := []string{"--config", cfg, "--target", "prod", "s", "r", "deploy", "--yes"}
		if reason != "" {
			args = append(args, "--reason", reason)
		}
		_, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), args...)
		want := `target prod needs --reason, saying why this run is made, such as --reason "CHG-1234 rotate the keys"`
		if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), want) || rt.first.checks != 0 {
			t.Errorf("reason %q: exit %d, %v, %d checks", reason, ExitCode(err), err, rt.first.checks)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("reason %q: the state directory has %d entries", reason, len(entries))
		}
	}
	rt := newReasonTool()
	if _, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--dry-run"); err != nil || rt.first.checks != 1 {
		t.Errorf("dry run: %v, %d checks", err, rt.first.checks)
	}
	// Another target doesn't require it.
	rt = newReasonTool()
	if _, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "dev", "s", "r", "deploy"); err != nil {
		t.Errorf("dev: %v", err)
	}
}

// A target's webhook gets a message when a run starts and when it ends,
// with no secrets; a dry run sends none.
func TestWebhook(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL+"/hooks/T01/s3cr3t-path")
	cfg := writeConfig(t, reasonTargets)
	dir, rt := t.TempDir(), newReasonTool()
	rt.second.applyErr = errors.New("disk full at s3cr3t-path")

	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--dry-run"); err != nil || len(hook.got()) != 0 {
		t.Fatalf("dry run: %v, %d messages", err, len(hook.got()))
	}
	_, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "prod", "s", "r", "deploy", "--name", "app", "--yes", "--reason", "CHG-1234 deploy")
	if ExitCode(err) != ExitFailed || strings.Contains(errOut, "warning") {
		t.Fatalf("exit %d, stderr %s", ExitCode(err), errOut)
	}
	rt.second.applyErr = nil
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""),
		"--config", cfg, "--target", "prod", "s", "r", "deploy", "--name", "app", "--yes", "--reason", "CHG-1234 again", "--resume"); err != nil {
		t.Fatal(err)
	}

	user := engine.Operator()
	values := map[string]string{"host": "db.prod", "dsn": "keychain:tool/prod", "name": "app"}
	got := hook.got()
	want := []runMessage{
		{V: 1, Event: "start", Text: "tool: s r deploy on prod (dsn=keychain:tool/prod host=db.prod name=app): started by " + user + ": CHG-1234 deploy",
			Tool: "tool", Action: "s r deploy", Target: "prod", Values: values, Reason: "CHG-1234 deploy", User: user},
		{V: 1, Event: "end", Text: "tool: s r deploy on prod (dsn=keychain:tool/prod host=db.prod name=app): failed at second: CHG-1234 deploy",
			Tool: "tool", Action: "s r deploy", Target: "prod", Values: values, Reason: "CHG-1234 deploy", User: user, Result: "failed", FailedStep: "second"},
		{V: 1, Event: "start", Text: "tool: s r deploy on prod (dsn=keychain:tool/prod host=db.prod name=app): resumed by " + user + ": CHG-1234 again",
			Tool: "tool", Action: "s r deploy", Target: "prod", Values: values, Reason: "CHG-1234 again", User: user, Resume: true},
		{V: 1, Event: "end", Text: "tool: s r deploy on prod (dsn=keychain:tool/prod host=db.prod name=app): ok: CHG-1234 again",
			Tool: "tool", Action: "s r deploy", Target: "prod", Values: values, Reason: "CHG-1234 again", User: user, Resume: true, Result: "ok"},
	}
	if len(got) != len(want) {
		t.Fatalf("%d messages: %+v", len(got), got)
	}
	for i := range want {
		g := got[i]
		if _, err := time.Parse(time.RFC3339, g.Time); err != nil {
			t.Errorf("message %d: time %q", i, g.Time)
		}
		g.Time = ""
		gj, _ := json.Marshal(g, json.Deterministic(true))
		wj, _ := json.Marshal(want[i], json.Deterministic(true))
		if string(gj) != string(wj) {
			t.Errorf("message %d:\n got %s\nwant %s", i, gj, wj)
		}
	}
	for _, raw := range hook.raw {
		if strings.Contains(raw, "disk full") || strings.Contains(raw, "s3cr3t") {
			t.Errorf("a message holds the error or the URL: %s", raw)
		}
	}
}

// A webhook that fails, is slow or can't be reached warns, without its URL,
// and the run goes on.
func TestWebhookFailures(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	defer func(d time.Duration) { webhookTimeout = d }(webhookTimeout)
	webhookTimeout = 200 * time.Millisecond
	cfg := writeConfig(t, reasonTargets)

	broken := newHookServer(t)
	broken.status = http.StatusInternalServerError
	slow := newHookServer(t)
	slow.delay = 5 * time.Second
	closed := newHookServer(t)
	closed.Close()
	for name, c := range map[string]struct {
		url  string // "" unsets the variable
		want string
	}{
		"500":         {broken.URL + "/hooks/s3cr3t-path", "warning: target prod's webhook didn't get the start message: 500 Internal Server Error; the run goes on"},
		"slow":        {slow.URL + "/hooks/s3cr3t-path", "warning: target prod's webhook didn't get the start message: context deadline exceeded"},
		"slow, é":     {slow.URL + "/hooks/s3cr3t-pä th", "warning: target prod's webhook didn't get the start message: context deadline exceeded"},
		"slow, HTTP":  {"HTTP" + strings.TrimPrefix(slow.URL, "http") + "/hooks/s3cr3t-path", "warning: target prod's webhook didn't get the start message: context deadline exceeded"},
		"unreachable": {closed.URL + "/hooks/s3cr3t-path", "warning: target prod's webhook didn't get the start message: dial tcp "},
		"bad url":     {"::not a url s3cr3t-path", "warning: target prod's webhook didn't get the start message: the webhook's URL is not valid; the run goes on"},
		"unresolved":  {"", "warning: target prod's webhook didn't get the start message: resolve env:TEST_RUN_WEBHOOK: "},
	} {
		if c.url == "" {
			os.Unsetenv("TEST_RUN_WEBHOOK")
		} else {
			t.Setenv("TEST_RUN_WEBHOOK", c.url)
		}
		rt := newReasonTool()
		start := time.Now()
		_, errOut, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--yes", "--reason", "r")
		if err != nil || rt.second.applies != 1 {
			t.Errorf("%s: the run failed: %v", name, err)
		}
		if !strings.Contains(errOut, c.want) || strings.Contains(errOut, "s3cr3t") || strings.Contains(errOut, "/hooks") {
			t.Errorf("%s: stderr:\n%s\nwant %q, and no URL", name, errOut, c.want)
		}
		if name == "unresolved" && strings.Count(errOut, "warning") != 1 {
			t.Errorf("unresolved: one warning wanted, for the start:\n%s", errOut)
		}
		if name == "500" && !strings.Contains(errOut, "didn't get the end message: 500 Internal Server Error") {
			t.Errorf("500: no warning for the end message:\n%s", errOut)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Errorf("%s: the run took %v", name, elapsed)
		}
	}
}

// A webhook in the targets file must be a reference; the error doesn't
// show it.
func TestWebhookNotARef(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"prod": {"webhook": "https://hooks.example.com/T01/s3cr3t"}}}`)
	_, _, err := execute(context.Background(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitUsage || err == nil || !strings.Contains(err.Error(), "target prod: webhook is not a reference") || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("exit %d, %v", ExitCode(err), err)
	}
}

// config show says which targets need --reason and where their webhook
// comes from, as a reference.
func TestConfigShowReasonAndWebhook(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, reasonTargets)
	out, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "s", "config", "show")
	if want := "  prod (needs --reason, webhook from env:TEST_RUN_WEBHOOK): dsn=keychain:tool/prod host=db.prod\n"; err != nil || !strings.Contains(out, want) {
		t.Errorf("config show: %v\n%s\nwant %q", err, out, want)
	}
}

// A parameter can't be called reason: every action takes --reason.
func TestReasonReserved(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), `"reason"`) {
			t.Errorf("recovered %v, want a panic naming reason", r)
		}
	}()
	New("tool", System{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name: "a", Params: []Param{{Name: "reason"}}, Build: func(Values) ([]engine.Step, error) { return nil, nil },
	}}}}})
}

// A run that finds another one holding the lock never started: its webhook
// gets nothing.
func TestWebhookLocked(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	cfg := writeConfig(t, reasonTargets)
	dir := t.TempDir()
	args := []string{"--config", cfg, "--target", "prod", "s", "r", "deploy", "--yes", "--reason", "r"}
	if _, _, err := execute(t.Context(), dir, newReasonTool().systems(), strings.NewReader(""), args...); err != nil || len(hook.got()) != 2 {
		t.Fatalf("first run: %v, %d messages", err, len(hook.got()))
	}
	states, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-prod", "*", "state.json"))
	if len(states) != 1 {
		t.Fatalf("state files: %v", states)
	}
	lock, err := engine.LockState(states[0])
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	_, _, err = execute(t.Context(), dir, newReasonTool().systems(), strings.NewReader(""), args...)
	if ExitCode(err) != ExitLocked || len(hook.got()) != 2 {
		t.Errorf("locked: exit %d, %d messages; want 4 and none more", ExitCode(err), len(hook.got()))
	}
	// Nor does a --resume that is refused: there is nothing to resume.
	_, _, err = execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), append(args, "--resume")...)
	if ExitCode(err) != ExitUsage || len(hook.got()) != 2 {
		t.Errorf("refused resume: exit %d, %d messages; want 2 and none more", ExitCode(err), len(hook.got()))
	}
}
