//go:build integration

package leasetest_test

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/leasetest"
	"github.com/TheLoomLabs/zoidberg/internal/pgtest"
	"github.com/TheLoomLabs/zoidberg/internal/vaulttest"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"

	"github.com/TheLoomLabs/zoidberg/internal/testchild"
)

// These tests run Vault's database engine for real: a Vault dev server whose
// PostgreSQL plugin makes and drops roles on an embedded PostgreSQL server,
// and a step that connects as the role Vault made for the run.

const credPath = leasetest.Path

// lab is the servers and the code under test that talks to them.
type lab struct {
	*leasetest.Lab
	l *secret.Local
}

func newLab(t *testing.T) *lab { return &lab{Lab: leasetest.New(t), l: &secret.Local{}} }

// useStep resolves both fields of the credential, connects to PostgreSQL as
// the role they name, and then does what do says.
type useStep struct {
	lb      *lab
	name    string
	ref     string // the credential's path and parameters
	inCheck bool   // use it in Check, which a dry run runs
	do      func(ctx context.Context, db *sqlexec.DB) error
	user    string
	pass    string
	out     func(string)
}

func (s *useStep) Name() string { return s.name }

func (s *useStep) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	if s.inCheck {
		return false, s.use(ctx)
	}
	return false, nil
}

func (s *useStep) Apply(ctx context.Context, env *engine.Env) error {
	return s.use(ctx)
}

func (s *useStep) use(ctx context.Context) error {
	ref := s.ref
	if ref == "" {
		ref = credPath
	}
	user, err := s.lb.l.Resolve(ctx, "vault-lease:"+ref+"#username")
	if err != nil {
		return err
	}
	pass, err := s.lb.l.Resolve(ctx, "vault-lease:"+ref+"#password")
	if err != nil {
		return err
	}
	s.user, s.pass = user, pass
	db, err := sqlexec.Open(pgtest.DSN(s.lb.Port, user, pass))
	if err != nil {
		return err
	}
	defer db.Close()
	var who string
	if err := db.DB.QueryRowContext(ctx, "SELECT current_user").Scan(&who); err != nil {
		return err
	}
	if who != user {
		return fmt.Errorf("connected as %q, not %q", who, user)
	}
	if s.do != nil {
		return s.do(ctx, db)
	}
	return nil
}

// line is one line of the audit log, as far as these tests read it.
type line struct {
	Run     string    `json:"run"`
	Result  string    `json:"result"`
	Lease   string    `json:"lease"`
	Path    string    `json:"path"`
	Error   string    `json:"error"`
	Expires time.Time `json:"expires"`
	DryRun  bool      `json:"dry_run"`
}

func (l line) kind() string {
	if l.Run != "" {
		return "run:" + l.Run
	}
	return l.Result
}

// outcome is what a run left behind.
type outcome struct {
	err     error
	out     string
	audit   []line
	state   string
	rawLog  string
	dir     string
	statePt string
	auditPt string
}

func (o outcome) kinds() []string {
	var k []string
	for _, l := range o.audit {
		k = append(k, l.kind())
	}
	return k
}

func (o outcome) leases() []string {
	var ids []string
	for _, l := range o.audit {
		if l.Result == "credential-made" {
			ids = append(ids, l.Lease)
		}
	}
	return ids
}

// run runs steps in the state and history directory dir, which is the
// same one for runs of the same action on the same target.
func (lb *lab) run(t *testing.T, dir string, env engine.Env, steps ...engine.Step) outcome {
	t.Helper()
	return lb.runWith(t, dir, env, lb.l.RevokeLease, steps...)
}

