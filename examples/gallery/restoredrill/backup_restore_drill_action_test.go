package main

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/sqlexec"
	"github.com/TheLoomLabs/zoidberg/sqlstep"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

const dbPassword = "drill-0123456789abcdef"

// dump is a backup file on the scratch server: how old it is and what it holds.
type dump struct {
	ageMinutes int
	rows       int
	newestHrs  int // the age of the newest row in the table, in hours
}

// world is the scratch server (its PostgreSQL and its disk) as the test's
// fakes see it. It keeps the state the real one would, so a step that does
// nothing, or a check that says done too soon, shows as a server in the wrong
// state.
type world struct {
	mu          sync.Mutex
	cluster     string
	dumps       map[string]dump   // path -> the file
	databases   map[string]string // name -> its comment ("" for none)
	restored    map[string]dump   // database -> what was restored into it
	owner       map[string]string // database -> the role that owns what was restored
	reports     map[string]string // report path -> the dump it names
	failRestore int
	failDrop    int
	// onCreate runs when a database is created: a new dump lands between the
	// check and the restore.
	onCreate   func(w *world)
	serverDown bool
	log        []string
	statements []string
	commands   []string
	touched    []string // every database a statement named
	verifySQL  string   // the last query run inside the scratch database
}

func newWorld() *world {
	return &world{
		cluster:   "restore-drill",
		dumps:     map[string]dump{"/var/backups/postgresql/db-1.dump": {ageMinutes: 3000, rows: 5, newestHrs: 70}, "/var/backups/postgresql/db-2.dump": {ageMinutes: 300, rows: 5000, newestHrs: 6}},
		databases: map[string]string{"postgres": "", "template1": ""},
		restored:  map[string]dump{},
		owner:     map[string]string{},
		reports:   map[string]string{},
	}
}

func (w *world) did(what string) { w.log = append(w.log, what) }

func (w *world) count(prefix string) int {
	n := 0
	for _, l := range w.log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

var (
	createRE = regexp.MustCompile(`^CREATE DATABASE "([^"]+)"$`)
	dropRE   = regexp.MustCompile(`^DROP DATABASE "([^"]+)" WITH \(FORCE\)$`)
)

// admin answers the connection to the postgres database, which makes and
// drops the scratch database.
func (w *world) admin(c sqlstep.Call) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !c.Exists {
		w.statements = append(w.statements, c.SQL)
		if m := createRE.FindStringSubmatch(c.SQL); m != nil {
			w.touched = append(w.touched, m[1])
			if _, ok := w.databases[m[1]]; ok {
				return false, errors.New("database already exists")
			}
			w.databases[m[1]] = ""
			w.did("create " + m[1])
			if w.onCreate != nil {
				w.onCreate(w)
			}
			return false, nil
		}
		if m := dropRE.FindStringSubmatch(c.SQL); m != nil {
			w.touched = append(w.touched, m[1])
			if w.failDrop > 0 {
				w.failDrop--
				return false, errors.New("could not drop")
			}
			delete(w.databases, m[1])
			delete(w.restored, m[1])
			w.did("drop " + m[1])
			return false, nil
		}
		return false, errors.New("unexpected statement: " + c.SQL)
	}
	switch c.SQL {
	case qClusterName:
		return w.cluster == c.Args[0].(string), nil
	case qDBExists:
		_, ok := w.databases[c.Args[0].(string)]
		return ok, nil
	case qRestoredFrom:
		comment, ok := w.databases[c.Args[0].(string)]
		return ok && comment != "" && comment == c.Args[1].(string), nil
	}
	return false, errors.New("unexpected query: " + c.SQL)
}

// inside answers the connection to the scratch database.
func (w *world) inside(name string) func(sqlstep.Call) (bool, error) {
	return func(c sqlstep.Call) (bool, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.verifySQL = c.SQL
		d, ok := w.restored[name]
		if !ok {
			return false, errors.New(`relation "orders" does not exist`)
		}
		// What the server answers a user who doesn't own, and can't read, the
		// tables: db-user reads what it restored as itself.
		if w.owner[name] != "drill" {
			return false, errors.New(`permission denied for table orders (SQLSTATE 42501)`)
		}
		minRows, _ := c.Args[0].(int)
		hours, _ := c.Args[1].(int)
		return d.rows >= minRows && d.newestHrs < hours, nil
	}
}

