package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/cred"
)

// credService is a service that makes credentials and revokes them, which
// the tests put where the tool would call Vault.
type credService struct {
	made      atomic.Int32
	revokeErr atomic.Pointer[error]
	revoked   []string
}

func (s *credService) install(t *testing.T) {
	t.Helper()
	old := revokeCredential
	revokeCredential = s.revoke
	t.Cleanup(func() { revokeCredential = old })
}

func (s *credService) revoke(_ context.Context, id string) error {
	if e := s.revokeErr.Load(); e != nil {
		return *e
	}
	s.revoked = append(s.revoked, id)
	return nil
}

func (s *credService) make(ctx context.Context) (*cred.Cred, error) {
	id := fmt.Sprintf("database/creds/app/lease-%d", s.made.Add(1))
	return &cred.Cred{ID: id, Path: "database/creds/app", Expires: time.Now().Add(time.Hour), Data: []byte(`{"username":"v-app-1","password":"s3cr3t-pw"}`),
		Revoke: func(ctx context.Context) error { return s.revoke(ctx, id) }}, nil
}

// credUse uses the credential of database/creds/app, in Check or in Apply.
type credUse struct {
	svc     *credService
	inCheck bool
	fail    error
}

func (credUse) Name() string { return "connect" }
func (c credUse) use(ctx context.Context) error {
	_, err := cred.From(ctx).Get(ctx, "database/creds/app", c.svc.make)
	return err
}
func (c credUse) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	if c.inCheck {
		return false, c.use(ctx)
	}
	return false, nil
}
func (c credUse) Apply(ctx context.Context, _ *engine.Env) error {
	if err := c.use(ctx); err != nil {
		return err
	}
	return c.fail
}

func credSystems(svc *credService, inCheck bool, fail error) []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{
		{Name: "a", Steps: []engine.Step{credUse{svc: svc, inCheck: inCheck, fail: fail}}},
	}}}}}
}

func TestARunMakesAndRevokesACredentialAndTheHistoryAndTheRecordSayWhat(t *testing.T) {
	svc := &credService{}
	svc.install(t)
	dir := t.TempDir()
	out, errOut, err := execute(t.Context(), dir, credSystems(svc, false, nil), strings.NewReader(""), "s", "r", "a")
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	// What the tool tells the person goes to stderr, with the steps' results on stdout.
	for _, want := range []string{"made        credential database/creds/app (lease database/creds/app/lease-1, ends ", "revoked     credential database/creds/app (lease database/creds/app/lease-1)\n"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if !strings.Contains(out, "applied     connect\n") {
		t.Errorf("stdout:\n%s", out)
	}
	if len(svc.revoked) != 1 || svc.revoked[0] != "database/creds/app/lease-1" {
		t.Errorf("revoked %v", svc.revoked)
	}

	id := lastRun(t, dir, svc)
	shown, _, err := execute(t.Context(), dir, credSystems(svc, false, nil), strings.NewReader(""), "runs", "show", id)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"credential-made database/creds/app (lease database/creds/app/lease-1, ends ", "credential-revoked database/creds/app (lease database/creds/app/lease-1)\n", "ended       ok\n"} {
		if !strings.Contains(shown, want) {
			t.Errorf("runs show lacks %q:\n%s", want, shown)
		}
	}
	md, _, err := execute(t.Context(), dir, credSystems(svc, false, nil), strings.NewReader(""), "runs", "show", id, "--output", "markdown")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, "## Credentials\n") || !strings.Contains(md, "| Time | Credential | Result | Lease | Ends |") || !strings.Contains(md, "| `database/creds/app` | made | `database/creds/app/lease-1` |") || !strings.Contains(md, "| `database/creds/app` | revoked | `database/creds/app/lease-1` |") {
		t.Errorf("the change record:\n%s", md)
	}
	for _, text := range []string{out, errOut, shown, md} {
		if strings.Contains(text, "s3cr3t-pw") {
			t.Error("the value reached the output, the history or the record")
		}
	}
}