func (lb *lab) runWith(t *testing.T, dir string, env engine.Env, revoke func(context.Context, string) error, steps ...engine.Step) outcome {
	t.Helper()
	o := outcome{dir: dir, statePt: filepath.Join(dir, "state.json"), auditPt: filepath.Join(dir, "audit.jsonl")}
	var out strings.Builder
	env.Out, env.Prompt = &out, &out
	r := &engine.Runner{Steps: steps, Options: engine.Options{StatePath: o.statePt, AuditPath: o.auditPt, RevokeCredential: revoke}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	o.err = r.Run(ctx, &env)
	return lb.finish(t, o, out.String())
}

func (lb *lab) finish(t *testing.T, o outcome, out string) outcome {
	t.Helper()
	o.out = out
	if b, err := os.ReadFile(o.auditPt); err == nil {
		o.rawLog = string(b)
		for l := range strings.SplitSeq(strings.TrimSpace(o.rawLog), "\n") {
			var rec line
			if err := json.Unmarshal([]byte(l), &rec); err != nil {
				t.Fatalf("audit line %q: %v", l, err)
			}
			o.audit = append(o.audit, rec)
		}
	}
	if b, err := os.ReadFile(o.statePt); err == nil {
		o.state = string(b)
	}
	return o
}

// noValue fails the test if the password of any step reached what the run
// showed or kept.
func noValue(t *testing.T, o outcome, steps ...*useStep) {
	t.Helper()
	for _, s := range steps {
		if s.pass == "" {
			continue
		}
		for what, text := range map[string]string{"output": o.out, "audit log": o.rawLog, "state": o.state, "error": fmt.Sprint(o.err)} {
			if strings.Contains(text, s.pass) {
				t.Errorf("the credential's password is in the %s:\n%s", what, text)
			}
		}
	}
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s\n got %v\nwant %v", what, got, want)
	}
}