func (w *world) connect(dsn string) (sqlexec.Executor, error) {
	if w.serverDown {
		return nil, errors.New("dial tcp: connection refused")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, err
	}
	if pw, _ := u.User.Password(); pw != dbPassword {
		return nil, errors.New("password authentication failed")
	}
	if db := strings.TrimPrefix(u.Path, "/"); db != "postgres" {
		return &sqlstep.Fake{Func: w.inside(db)}, nil
	}
	return &sqlstep.Fake{Func: w.admin}, nil
}

var (
	restoreArgsRE = regexp.MustCompile(`'sh' '([^']*)' '([^']*)' '([^']*)'$`)
	reportArgsRE  = regexp.MustCompile(`'sh' '([^']*)' '([^']*)' '([^']*)' '([^']*)' '([^']*)' '([^']*)' '([^']*)'$`)
	backupArgsRE  = regexp.MustCompile(`'sh' '([^']*)' '([^']*)'$`)
	listArgsRE    = regexp.MustCompile(`'sh' '([^']*)'$`)
)

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (w *world) ssh(command string) ([]byte, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.commands = append(w.commands, command)
	exit1 := func() ([]byte, []byte, error) { return nil, nil, &sshexec.ExitError{Command: command, Code: 1} }
	switch {
	case strings.HasPrefix(command, "'true'"): // a command that does nothing, as the real one would
		return nil, nil, nil
	case strings.HasPrefix(command, "'sudo' '-n' 'test' '-f' "):
		path := strings.Trim(strings.TrimPrefix(command, "'sudo' '-n' 'test' '-f' "), "'")
		if _, ok := w.reports[path]; ok {
			return nil, nil, nil
		}
		return exit1()
	case strings.Contains(command, "ls -1t"):
		m := listArgsRE.FindStringSubmatch(command)
		var list []string // newest first
		for len(list) < len(w.dumps) {
			next, best := "", -1
			for p, d := range w.dumps {
				if strings.HasPrefix(p, m[1]+"/") && !contains(list, p) && (best < 0 || d.ageMinutes < best) {
					next, best = p, d.ageMinutes
				}
			}
			if next == "" {
				break
			}
			list = append(list, next)
		}
		return []byte(strings.Join(list, "\n") + "\n"), nil, nil
	case strings.Contains(command, "-mmin"):
		m := backupArgsRE.FindStringSubmatch(command)
		limit, _ := strconv.Atoi(m[2])
		if d, ok := w.dumps[m[1]]; ok && d.ageMinutes <= limit {
			return nil, nil, nil
		}
		return nil, nil, &sshexec.ExitError{Command: command, Code: 1}
	case strings.Contains(command, "pg_restore"):
		m := restoreArgsRE.FindStringSubmatch(command)
		id, file, role := m[1], m[2], m[3]
		if !strings.Contains(command, `--role "$3"`) || !strings.Contains(command, "--no-privileges") {
			return nil, []byte("pg_restore ran as the superuser, without --role"), &sshexec.ExitError{Command: command, Code: 1}
		}
		if _, ok := w.databases[id]; !ok {
			return nil, []byte("database does not exist"), &sshexec.ExitError{Command: command, Code: 1}
		}
		if w.failRestore > 0 {
			w.failRestore--
			return nil, []byte("pg_restore: error"), &sshexec.ExitError{Command: command, Code: 1}
		}
		if _, done := w.restored[id]; done {
			return nil, []byte(`relation "orders" already exists`), &sshexec.ExitError{Command: command, Code: 1}
		}
		w.restored[id] = w.dumps[file]
		w.owner[id] = role
		w.databases[id] = file
		w.did("restore " + id + " " + file)
		return nil, nil, nil
	case strings.Contains(command, "mkdir -p"):
		m := reportArgsRE.FindStringSubmatch(command)
		w.reports[m[1]+"/"+m[2]+".txt"] = m[3]
		w.did("report " + m[2] + " " + m[3])
		return nil, nil, nil
	}
	return nil, []byte("unexpected command: " + command), &sshexec.ExitError{Command: command, Code: 127}
}