func TestACredentialThatCouldNotBeRevokedLeavesAWarningAndTheNextRunRevokesIt(t *testing.T) {
	svc := &credService{}
	svc.install(t)
	down := errors.New("Vault denied the revoke: the token's policy needs path \"sys/leases/revoke/database/creds/app/*\" { capabilities = [\"update\"] }")
	svc.revokeErr.Store(&down)
	dir := t.TempDir()
	out, _, err := execute(t.Context(), dir, credSystems(svc, false, nil), strings.NewReader(""), "s", "r", "a", "--output", "json")
	if err != nil {
		t.Fatalf("a failed revoke changed the exit code: %v", err)
	}
	if !strings.Contains(out, `"event":"credential"`) || !strings.Contains(out, `"result":"credential-not-revoked"`) || !strings.Contains(out, `"lease":"database/creds/app/lease-1"`) || !strings.Contains(out, `"result":"ok"`) {
		t.Errorf("events:\n%s", out)
	}
	shown, _, _ := execute(t.Context(), dir, credSystems(svc, false, nil), strings.NewReader(""), "runs", "show", lastRun(t, dir, svc))
	if !strings.Contains(shown, "credential-not-revoked database/creds/app (lease database/creds/app/lease-1") || !strings.Contains(shown, "needs path") {
		t.Errorf("runs show:\n%s", shown)
	}
	// Vault is back: the next run of the action says it revokes what was left.
	svc.revokeErr.Store(nil)
	_, out, err = execute(t.Context(), dir, credSystems(svc, false, nil), strings.NewReader(""), "s", "r", "a")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "revoked     credential database/creds/app (lease database/creds/app/lease-1), left by an earlier run") {
		t.Errorf("output:\n%s", out)
	}
	if len(svc.revoked) != 2 || svc.revoked[0] != "database/creds/app/lease-1" {
		t.Errorf("revoked %v", svc.revoked)
	}
}

