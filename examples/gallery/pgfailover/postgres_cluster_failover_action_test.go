package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

const password = "pg-failover-0123456789abcdef"

// pg is the cluster as the test's fakes see it: the candidate, the old
// primary and the application server. It keeps the state the real ones would,
// so a step that does nothing, or a check that says done too soon, shows as a
// cluster in the wrong state.
type pg struct {
	mu sync.Mutex
	// The candidate.
	recovery   bool // it is a standby
	caughtUp   bool // it has replayed everything it received
	lagOK      bool // it replayed a transaction recently
	promoteNop bool // pg_promote returns without promoting
	promotions int
	// The application server: the environment file, and the restarts.
	env      string
	failEdit int // make this many edits fail
	edits    int
	restarts int
	// failRestart makes this many restarts fail.
	failRestart int
	// A client session with the app's name is on the candidate when the app
	// reads the candidate's address from its file, has been restarted since, and
	// the candidate takes writes.
	appRestartedOnNew bool
	// The old primary.
	oldLoad, oldActive string
	oldListening       bool
	ssMissing          bool // ss is not installed at the old primary
	oldReachable       bool

	dsns    []string
	execs   []string
	sshLogs map[string][]string
}

const (
	oldHostName = "pg-1.example.invalid"
	appHostName = "app.example.invalid"
	candidate   = "pg-2.example.invalid"
)

func newPG() *pg {
	return &pg{
		recovery: true, caughtUp: true, lagOK: true,
		env:     "LOG_LEVEL=info\nDATABASE_HOST=pg-1.example.invalid:5432\n",
		oldLoad: "loaded", oldActive: "active", oldListening: true, oldReachable: true,
		sshLogs: map[string][]string{},
	}
}

// sessions says whether the application holds a session on the candidate.
func (p *pg) sessions() bool {
	return p.appRestartedOnNew && !p.recovery && strings.Contains(p.env, "DATABASE_HOST="+candidate+"\n")
}

func (p *pg) query(c sqlstep.Call) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !c.Exists {
		if c.SQL != "SELECT pg_promote(true, 60)" {
			return false, errors.New("unexpected statement: " + c.SQL)
		}
		p.promotions++
		p.execs = append(p.execs, "promote")
		if !p.promoteNop {
			p.recovery = false
		}
		return false, nil
	}
	switch c.SQL {
	case qPromoted:
		return !p.recovery, nil
	case qStandby:
		return p.recovery, nil
	case qCaughtUp:
		return p.recovery && p.caughtUp && p.lagOK, nil
	case qSession:
		return c.Args[0] == "shop" && p.sessions(), nil
	}
	return false, errors.New("unexpected query: " + c.SQL)
}

func (p *pg) ssh(host string) func(string) ([]byte, []byte, error) {
	return func(command string) ([]byte, []byte, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.sshLogs[host] = append(p.sshLogs[host], command)
		exit1 := func() ([]byte, []byte, error) { return nil, nil, &sshexec.ExitError{Command: command, Code: 1} }
		switch {
		case strings.HasPrefix(command, "'true'"): // a command that does nothing, as the real one would
			return nil, nil, nil
		case host == oldHostName && !p.oldReachable:
			return nil, nil, errors.New("dial tcp: i/o timeout")
		case host == oldHostName && strings.HasPrefix(command, "'systemctl' 'show'"):
			return []byte("LoadState=" + p.oldLoad + "\nActiveState=" + p.oldActive + "\n"), nil, nil
		case host == oldHostName && strings.HasPrefix(command, "'ss'"):
			if p.ssMissing {
				return nil, []byte("ss: command not found"), &sshexec.ExitError{Command: command, Code: 127}
			}
			if p.oldListening {
				return []byte("LISTEN 0 244 0.0.0.0:5432 0.0.0.0:*\n"), nil, nil
			}
			return nil, nil, nil
		case host == appHostName && strings.Contains(command, "'grep' '-qxF'"):
			if strings.Contains(p.env, "\nDATABASE_HOST="+candidate+"\n") || strings.HasPrefix(p.env, "DATABASE_HOST="+candidate+"\n") {
				return nil, nil, nil
			}
			return exit1()
		case host == appHostName && strings.Contains(command, "mktemp"):
			if p.failEdit > 0 {
				p.failEdit--
				return nil, nil, &sshexec.ExitError{Command: command, Code: 1}
			}
			if !strings.Contains(p.env, "DATABASE_HOST=") {
				return nil, []byte("DATABASE_HOST is not in the file"), &sshexec.ExitError{Command: command, Code: 1}
			}
			var lines []string
			for _, l := range strings.Split(strings.TrimSuffix(p.env, "\n"), "\n") {
				if strings.HasPrefix(l, "DATABASE_HOST=") {
					l = "DATABASE_HOST=" + candidate
				}
				lines = append(lines, l)
			}
			p.env = strings.Join(lines, "\n") + "\n"
			p.edits++
			p.execs = append(p.execs, "edit")
			return nil, nil, nil
		case host == appHostName && strings.Contains(command, "'restart' 'shop'"):
			p.execs = append(p.execs, "restart")
			if p.failRestart > 0 {
				p.failRestart--
				return exit1()
			}
			p.restarts++
			p.appRestartedOnNew = true
			return nil, nil, nil
		}
		return nil, []byte("unexpected command: " + command), &sshexec.ExitError{Command: command, Code: 127}
	}
}