func TestShortLivedCredentialsAgainstTheDatabaseEngine(t *testing.T) {
	lb := newLab(t)
	noRoles := func(t *testing.T) {
		t.Helper()
		if r := lb.Roles(t); len(r) != 0 {
			t.Errorf("roles left on the server: %v", r)
		}
	}

	t.Run("one lease serves both fields, the step connects as the role, the role is gone after", func(t *testing.T) {
		step := &useStep{lb: lb, name: "connect"}
		var during []string
		step.do = func(context.Context, *sqlexec.DB) error { during = lb.Roles(t); return nil }
		o := lb.run(t, t.TempDir(), engine.Env{}, step)
		if o.err != nil {
			t.Fatalf("%v\n%s", o.err, o.out)
		}
		if len(during) != 1 || during[0] != step.user {
			t.Errorf("roles while the step ran: %v, the step connected as %q", during, step.user)
		}
		equal(t, "audit", o.kinds(), []string{"run:start", "credential-made", "applied", "credential-revoked", "run:end"})
		ids := o.leases()
		if len(ids) != 1 || !strings.HasPrefix(ids[0], credPath+"/") {
			t.Fatalf("leases %v", ids)
		}
		made := o.audit[1]
		if d := time.Until(made.Expires); d < 55*time.Minute || d > 65*time.Minute || made.Path != credPath {
			t.Errorf("the line of the credential: %+v (ends in %v)", made, d)
		}
		noRoles(t)
		if !lb.LeaseGone(ids[0]) {
			t.Error("Vault still knows the lease")
		}
		if strings.Contains(o.state, "credentials") {
			t.Errorf("the state still notes a credential:\n%s", o.state)
		}
		noValue(t, o, step)
		for _, want := range []string{"made", credPath, ids[0], "revoked"} {
			if !strings.Contains(o.out, want) {
				t.Errorf("the output lacks %q:\n%s", want, o.out)
			}
		}
	})

	t.Run("a step that fails, a declined gate and a stopped run each revoke it", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			steps func(use *useStep) []engine.Step
			env   engine.Env
			stop  bool
		}{
			{"a step fails", func(u *useStep) []engine.Step {
				// The step's own message quotes the connection string, password and all.
				u.do = func(context.Context, *sqlexec.DB) error {
					return errors.New("the migration failed on " + pgtest.DSN(lb.Port, u.user, u.pass))
				}
				return []engine.Step{u}
			}, engine.Env{}, false},
			{"a gate is declined", func(u *useStep) []engine.Step {
				return []engine.Step{u, &engine.Gate{StepName: "go", Summary: "Restarts production."}}
			}, engine.Env{In: strings.NewReader("n\n")}, false},
			{"the context is cancelled", func(u *useStep) []engine.Step {
				u.do = func(ctx context.Context, _ *sqlexec.DB) error { <-ctx.Done(); return ctx.Err() }
				return []engine.Step{u}
			}, engine.Env{}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				step := &useStep{lb: lb, name: "connect"}
				dir := t.TempDir()
				var o outcome
				if tc.stop {
					ctx, cancel := context.WithCancel(t.Context())
					step.do = func(c context.Context, _ *sqlexec.DB) error { cancel(); <-c.Done(); return c.Err() }
					var out strings.Builder
					env := tc.env
					env.Out, env.Prompt = &out, &out
					r := &engine.Runner{Steps: []engine.Step{step}, Options: engine.Options{StatePath: dir + "/state.json", AuditPath: dir + "/audit.jsonl", RevokeCredential: lb.l.RevokeLease}}
					err := r.Run(ctx, &env)
					o = lb.finish(t, outcome{err: err, statePt: dir + "/state.json", auditPt: dir + "/audit.jsonl"}, out.String())
				} else {
					o = lb.run(t, dir, tc.env, tc.steps(step)...)
				}
				if o.err == nil {
					t.Fatalf("the run didn't fail\n%s", o.out)
				}
				k := o.kinds()
				if len(k) < 3 || k[len(k)-2] != "credential-revoked" || k[len(k)-1] != "run:end" {
					t.Errorf("audit %v", k)
				}
				noRoles(t)
				for _, id := range o.leases() {
					if !lb.LeaseGone(id) {
						t.Errorf("Vault still knows the lease %s", id)
					}
				}
				noValue(t, o, step)
				if tc.name == "a step fails" && !strings.Contains(o.err.Error(), "the migration failed on postgres://") {
					t.Errorf("the error should still say what failed: %v", o.err)
				}
			})
		}
	})

	t.Run("a password of six characters is kept out as well as a long one", func(t *testing.T) {
		step := &useStep{lb: lb, name: "connect", ref: "database/creds/short"}
		step.do = func(context.Context, *sqlexec.DB) error {
			return errors.New("the migration failed on " + pgtest.DSN(lb.Port, step.user, step.pass))
		}
		o := lb.run(t, t.TempDir(), engine.Env{}, step)
		if len(step.pass) != 6 {
			t.Fatalf("the password policy should make a password of 6 characters: %q", step.pass)
		}
		if o.err == nil || !strings.Contains(o.err.Error(), "the migration failed on postgres://") {
			t.Fatalf("err = %v", o.err)
		}
		noValue(t, o, step)
		noRoles(t)
	})

	t.Run("a revoke that really fails says so in plain words, keeps the note, and the next run finishes it", func(t *testing.T) {
		dir := t.TempDir()
		// A table the role owns: Vault can't drop the role until it's gone.
		var step *useStep
		step = &useStep{lb: lb, name: "migrate", ref: "database/creds/bare", do: func(ctx context.Context, _ *sqlexec.DB) error {
			if err := lb.Admin.Exec(ctx, "CREATE TABLE owned_by_the_role (id int)"); err != nil {
				return err
			}
			return lb.Admin.Exec(ctx, "ALTER TABLE owned_by_the_role OWNER TO "+sqlexec.Ident(step.user))
		}}
		o := lb.run(t, dir, engine.Env{}, step)
		if o.err != nil {
			t.Fatalf("a failed revoke changed the result: %v\n%s", o.err, o.out)
		}
		ids := o.leases()
		equal(t, "audit", o.kinds(), []string{"run:start", "credential-made", "applied", "credential-not-revoked", "run:end"})
		if len(ids) != 1 {
			t.Fatalf("leases %v", ids)
		}
		for _, want := range []string{"warning: the credential database/creds/bare (lease " + ids[0] + ") was not revoked", "stays valid until", "the next run of this action on this target with the same values tries again"} {
			if !strings.Contains(o.out, want) {
				t.Errorf("the output lacks %q:\n%s", want, o.out)
			}
		}
		if e := o.audit[3].Error; e == "" || o.audit[3].Lease != ids[0] {
			t.Errorf("the not-revoked line: %+v", o.audit[3])
		}
		if !strings.Contains(o.state, ids[0]) {
			t.Errorf("the state lost the note of a credential that is still live:\n%s", o.state)
		}
		if r := lb.Roles(t); len(r) != 1 || r[0] != step.user {
			t.Fatalf("the role should still exist: %v", r)
		}
		noValue(t, o, step)

		// The table goes; the next run of the action revokes what was left.
		if err := lb.Admin.Exec(t.Context(), "DROP TABLE owned_by_the_role"); err != nil {
			t.Fatal(err)
		}
		o2 := lb.run(t, dir, engine.Env{}, &useStep{lb: lb, name: "later", inCheck: false, do: nil})
		if o2.err != nil {
			t.Fatalf("%v\n%s", o2.err, o2.out)
		}
		if !strings.Contains(o2.out, "revoked     credential "+"database/creds/bare"+" (lease "+ids[0]+"), left by an earlier run") {
			t.Errorf("the next run didn't say it revoked the earlier credential:\n%s", o2.out)
		}
		if strings.Contains(o2.state, ids[0]) {
			t.Errorf("the note stayed:\n%s", o2.state)
		}
		if !lb.LeaseGone(ids[0]) {
			t.Error("Vault still knows the lease")
		}
		// The second run made and revoked a credential of its own.
		noRoles(t)
	})

	t.Run("a dry run makes and revokes one only when a check uses it, and says so", func(t *testing.T) {
		dir := t.TempDir()
		none := lb.run(t, dir, engine.Env{DryRun: true}, &useStep{lb: lb, name: "plain"})
		if none.err != nil || len(none.audit) != 0 || none.state != "" {
			t.Fatalf("a dry run that makes no credential left history: %v %v %q", none.err, none.audit, none.state)
		}
		dir = t.TempDir()
		step := &useStep{lb: lb, name: "looks", inCheck: true}
		o := lb.run(t, dir, engine.Env{DryRun: true}, step)
		if o.err != nil {
			t.Fatalf("%v\n%s", o.err, o.out)
		}
		equal(t, "audit", o.kinds(), []string{"run:start", "credential-made", "credential-revoked", "run:end"})
		if !o.audit[0].DryRun || o.audit[3].Result != "dry-run" {
			t.Errorf("start %+v, end %+v", o.audit[0], o.audit[3])
		}
		if o.state != "" {
			t.Errorf("a dry run wrote a state file: %s", o.state)
		}
		noRoles(t)
		noValue(t, o, step)
	})

	t.Run("runs at the same time get a credential each", func(t *testing.T) {
		var wg sync.WaitGroup
		ready := make(chan struct{}, 2)
		release := make(chan struct{})
		steps := []*useStep{{lb: lb, name: "a"}, {lb: lb, name: "b"}}
		outs := make([]outcome, 2)
		for i, s := range steps {
			s.do = func(ctx context.Context, _ *sqlexec.DB) error {
				ready <- struct{}{}
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			dir := t.TempDir()
			wg.Go(func() { outs[i] = lb.run(t, dir, engine.Env{}, s) })
		}
		for range 2 {
			select {
			case <-ready:
			case <-time.After(time.Minute):
				t.Fatal("a run never reached its step")
			}
		}
		if r := lb.Roles(t); len(r) != 2 {
			t.Errorf("two runs, roles %v", r)
		}
		close(release)
		wg.Wait()
		for _, o := range outs {
			if o.err != nil {
				t.Errorf("%v\n%s", o.err, o.out)
			}
		}
		if steps[0].user == steps[1].user || outs[0].leases()[0] == outs[1].leases()[0] {
			t.Errorf("the runs shared a credential: %q %q", steps[0].user, steps[1].user)
		}
		noRoles(t)
	})

	t.Run("a run after a crash revokes the credential the killed one left", func(t *testing.T) {
		dir := t.TempDir()
		cmd := exec.Command(os.Args[0], "-test.run=^TestLeaseChild$")
		cmd.Env = append(os.Environ(), "ZOIDBERG_LEASE_CHILD="+dir, "ZOIDBERG_LEASE_PORT="+fmt.Sprint(lb.Port))
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill() })
		ready := make(chan string, 1)
		go func() {
			for sc := bufio.NewScanner(stdout); sc.Scan(); {
				if strings.HasPrefix(sc.Text(), "ready ") {
					ready <- strings.TrimPrefix(sc.Text(), "ready ")
					return
				}
			}
			close(ready)
		}()
		var user string
		select {
		case u, ok := <-ready:
			if !ok {
				t.Fatal("the child tool ended before its step started")
			}
			user = u
		case <-time.After(time.Minute):
			t.Fatal("the child tool didn't start its step")
		}
		cmd.Process.Signal(syscall.SIGKILL)
		cmd.Wait()

		left := lb.finish(t, outcome{statePt: dir + "/state.json", auditPt: dir + "/audit.jsonl"}, "")
		ids := left.leases()
		if len(ids) != 1 || !strings.Contains(left.state, ids[0]) {
			t.Fatalf("what the killed run left: leases %v, state %s", ids, left.state)
		}
		if r := lb.Roles(t); len(r) != 1 || r[0] != user {
			t.Fatalf("the role should be live: %v (user %q)", r, user)
		}
		o := lb.run(t, dir, engine.Env{}, &useStep{lb: lb, name: "next"})
		if o.err != nil {
			t.Fatalf("%v\n%s", o.err, o.out)
		}
		if !strings.Contains(o.out, "(lease "+ids[0]+"), left by an earlier run") || strings.Contains(o.state, ids[0]) {
			t.Errorf("the next run didn't revoke it:\n%s\nstate %s", o.out, o.state)
		}
		if !lb.LeaseGone(ids[0]) {
			t.Error("Vault still knows the lease")
		}
		noRoles(t)
	})

	t.Run("Vault's errors are in plain words", func(t *testing.T) {
		root := vaulttest.RootToken
		lb.Srv.Run(t, root, `path "database/creds/other" { capabilities = ["read"] }`, "policy", "write", "other-only", "-")
		other := strings.TrimSpace(lb.Srv.Run(t, root, "", "token", "create", "-policy=other-only", "-field=token"))
		for _, tc := range []struct{ name, token, ref, want string }{
			{"no such role", root, "database/creds/nope", "Vault has no credentials at database/creds/nope"},
			{"a path the token can't read", other, credPath, "Vault denied access"},
			{"no login", "", credPath, "you may not be logged in"},
			{"a login Vault doesn't accept", "hvs.not-a-token", credPath, "Vault doesn't accept your login"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				lb.Login(t, tc.token)
				step := &useStep{lb: lb, name: "connect", ref: tc.ref}
				o := lb.runWith(t, t.TempDir(), engine.Env{}, nil, step)
				if o.err == nil || !strings.Contains(o.err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q\n%s", o.err, tc.want, o.out)
				}
				if strings.Contains(o.rawLog, "credential-made") {
					t.Errorf("a credential is on record for a request that failed:\n%s", o.rawLog)
				}
			})
		}
		lb.Login(t, root)
		noRoles(t)
	})

	t.Run("a token that may read the credentials and not revoke them is told so before the step", func(t *testing.T) {
		root := vaulttest.RootToken
		lb.Srv.Run(t, root, `path "database/creds/app" { capabilities = ["read"] }`, "policy", "write", "create-only", "-")
		limited := strings.TrimSpace(lb.Srv.Run(t, root, "", "token", "create", "-policy=create-only", "-field=token"))
		lb.Login(t, limited)
		step := &useStep{lb: lb, name: "connect"}
		o := lb.run(t, t.TempDir(), engine.Env{}, step)
		if o.err != nil {
			t.Fatalf("%v\n%s", o.err, o.out)
		}
		ids := o.leases()
		warn := "warning: this token can't revoke the credential " + credPath
		policy := `path "sys/leases/revoke/` + credPath + `/*" { capabilities = ["update"] }`
		if i, j := strings.Index(o.out, warn), strings.Index(o.out, "revoked"); i < 0 || !strings.Contains(o.out, policy) || (j >= 0 && j < i) {
			t.Errorf("the output should warn up front:\n%s", o.out)
		}
		equal(t, "audit", o.kinds(), []string{"run:start", "credential-made", "applied", "credential-not-revoked", "run:end"})
		if e := o.audit[3].Error; !strings.Contains(e, "Vault denied the revoke") || !strings.Contains(e, policy) {
			t.Errorf("the not-revoked line: %+v", o.audit[3])
		}
		if len(ids) != 1 || !strings.Contains(o.state, ids[0]) {
			t.Errorf("the note of the live credential: %s", o.state)
		}
		// A person with the policy finishes it: the next run, as root, revokes.
		lb.Login(t, root)
		o2 := lb.run(t, o.dir, engine.Env{}, &useStep{lb: lb, name: "later"})
		if o2.err != nil || !strings.Contains(o2.out, "(lease "+ids[0]+"), left by an earlier run") {
			t.Errorf("%v\n%s", o2.err, o2.out)
		}
		noRoles(t)
		noValue(t, o, step)
	})
}