// drilling is the action run against w, with the real steps and fakes.
func drilling(t *testing.T, w *world) *processtest.Tool {
	t.Helper()
	oldO, oldS, oldSSH := openDB, secrets, sshHost
	t.Cleanup(func() { openDB, secrets, sshHost = oldO, oldS, oldSSH })
	openDB = w.connect
	secrets = secret.Fake{"env:PG_DRILL_PASSWORD": dbPassword}
	sshHost = func(string, string) sshexec.Executor { return &sshexec.Fake{Func: w.ssh} }
	return processtest.New(t, backupRestoreDrill()).Answer("confirm-drill", true)
}

var values = cli.Values{
	"scratch-host": "pg-scratch.example.invalid", "prod-host": "pg-prod.example.invalid", "db-password": "env:PG_DRILL_PASSWORD",
	"drill-id": "drill_20261130", "backup-dir": "/var/backups/postgresql", "table": "orders", "newest-column": "created_at",
	"report-dir": "/var/log/restore-drills", "min-rows": "1000",
}

func with(v cli.Values, k, x string) cli.Values {
	out := cli.Values{}
	for a, b := range v {
		out[a] = b
	}
	out[k] = x
	return out
}

const report = "/var/log/restore-drills/drill_20261130.txt"

func TestDrillRunsEveryStepInOrder(t *testing.T) {
	w := newWorld()
	res := drilling(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("check-target skipped", "check-backup skipped", "confirm-drill confirmed", "create-scratch-db applied", "restore-backup applied",
		"verify-restore skipped", "record-result applied", "drop-scratch-db applied")
	// The newest dump is the one restored and the one the report names; the
	// scratch database is gone, the report is not.
	newest := "/var/backups/postgresql/db-2.dump"
	if want := "create drill_20261130,restore drill_20261130 " + newest + ",report drill_20261130 " + newest + ",drop drill_20261130"; strings.Join(w.log, ",") != want {
		t.Errorf("changes were %v", w.log)
	}
	if _, ok := w.databases["drill_20261130"]; ok || w.reports[report] != newest {
		t.Errorf("databases %v, reports %v", w.databases, w.reports)
	}
	// Only a drill_ database is ever named by a statement.
	for _, name := range w.touched {
		if !strings.HasPrefix(name, "drill_") {
			t.Errorf("a statement named the database %q", name)
		}
	}
	// No password is on a command line or in what the run says.
	for _, c := range w.commands {
		if strings.Contains(c, dbPassword) {
			t.Errorf("a command holds the password: %s", c)
		}
	}
	if out := res.Stdout + res.Stderr; strings.Contains(out, dbPassword) {
		t.Error("the run's output holds the password")
	}
}

// A drill that is finished is not done again: the scratch database is gone, and
// that doesn't make anything restore twice.
func TestDrillARerunAfterAFinishedDrillChangesNothing(t *testing.T) {
	w := newWorld()
	tool := drilling(t, w)
	tool.Run(values).AssertOK()
	before := len(w.log)
	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("check-target skipped", "check-backup skipped", "confirm-drill confirmed", "create-scratch-db skipped", "restore-backup skipped",
		"verify-restore skipped", "record-result skipped", "drop-scratch-db skipped")
	if len(w.log) != before {
		t.Errorf("a second run did %v", w.log[before:])
	}
}

// It never touches what isn't the scratch server: the production host, a server
// that doesn't say it is scratch, and a name that isn't drill_.
func TestDrillRefusesAnythingThatIsNotTheScratchServer(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*world, cli.Values) cli.Values
		want string
	}{
		"the production host":                    {func(w *world, v cli.Values) cli.Values { return with(v, "scratch-host", "pg-prod.example.invalid") }, "production host"},
		"the production host in capitals":        {func(w *world, v cli.Values) cli.Values { return with(v, "scratch-host", "PG-PROD.example.invalid") }, "production host"},
		"a server that doesn't say it's scratch": {func(w *world, v cli.Values) cli.Values { w.cluster = "main"; return v }, "doesn't say it is the scratch server"},
		"a server with no cluster name":          {func(w *world, v cli.Values) cli.Values { w.cluster = ""; return v }, "doesn't say it is the scratch server"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			res := drilling(t, w).Run(c.edit(w, values))
			res.AssertFailed("check-target", c.want)
			if len(w.log) != 0 || len(w.statements) != 0 || len(w.commands) != 0 {
				t.Errorf("a refused run did %v %v %v", w.log, w.statements, w.commands)
			}
		})
	}
}