// failover is the action run against p, with the real steps, a fake candidate
// and fake hosts.
func failover(t *testing.T, p *pg) *processtest.Tool {
	t.Helper()
	oldO, oldP, oldS := openDB, pgSecrets, sshHost
	t.Cleanup(func() { openDB, pgSecrets, sshHost = oldO, oldP, oldS })
	openDB = func(dsn string) (sqlexec.Executor, error) {
		p.mu.Lock()
		p.dsns = append(p.dsns, dsn)
		p.mu.Unlock()
		return &sqlstep.Fake{Func: p.query}, nil
	}
	pgSecrets = secret.Fake{"env:PG_FAILOVER_PASSWORD": password}
	sshHost = func(host, user string) sshexec.Executor { return &sshexec.Fake{Func: p.ssh(host)} }
	return processtest.New(t, postgresClusterFailover()).Answer("confirm-failover", true).Answer("fence-old-primary", true).Answer("rebuild-old-primary", true)
}

var values = cli.Values{
	"old-primary": oldHostName, "candidate": candidate, "password": "env:PG_FAILOVER_PASSWORD",
	"app-host": appHostName, "app-unit": "shop", "env-file": "/etc/shop/shop.env", "app-name": "shop",
}

func with(v cli.Values, k, x string) cli.Values {
	out := cli.Values{}
	for a, b := range v {
		out[a] = b
	}
	out[k] = x
	return out
}

func TestFailoverRunsEveryStepInOrder(t *testing.T) {
	p := newPG()
	res := failover(t, p).Run(values)
	res.AssertOK()
	res.AssertSteps("check-candidate skipped", "confirm-failover confirmed", "fence-old-primary confirmed", "promote-candidate applied",
		"repoint-app applied", "restart-app applied", "rebuild-old-primary confirmed")
	if p.promotions != 1 || p.recovery || p.edits != 1 || p.restarts != 1 || !p.sessions() {
		t.Errorf("cluster after the run: %+v", p)
	}
	if !strings.Contains(p.env, "LOG_LEVEL=info\n") || !strings.HasSuffix(p.env, "DATABASE_HOST="+candidate+"\n") {
		t.Errorf("the environment file is %q", p.env)
	}
	// The connection goes to the candidate parameter, with the password from the
	// reference, and the password is in no output.
	// The application's host variable gets the host, never host:port.
	if strings.Contains(p.env, ":5432") {
		t.Errorf("the environment file has a port in it: %q", p.env)
	}
	if len(p.dsns) != 1 || !strings.HasPrefix(p.dsns[0], "postgres://failover:"+password+"@pg-2.example.invalid:5432/postgres?sslmode=verify-full") {
		t.Errorf("the connection string was %v", p.dsns)
	}
	if strings.Contains(res.Stdout+res.Stderr, password) {
		t.Error("the run's output holds the password")
	}
}

// A finished failover is not done again: nothing is promoted, edited or
// restarted, and a person is asked at the fence and at the rebuild only.
func TestFailoverARerunAfterAFinishedFailoverChangesNothing(t *testing.T) {
	p := newPG()
	tool := failover(t, p)
	tool.Run(values).AssertOK()
	p.oldActive, p.oldListening = "active", true // the old primary was rebuilt as a standby
	p.execs = nil
	res := tool.Run(values)
	res.AssertOK()
	// The fence can't see the old primary stopped, so a person is asked: the
	// candidate being the primary says nothing about the old one.
	res.AssertSteps("check-candidate skipped", "confirm-failover confirmed", "fence-old-primary confirmed", "promote-candidate skipped",
		"repoint-app skipped", "restart-app skipped", "rebuild-old-primary confirmed")
	if len(p.execs) != 0 {
		t.Errorf("a second run did %v", p.execs)
	}
}