// TestLeaseChild is a tool for TestShortLivedCredentialsAgainstTheDatabaseEngine
// to kill: its step makes a credential, says which role it is, and waits.
func TestLeaseChild(t *testing.T) {
	dir := os.Getenv("ZOIDBERG_LEASE_CHILD")
	if dir == "" {
		t.Skip("a tool for another test to run")
	}
	testchild.ExitWithParent()
	var port int
	fmt.Sscan(os.Getenv("ZOIDBERG_LEASE_PORT"), &port)
	lb := &lab{Lab: &leasetest.Lab{Port: port}, l: &secret.Local{}}
	step := &useStep{lb: lb, name: "wait"}
	step.do = func(context.Context, *sqlexec.DB) error {
		fmt.Println("ready " + step.user)
		time.Sleep(time.Minute)
		return nil
	}
	r := &engine.Runner{Steps: []engine.Step{step}, Options: engine.Options{StatePath: dir + "/state.json", AuditPath: dir + "/audit.jsonl", RevokeCredential: lb.l.RevokeLease}}
	r.Run(t.Context(), &engine.Env{Out: os.Stderr, Prompt: os.Stderr})
}

// engineStep resolves the fields of one credential and records them.
type engineStep struct {
	l      *secret.Local
	ref    string
	fields []string
	got    map[string]string
}