// No dump, or one that is too old, is refused before the question and before
// anything is made.
func TestDrillRefusesAMissingOrOldBackup(t *testing.T) {
	for name, edit := range map[string]func(*world){
		"no dump": func(w *world) { w.dumps = map[string]dump{} },
		"only old dumps": func(w *world) {
			w.dumps = map[string]dump{"/var/backups/postgresql/old.dump": {ageMinutes: 60 * 100, rows: 5000, newestHrs: 1}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			edit(w)
			res := drilling(t, w).Run(values)
			res.AssertFailed("check-backup", "")
			if len(w.log) != 0 {
				t.Errorf("a refused run did %v", w.log)
			}
		})
	}
}

// A newer dump that lands after the check is not the one restored: the drill
// restores, and reports, the file it chose.
func TestDrillRestoresTheDumpItChose(t *testing.T) {
	w := newWorld()
	w.onCreate = func(w *world) {
		w.dumps["/var/backups/postgresql/db-3.dump"] = dump{ageMinutes: 1, rows: 9999, newestHrs: 0}
	}
	res := drilling(t, w).Run(values)
	res.AssertOK()
	chosen := "/var/backups/postgresql/db-2.dump"
	if w.count("restore drill_20261130 "+chosen) != 1 || w.reports[report] != chosen {
		t.Errorf("changes were %v, reports %v", w.log, w.reports)
	}
}

// A restore whose data is too little or too old fails the run at the check, with
// the scratch database left to look at and no report written.
func TestDrillRefusesRestoredDataThatIsNotWhatABackupShouldHold(t *testing.T) {
	for name, d := range map[string]dump{
		"too few rows": {ageMinutes: 300, rows: 10, newestHrs: 6},
		"data too old": {ageMinutes: 300, rows: 5000, newestHrs: 100},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.dumps["/var/backups/postgresql/db-2.dump"] = d
			res := drilling(t, w).Run(values)
			res.AssertFailed("verify-restore", "not what a backup should hold")
			if _, ok := w.databases["drill_20261130"]; !ok || len(w.reports) != 0 || w.count("drop") != 0 {
				t.Errorf("databases %v, reports %v, changes %v", w.databases, w.reports, w.log)
			}
		})
	}
}

// A failure at a change is finished by --resume or by a rerun without making
// or restoring anything twice.
func TestDrillAFailureIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, failure := range []string{"restore", "drop"} {
		for _, again := range []string{"resume", "rerun"} {
			t.Run(failure+"/"+again, func(t *testing.T) {
				w := newWorld()
				failed := "restore-backup"
				if failure == "restore" {
					w.failRestore = 1
				} else {
					w.failDrop, failed = 1, "drop-scratch-db"
				}
				tool := drilling(t, w)
				tool.Run(values).AssertFailed(failed, "")
				if again == "resume" {
					tool.Resume(values).AssertOK()
				} else {
					tool.Run(values).AssertOK()
				}
				for _, what := range []string{"create", "restore", "report", "drop"} {
					if n := w.count(what); n != 1 {
						t.Errorf("%s happened %d times: %v", what, n, w.log)
					}
				}
			})
		}
	}
}

func TestDrillAServerThatIsDownFailsTheRun(t *testing.T) {
	w := newWorld()
	w.serverDown = true
	drilling(t, w).Run(values).AssertFailed("check-target", "connection refused")
	if len(w.commands) != 0 {
		t.Errorf("commands ran: %v", w.commands)
	}
}

func TestDrillADeclinedGateChangesNothing(t *testing.T) {
	w := newWorld()
	res := drilling(t, w).Answer("confirm-drill", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if len(w.log) != 0 {
		t.Errorf("a declined gate did %v", w.log)
	}
}

// pg_restore runs as postgres over the local socket, all or nothing, and the
// report is moved into place whole.
func TestDrillCommands(t *testing.T) {
	w := newWorld()
	drilling(t, w).Run(values).AssertOK()
	all := strings.Join(w.commands, "\n")
	for _, want := range []string{
		"'sudo' '-n' '-u' 'postgres' 'sh' '-c'", "pg_restore --single-transaction --exit-on-error --no-owner --no-privileges --role \"$3\" --dbname",
		"COMMENT ON DATABASE", "psql -X -q -v ON_ERROR_STOP=1", "'sh' 'drill_20261130' '/var/backups/postgresql/db-2.dump' 'drill'",
		`> "$1/.$2.tmp" && mv "$1/.$2.tmp" "$1/$2.txt"`, "-mmin",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("no command has %q:\n%s", want, all)
		}
	}
	// The connection strings carry the host and the port from the parameters.
	if strings.Contains(all, "PGPASSWORD") {
		t.Error("a command sets PGPASSWORD")
	}
}