func TestACheckThatMakesACredentialWritesItsLinesAndRotIgnoresThem(t *testing.T) {
	svc := &credService{}
	svc.install(t)
	dir := t.TempDir()
	if _, _, err := check(t, dir, credSystems(svc, true, nil)); err != nil && ExitCode(err) != ExitWouldChange {
		t.Fatal(err)
	}
	if len(svc.revoked) != 1 {
		t.Fatalf("revoked %v", svc.revoked)
	}
	b, err := os.ReadFile(filepath.Join(dir, "s", "r", "a", "audit.jsonl"))
	if err != nil {
		t.Fatalf("a check that made a credential left no audit log: %v", err)
	}
	log := string(b)
	for _, want := range []string{`"run":"start"`, `"dry_run":true`, `"result":"credential-made"`, `"result":"credential-revoked"`, `"result":"dry-run"`, `"run":"end"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
	if strings.Contains(log, "s3cr3t-pw") {
		t.Error("the value reached the log")
	}
	shown, _, err := execute(t.Context(), dir, credSystems(svc, true, nil), strings.NewReader(""), "runs", "show", lastRun(t, dir, svc))
	if err != nil || !strings.Contains(shown, "dry run") || !strings.Contains(shown, "credential-made") {
		t.Errorf("runs show of a dry run: %v\n%s", err, shown)
	}
	// A check that made no credential writes no history.
	dir2 := t.TempDir()
	if _, _, err := check(t, dir2, credSystems(svc, false, nil)); err != nil && ExitCode(err) != ExitWouldChange {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "s", "r", "a", "audit.jsonl")); err == nil {
		t.Error("a check that made no credential wrote an audit log")
	}
}

func TestRotDoesNotTakeADryRunForARun(t *testing.T) {
	h := rotHistory{}
	h.run("s r alpha", "prod", 5, "a-ok", "ok", "")
	dir := "s/r/alpha/target-prod"
	line := func(secs int, rest string) string {
		return fmt.Sprintf(`{"time":%q,"run_id":"a-dry",%s,"target":"prod"}`, rat(1, secs), rest)
	}
	h[dir] = append(h[dir],
		line(0, `"run":"start","user":"ann","dry_run":true`),
		line(1, `"result":"credential-made","lease":"database/creds/app/x","path":"database/creds/app"`),
		line(2, `"result":"credential-revoked","lease":"database/creds/app/x","path":"database/creds/app"`),
		line(3, `"run":"end","result":"dry-run"`))
	o := rot(t, h.write(t), rotConfig)
	if o.err != nil {
		t.Fatal(o.err, o.stderr)
	}
	wantCodes(t, o, "s r alpha")

	// A dry run alone is not a run: the process was never run.
	h = rotHistory{}
	h["s/r/alpha/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"a-dry","run":"start","user":"ann","dry_run":true,"target":"prod"}`, rat(1, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"a-dry","run":"end","result":"dry-run","target":"prod"}`, rat(1, 3)),
	}
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha", "never-run")

	// Nor is one that was killed before its end line: its start line says what it was.
	h = rotHistory{}
	h["s/r/alpha/target-prod"] = []string{
		fmt.Sprintf(`{"time":%q,"run_id":"a-dry","run":"start","user":"ann","dry_run":true,"target":"prod"}`, rat(1, 0)),
		fmt.Sprintf(`{"time":%q,"run_id":"a-dry","result":"credential-made","lease":"database/creds/app/x","path":"database/creds/app","target":"prod"}`, rat(1, 1)),
	}
	wantCodes(t, rot(t, h.write(t), rotConfig), "s r alpha", "never-run")
}

// lastRun is the ID of the newest run in dir.
func lastRun(t *testing.T, dir string, svc *credService) string {
	t.Helper()
	out, _, err := execute(t.Context(), dir, credSystems(svc, false, nil), strings.NewReader(""), "runs", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	return jsonRuns(t, out)[0].ID
}

func credShip(svc *credService, inCheck bool) []System {
	return []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{
		Name:   "ship",
		Params: []Param{{Name: "host"}},
		Build: func(Values) ([]engine.Step, error) {
			return []engine.Step{engine.Undo(credUse{svc: svc, inCheck: inCheck}, &fakeStep{name: "un-connect"})}, nil
		},
	}}}}}}
}

func TestARevertCarriesAndThenRevokesTheCredentialTheRunItUndoesCouldNotRevoke(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	svc := &credService{}
	svc.install(t)
	state, cfg := t.TempDir(), writeConfig(t, revConfig)
	run := func(args ...string) (string, string, error) {
		return execute(t.Context(), state, credShip(svc, false), strings.NewReader(""), append([]string{"--config", cfg, "--target", "prod", "s", "r", "ship", "--reason", "CHG-1"}, args...)...)
	}
	down := errors.New("Vault is down")
	svc.revokeErr.Store(&down)
	out, _, err := run("--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	id := runIDOf(t, out)
	// The revert replaces the state of the action, and the note of the credential
	// that is still live must come through it: Vault is still down.
	_, errOut, err := run("--revert", id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut, "was not revoked") || !strings.Contains(errOut, "lease-1") {
		t.Errorf("the revert should say the credential of the run is still live:\n%s", errOut)
	}
	st, _ := os.ReadFile(findFile(t, state, "state.json"))
	if !strings.Contains(string(st), "lease-1") {
		t.Errorf("the revert lost the note of a live credential:\n%s", st)
	}
	// Vault is back: the next revert (a run of the same action and target) revokes it.
	svc.revokeErr.Store(nil)
	_, errOut, err = run("--revert", id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut, "(lease database/creds/app/lease-1), left by an earlier run") || len(svc.revoked) != 1 {
		t.Errorf("revoked %v\n%s", svc.revoked, errOut)
	}
}

func TestADryRunOfAnActionThatMakesACredentialKeepsItsLines(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	svc := &credService{}
	svc.install(t)
	state := t.TempDir()
	if _, _, err := execute(t.Context(), state, credShip(svc, true), strings.NewReader(""), "s", "r", "ship", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(findFile(t, state, "audit.jsonl"))
	if err != nil {
		t.Fatalf("no history of a dry run that made a credential: %v", err)
	}
	if !strings.Contains(string(b), `"result":"credential-made"`) || !strings.Contains(string(b), `"result":"credential-revoked"`) || len(svc.revoked) != 1 {
		t.Errorf("revoked %v\n%s", svc.revoked, b)
	}
}

// findFile is the path of the one file called name under dir.
func findFile(t *testing.T, dir, name string) string {
	t.Helper()
	var found []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if d != nil && !d.IsDir() && d.Name() == name {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 1 {
		t.Fatalf("files called %s under the state directory: %v", name, found)
	}
	return found[0]
}

// A failing step that quotes the credential it was given must not get it to the
// screen, the JSON events, the history or the target's webhook.
func TestAStepsFailureQuotingTheCredentialReachesNoOutlet(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	svc := &credService{}
	svc.install(t)
	var mu sync.Mutex
	var bodies []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
	}))
	defer hook.Close()
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	cfg := writeConfig(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK"}}}`)
	systems := []System{{Name: "s", Resources: []Resource{{Name: "r", Actions: []Action{{Name: "a", Steps: []engine.Step{
		credUse{svc: svc},
		&fakeStep{name: "migrate", applyErr: errors.New("dial postgres://v-app-1:s3cr3t-pw@db/app: refused")},
	}}}}}}}
	dir := t.TempDir()
	out, errOut, err := execute(t.Context(), dir, systems, strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "a", "--output", "json")
	if err == nil {
		t.Fatal("the step should have failed")
	}
	shown, _, _ := execute(t.Context(), dir, systems, strings.NewReader(""), "runs", "show", lastRun(t, dir, svc))
	b, _ := os.ReadFile(findFile(t, dir, "audit.jsonl"))
	mu.Lock()
	all := out + errOut + err.Error() + shown + string(b) + strings.Join(bodies, "\n")
	n := len(bodies)
	mu.Unlock()
	if n == 0 {
		t.Fatal("the webhook heard nothing")
	}
	if strings.Contains(all, "s3cr3t-pw") {
		t.Errorf("the password reached an outlet:\n%s", all)
	}
	if !strings.Contains(out, "postgres://v-app-1:[redacted]@db/app") {
		t.Errorf("the events should still say what failed:\n%s", out)
	}
}