func (s *engineStep) Name() string { return "use" }
func (s *engineStep) Check(context.Context, *engine.Env) (bool, error) {
	return false, nil
}
func (s *engineStep) Apply(ctx context.Context, _ *engine.Env) error {
	s.got = map[string]string{}
	for _, f := range s.fields {
		v, err := s.l.Resolve(ctx, "vault-lease:"+s.ref+"#"+f)
		if err != nil {
			return err
		}
		s.got[f] = v
	}
	return nil
}

// TestOtherEnginesThatMakeLeases runs engines whose credentials endpoint takes
// only writes, the SSH one-time-password engine and PKI with leases, against
// a real Vault: the code reads first, is told that isn't allowed, and writes.
func TestOtherEnginesThatMakeLeases(t *testing.T) {
	srv := vaulttest.Start(t)
	root := vaulttest.RootToken
	srv.Run(t, root, "", "secrets", "enable", "ssh")
	srv.Run(t, root, "", "write", "ssh/roles/otp", "key_type=otp", "default_user=deploy", "cidr_list=127.0.0.0/8")
	srv.Run(t, root, "", "secrets", "enable", "pki")
	srv.Run(t, root, "", "write", "pki/root/generate/internal", "common_name=example.com", "ttl=8760h")
	srv.Run(t, root, "", "write", "pki/roles/web", "allowed_domains=example.com", "allow_subdomains=true", "generate_lease=true", "max_ttl=72h")
	lb := &lab{Lab: &leasetest.Lab{Srv: srv}, l: &secret.Local{}}
	lb.Login(t, root)
	gone := func(id string) bool { return lb.LeaseGone(id) }

	for _, tc := range []struct {
		name, ref string
		fields    []string
		check     func(t *testing.T, got map[string]string)
	}{
		{"SSH one-time passwords", "ssh/creds/otp?ip=127.0.0.1", []string{"username", "key", "ip"}, func(t *testing.T, got map[string]string) {
			if got["username"] != "deploy" || len(got["key"]) < 8 || got["ip"] != "127.0.0.1" {
				t.Errorf("fields %v", got)
			}
		}},
		{"PKI certificates with leases", "pki/issue/web?common_name=a.example.com&ttl=1h", []string{"certificate", "private_key"}, func(t *testing.T, got map[string]string) {
			if !strings.HasPrefix(got["certificate"], "-----BEGIN CERTIFICATE-----") || !strings.Contains(got["private_key"], "PRIVATE KEY") {
				t.Errorf("fields lack a certificate and key: %.40q", got)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := &engineStep{l: lb.l, ref: tc.ref, fields: tc.fields}
			o := lb.run(t, t.TempDir(), engine.Env{}, step)
			if o.err != nil {
				t.Fatalf("%v\n%s", o.err, o.out)
			}
			tc.check(t, step.got)
			equal(t, "audit", o.kinds(), []string{"run:start", "credential-made", "applied", "credential-revoked", "run:end"})
			ids := o.leases()
			if len(ids) != 1 || !gone(ids[0]) {
				t.Errorf("leases %v: Vault still knows one", ids)
			}
			for what, text := range map[string]string{"output": o.out, "audit log": o.rawLog, "state": o.state} {
				for f, v := range step.got {
					if f != "username" && f != "ip" && strings.Contains(text, v) {
						t.Errorf("the %s of %s is in the %s", f, tc.name, what)
					}
				}
			}
		})
	}

	// Only the credentials endpoint of an SSH or PKI mount is written to: a
	// reference that names another path of the mount must not change the engine.
	t.Run("an admin endpoint of a PKI mount named by mistake changes nothing", func(t *testing.T) {
		srv.Run(t, root, "", "secrets", "enable", "-path=pki2", "pki") // no issuer
		issuers := func() string {
			cmd := exec.Command(srv.Bin, "list", "pki2/issuers")
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, srv.Env(root)...)
			out, _ := cmd.CombinedOutput()
			return string(out)
		}
		if !strings.Contains(issuers(), "No value found") {
			t.Fatalf("the mount should start with no issuer: %s", issuers())
		}
		for _, ref := range []string{"pki2/root/generate/internal?common_name=oops.example", "pki2/tidy?tidy_cert_store=true"} {
			step := &engineStep{l: lb.l, ref: ref, fields: []string{"certificate"}}
			o := lb.run(t, t.TempDir(), engine.Env{}, step)
			if o.err == nil || !strings.Contains(o.err.Error(), "isn't a credentials path") || !strings.Contains(o.err.Error(), "pki2/issue/<role>") {
				t.Errorf("%s: err = %v", ref, o.err)
			}
		}
		if !strings.Contains(issuers(), "No value found") {
			t.Errorf("a root CA was made in Vault by a mistaken reference:\n%s", issuers())
		}
	})

	// A vault-lease: reference that names a stored secret by mistake, with a
	// token that may write the path and not read it, must not write to it.
	t.Run("a KV secret named by mistake is left as it was", func(t *testing.T) {
		srv.Run(t, root, "", "secrets", "enable", "-path=legacy", "-version=1", "kv")
		srv.Run(t, root, "", "kv", "put", "legacy/app/db", "password=the-real-one", "user=app")
		srv.Run(t, root, "", "kv", "put", "secret/kvtwo", "password=keep-this-too")
		srv.Run(t, root, `path "legacy/app/*" { capabilities = ["create","update"] }
path "secret/data/kvtwo" { capabilities = ["create","update"] }
path "secret/metadata/kvtwo" { capabilities = ["create","update"] }`, "policy", "write", "kv-writer", "-")
		writer := strings.TrimSpace(srv.Run(t, root, "", "token", "create", "-policy=kv-writer", "-field=token"))
		defer lb.Login(t, root)
		for _, tc := range []struct{ ref, still string }{
			{"legacy/app/db?ttl=10m", "legacy/app/db"},
			{"secret/kvtwo?ttl=10m", "secret/kvtwo"},
		} {
			lb.Login(t, writer)
			step := &engineStep{l: lb.l, ref: tc.ref, fields: []string{"password"}}
			o := lb.run(t, t.TempDir(), engine.Env{}, step)
			if o.err == nil || !strings.Contains(o.err.Error(), "Vault") {
				t.Errorf("%s: the run should fail in plain words: %v\n%s", tc.ref, o.err, o.out)
			}
			lb.Login(t, root)
			got := srv.Run(t, root, "", "kv", "get", "-format=json", tc.still)
			if !strings.Contains(got, "the-real-one") && !strings.Contains(got, "keep-this-too") || strings.Contains(got, `"ttl"`) {
				t.Errorf("%s was changed:\n%s", tc.still, got)
			}
			if strings.Contains(got, `"password"`) == false {
				t.Errorf("%s lost its password:\n%s", tc.still, got)
			}
		}
	})

	// A write-style path needs update on it, and revoking needs update on the lease path.
	t.Run("a token that can make the credential and not revoke it", func(t *testing.T) {
		lb.Srv.Run(t, root, `path "ssh/creds/otp" { capabilities = ["update"] }`, "policy", "write", "otp-only", "-")
		limited := strings.TrimSpace(lb.Srv.Run(t, root, "", "token", "create", "-policy=otp-only", "-field=token"))
		lb.Login(t, limited)
		defer lb.Login(t, root)
		step := &engineStep{l: lb.l, ref: "ssh/creds/otp?ip=127.0.0.1", fields: []string{"key"}}
		o := lb.run(t, t.TempDir(), engine.Env{}, step)
		if o.err != nil {
			t.Fatalf("%v\n%s", o.err, o.out)
		}
		if !strings.Contains(o.out, "warning: this token can't revoke the credential ssh/creds/otp") || !strings.Contains(o.out, `path "sys/leases/revoke/ssh/creds/otp/*" { capabilities = ["update"] }`) {
			t.Errorf("no warning before the step:\n%s", o.out)
		}
		equal(t, "audit", o.kinds(), []string{"run:start", "credential-made", "applied", "credential-not-revoked", "run:end"})
	})
}