// Every value that reaches a statement, a path or a command is refused when it
// doesn't belong.
func TestDrillRefusesValuesThatCouldBecomeStatementsOrCommands(t *testing.T) {
	for field, bad := range map[string][]string{
		"scratch-host":         {"pg;id", "$(id)", "pg:5432", "a b"},
		"port":                 {"0", "65536", "x"},
		"sslmode":              {"disable", "prefer"},
		"db-user":              {"a b", "x;id", "x'y"},
		"db-password":          {dbPassword, "plain"},
		"scratch-name":         {"a b", "x;id", "x'y", "-x"},
		"prod-host":            {"a;b", "$(id)", "a b"},
		"drill-id":             {"orders", "postgres", "drill", "drill_", "Drill_x", "drill_x;id", "drill_x\"; DROP DATABASE prod; --", "drill_x y", "../drill_x"},
		"backup-dir":           {"relative", "/", "/var/../etc", "/var/backups/", "/var/a b", "/var/x;id"},
		"max-backup-age-hours": {"0", "721", "x"},
		"table":                {"a b", "x;id", "x\"y", "x'y", "a.b.c", ".x", "x.", "x..y", "a;b.c"},
		"min-rows":             {"0", "x", "1000; id"},
		"newest-column":        {"a b", "x;id", "x\"y"},
		"max-data-age-hours":   {"0", "721"},
		"report-dir":           {"relative", "/var/../etc", "/var/a b", "/var/$(id)"},
		"user":                 {"root; id", "Deploy", "$(id)"},
	} {
		for _, v := range bad {
			w := newWorld()
			if res := drilling(t, w).Run(with(values, field, v)); res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(w.log) != 0 || len(w.statements) != 0 || len(w.commands) != 0 {
				t.Errorf("%s %q ran something", field, v)
			}
		}
	}
}

// A resume or a rerun goes on with the dump the scratch database holds, never a
// newer one that landed since: pg_restore of another dump into it would fail.
func TestDrillAResumeGoesOnWithTheDumpItRestored(t *testing.T) {
	for _, again := range []string{"resume", "rerun"} {
		t.Run(again, func(t *testing.T) {
			w := newWorld()
			a := "/var/backups/postgresql/db-2.dump"
			w.dumps[a] = dump{ageMinutes: 300, rows: 5000, newestHrs: 100} // restores, but its data is old
			tool := drilling(t, w)
			tool.Run(values).AssertFailed("verify-restore", "not what a backup should hold")
			// The data is fixed, and a newer dump has landed.
			w.restored["drill_20261130"] = dump{ageMinutes: 300, rows: 5000, newestHrs: 6}
			w.dumps["/var/backups/postgresql/db-3.dump"] = dump{ageMinutes: 1, rows: 9999, newestHrs: 0}
			if again == "resume" {
				tool.Resume(values).AssertOK()
			} else {
				tool.Run(values).AssertOK()
			}
			if w.count("restore") != 1 || w.reports[report] != a {
				t.Errorf("changes were %v, reports %v", w.log, w.reports)
			}
		})
	}
}

// --table is a name or schema.name, each part quoted.
func TestDrillTheTableCanNameASchema(t *testing.T) {
	for table, want := range map[string]string{"orders": `FROM "orders")`, "public.orders": `FROM "public"."orders")`} {
		w := newWorld()
		drilling(t, w).Run(with(values, "table", table)).AssertOK()
		if !strings.Contains(w.verifySQL, want) {
			t.Errorf("table %q: the query was %s", table, w.verifySQL)
		}
	}
}

// A dump whose path holds a space is one dump, not two.
func TestDrillADumpPathWithASpaceIsOneDump(t *testing.T) {
	w := newWorld()
	spaced := "/var/backups/postgresql/db 3.dump"
	w.dumps = map[string]dump{spaced: {ageMinutes: 10, rows: 5000, newestHrs: 6}}
	drilling(t, w).Run(values).AssertOK()
	if w.reports[report] != spaced || w.count("restore drill_20261130 "+spaced) != 1 {
		t.Errorf("changes were %v, reports %v", w.log, w.reports)
	}
}