// The old primary is fenced before the promotion, and a person who doesn't
// confirm the fence promotes nothing.
func TestFailoverFencesBeforePromotingAndAnUnconfirmedFenceStopsTheRun(t *testing.T) {
	p := newPG()
	res := failover(t, p).Answer("fence-old-primary", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if p.promotions != 0 || !p.recovery || p.edits != 0 {
		t.Errorf("an unconfirmed fence still changed things: %+v", p)
	}
	// An old primary already down needs no question, and the promotion follows.
	p = newPG()
	p.oldActive, p.oldListening = "inactive", false
	res = failover(t, p).Answer("fence-old-primary", false).Run(values)
	res.AssertOK()
	res.AssertSteps("check-candidate skipped", "confirm-failover confirmed", "fence-old-primary skipped", "promote-candidate applied",
		"repoint-app applied", "restart-app applied", "rebuild-old-primary confirmed")
}

// The fence's Done is true only for a unit that exists and is stopped with its
// port closed: a typo in the unit name, a host that can't be reached and a
// listener left on the port are all "not done", so a person is asked.
func TestFailoverFenceDone(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*pg)
		want bool
	}{
		"inactive":               {func(p *pg) { p.oldActive, p.oldListening = "inactive", false }, true},
		"failed":                 {func(p *pg) { p.oldActive, p.oldListening = "failed", false }, true},
		"active":                 {func(p *pg) {}, false},
		"activating":             {func(p *pg) { p.oldActive, p.oldListening = "activating", false }, false},
		"deactivating":           {func(p *pg) { p.oldActive, p.oldListening = "deactivating", false }, false},
		"unit not found":         {func(p *pg) { p.oldLoad, p.oldActive, p.oldListening = "not-found", "inactive", false }, false},
		"unit masked":            {func(p *pg) { p.oldLoad, p.oldActive, p.oldListening = "masked", "inactive", false }, false},
		"stopped, still listens": {func(p *pg) { p.oldActive = "inactive" }, false},
		"ss is not installed":    {func(p *pg) { p.oldActive, p.oldListening, p.ssMissing = "inactive", false, true }, false},
		"host can't be reached":  {func(p *pg) { p.oldReachable = false }, false},
		// Something else promoted the candidate: that says nothing about the old
		// primary, which may still take writes.
		"promoted by something else, old primary up":   {func(p *pg) { p.recovery = false }, false},
		"promoted by something else, host unreachable": {func(p *pg) { p.recovery, p.oldReachable = false, false }, false},
		"promoted, old primary stopped":                {func(p *pg) { p.recovery, p.oldActive, p.oldListening = false, "inactive", false }, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPG()
			c.edit(p)
			failover(t, p)
			steps, err := postgresClusterFailover().Build(fill(values))
			if err != nil {
				t.Fatal(err)
			}
			var fence *engine.Manual
			for _, s := range steps {
				if m, ok := s.(*engine.Manual); ok && m.Name() == "fence-old-primary" {
					fence = m
				}
			}
			if fence == nil || fence.Done == nil {
				t.Fatal("no fence step with a Done")
			}
			got, err := fence.Done(context.Background(), nil)
			if err != nil || got != c.want {
				t.Errorf("Done = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

// fill gives the parameters the defaults the runner would.
func fill(v cli.Values) cli.Values {
	out := cli.Values{}
	for _, p := range postgresClusterFailover().Params {
		if p.Default != "" {
			out[p.Name] = p.Default
		}
	}
	for k, x := range v {
		out[k] = x
	}
	return out
}

// A candidate that has not caught up, or is not a standby of anything, is
// refused before the question and before any change.
func TestFailoverRefusesACandidateThatHasNotCaughtUp(t *testing.T) {
	for name, edit := range map[string]func(*pg){
		"received WAL it has not replayed": func(p *pg) { p.caughtUp = false },
		"no recent transaction replayed":   func(p *pg) { p.lagOK = false },
	} {
		t.Run(name, func(t *testing.T) {
			p := newPG()
			edit(p)
			res := failover(t, p).Run(values)
			res.AssertFailed("check-candidate", "has caught up")
			if p.promotions != 0 || p.edits != 0 || p.restarts != 0 || len(p.sshLogs[oldHostName]) != 0 {
				t.Errorf("a refused run did %v", p.execs)
			}
		})
	}
}

// pg_promote that returns without promoting fails the run before the app is
// touched: the answer is read from the server.
func TestFailoverAPromotionThatDidNotTakeFails(t *testing.T) {
	p := newPG()
	p.oldActive, p.oldListening = "inactive", false
	p.promoteNop = true
	res := failover(t, p).Run(values)
	res.AssertFailed("promote-candidate", "still in recovery")
	if p.edits != 0 || p.restarts != 0 {
		t.Errorf("the app was touched after a failed promotion: %v", p.execs)
	}
}

// A failure after the promotion is finished by --resume or by a rerun without
// promoting again.
func TestFailoverAFailureAfterThePromotionIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, failure := range []string{"edit", "restart"} {
		for _, again := range []string{"resume", "rerun"} {
			t.Run(failure+"/"+again, func(t *testing.T) {
				p := newPG()
				p.oldActive, p.oldListening = "inactive", false
				failed := "repoint-app"
				if failure == "edit" {
					p.failEdit = 1
				} else {
					p.failRestart, failed = 1, "restart-app"
				}
				tool := failover(t, p)
				tool.Run(values).AssertFailed(failed, "exit status 1")
				if p.promotions != 1 {
					t.Fatalf("promotions before the failure: %d", p.promotions)
				}
				if again == "resume" {
					tool.Resume(values).AssertOK()
				} else {
					tool.Run(values).AssertOK()
				}
				if p.promotions != 1 || p.edits != 1 || p.restarts != 1 || !p.sessions() {
					t.Errorf("after finishing: %+v", p)
				}
			})
		}
	}
}

// An environment file without the variable is left as it was, and the run fails.
func TestFailoverAFileWithoutTheVariableIsLeftAlone(t *testing.T) {
	p := newPG()
	p.oldActive, p.oldListening = "inactive", false
	p.env = "LOG_LEVEL=info\n"
	res := failover(t, p).Run(values)
	res.AssertFailed("repoint-app", "exit status 1")
	if p.env != "LOG_LEVEL=info\n" || p.restarts != 0 {
		t.Errorf("env %q, restarts %d", p.env, p.restarts)
	}
}

// The app counts as connected only through a session with its own name on the
// candidate: another name is not it.
func TestFailoverTheRestartCheckLooksForTheAppsName(t *testing.T) {
	p := newPG()
	p.oldActive, p.oldListening = "inactive", false
	res := failover(t, p).Run(with(values, "app-name", "billing"))
	res.AssertOK()
	if p.restarts != 1 {
		t.Errorf("restarts %d", p.restarts)
	}
	// The simulator only has a session called shop, so the check for billing
	// never passes: the step applied, and a rerun would restart again.
	res = failover(t, p).Run(with(values, "app-name", "billing"))
	res.AssertSteps("check-candidate skipped", "confirm-failover confirmed", "fence-old-primary skipped", "promote-candidate skipped",
		"repoint-app skipped", "restart-app applied", "rebuild-old-primary confirmed")
}

// The promotion's own apply refuses a server that is not a standby, whatever
// the checks before it said: it is the last thing between a mistake and a
// pg_promote.
func TestFailoverThePromotionRefusesAServerThatIsNotAStandby(t *testing.T) {
	p := newPG()
	p.recovery = false
	failover(t, p)
	steps, err := postgresClusterFailover().Build(fill(values))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		if s.Name() != "promote-candidate" {
			continue
		}
		err := s.Apply(context.Background(), nil)
		if err == nil || !strings.Contains(err.Error(), "not a standby") || p.promotions != 0 {
			t.Errorf("Apply = %v, promotions %d", err, p.promotions)
		}
		return
	}
	t.Fatal("no promote-candidate step")
}

// A candidate that something else promoted does not skip the fence: with the
// old primary still up, a person is asked, and an unconfirmed fence goes no
// further than the questions.
func TestFailoverACandidateAlreadyPromotedStillNeedsTheFence(t *testing.T) {
	p := newPG()
	p.recovery = false
	res := failover(t, p).Answer("fence-old-primary", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if p.edits != 0 || p.restarts != 0 {
		t.Errorf("the app was touched with the old primary not shown stopped: %v", p.execs)
	}
	p = newPG()
	p.recovery = false
	res = failover(t, p).Run(values)
	res.AssertOK()
	res.AssertSteps("check-candidate skipped", "confirm-failover confirmed", "fence-old-primary confirmed", "promote-candidate skipped",
		"repoint-app applied", "restart-app applied", "rebuild-old-primary confirmed")
}

// The same server as old primary and candidate is refused before the question,
// with or without a port on the ssh address.
func TestFailoverRefusesTheSameServerTwice(t *testing.T) {
	for _, old := range []string{candidate, candidate + ":2222"} {
		p := newPG()
		res := failover(t, p).Run(with(values, "old-primary", old))
		res.AssertFailed("check-candidate", "both "+candidate)
		if len(p.dsns) != 0 || p.promotions != 0 {
			t.Errorf("a refused run did %v", p.execs)
		}
	}
}

// When the primary is down the last replay is as old as the outage: the refusal
// says what to do about it.
func TestFailoverTheLagRefusalNamesMaxLag(t *testing.T) {
	p := newPG()
	p.lagOK = false
	failover(t, p).Run(values).AssertFailed("check-candidate", "--max-lag")
}

// A candidate on another port: the connection uses it, and the application's
// host variable still gets the host alone.
func TestFailoverCandidatePortIsForTheConnectionOnly(t *testing.T) {
	p := newPG()
	p.oldActive, p.oldListening = "inactive", false
	failover(t, p).Run(with(values, "candidate-port", "55432")).AssertOK()
	if len(p.dsns) != 1 || !strings.Contains(p.dsns[0], "@pg-2.example.invalid:55432/postgres") {
		t.Errorf("the connection string was %v", p.dsns)
	}
	if strings.Contains(p.env, "55432") || !strings.HasSuffix(p.env, "DATABASE_HOST="+candidate+"\n") {
		t.Errorf("the environment file is %q", p.env)
	}
}

func TestFailoverADeclinedGateChangesNothing(t *testing.T) {
	p := newPG()
	res := failover(t, p).Answer("confirm-failover", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if p.promotions != 0 || len(p.sshLogs) != 0 {
		t.Errorf("a declined gate did %v %v", p.execs, p.sshLogs)
	}
}

func TestFailoverCommandsSayWhatTheyShould(t *testing.T) {
	p := newPG()
	p.oldActive, p.oldListening = "inactive", false
	v := with(with(values, "old-unit", "postgresql@16-main"), "old-port", "5433")
	failover(t, p).Run(v).AssertOK()
	old := strings.Join(p.sshLogs[oldHostName], "\n")
	for _, want := range []string{"'systemctl' 'show' '-p' 'LoadState' '-p' 'ActiveState' 'postgresql@16-main'", "'ss' '-H' '-ltn' 'sport' '=' ':5433'"} {
		if !strings.Contains(old, want) {
			t.Errorf("the old primary was not asked %q:\n%s", want, old)
		}
	}
	app := strings.Join(p.sshLogs[appHostName], "\n")
	for _, want := range []string{"'sudo' '-n' 'grep' '-qxF' 'DATABASE_HOST=" + candidate + "' '/etc/shop/shop.env'", "mktemp", "'sudo' '-n' 'systemctl' 'restart' 'shop'"} {
		if !strings.Contains(app, want) {
			t.Errorf("the app server was not asked %q:\n%s", want, app)
		}
	}
}

// Every value that reaches a command, a connection string or a statement is
// refused when it doesn't belong.
func TestFailoverRefusesValuesThatCouldBecomeCommands(t *testing.T) {
	for field, bad := range map[string][]string{
		"old-primary":    {"pg;reboot", "$(id)", "-oProxyCommand=x", "a b"},
		"old-unit":       {"postgresql; id", "$(id)", "-x", "a b", "../x"},
		"old-port":       {"0", "65536", "x", "5432; id"},
		"candidate":      {"pg-2;id", "$(id)", "a:b:c", "pg-2:5432", "pg-2/postgres", "pg-2?sslmode=disable", "user@pg-2"},
		"candidate-port": {"0", "65536", "x", "5432; id"},
		"pg-user":        {"a b", "x;id", "x'y", "x@y"},
		"password":       {password, "plain", "env:"},
		"database":       {"a b", "x/y", "x?y", "x;id"},
		"sslmode":        {"disable", "prefer", "allow", "verify-full&x=1"},
		"max-lag":        {"0", "3601", "x", "30; id"},
		"app-host":       {"a;b", "$(id)", "-x"},
		"app-unit":       {"shop; id", "$(id)", "a b"},
		"env-file":       {"relative.env", "/etc/../shadow", "/etc/shop/", "/etc/a b", "/etc/x;id"},
		"env-var":        {"lower", "A B", "A;B", "A|B", "1A"},
		"app-name":       {"a b", "x;id", "x'y", ""},
		"user":           {"root; id", "Deploy", "$(id)"},
	} {
		for _, v := range bad {
			if v == "" {
				continue // empty means unset in processtest
			}
			p := newPG()
			if res := failover(t, p).Run(with(values, field, v)); res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(p.dsns) != 0 || len(p.sshLogs) != 0 || len(p.execs) != 0 {
				t.Errorf("%s %q ran something", field, v)
			}
		}
	}
}
