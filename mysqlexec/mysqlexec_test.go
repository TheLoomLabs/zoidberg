package mysqlexec

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/TheLoomLabs/zoidberg/sqlstep"
)

// DB plugs into sqlstep's steps.
var _ sqlstep.Executor = (*DB)(nil)

func TestIdent(t *testing.T) {
	tests := []struct {
		parts []string
		want  string
	}{
		{[]string{"app"}, "`app`"},
		{[]string{"App"}, "`App`"},
		{[]string{"bad`; DROP DATABASE x; --"}, "`bad``; DROP DATABASE x; --`"},
		{[]string{"``"}, "``````"},
		{[]string{`it's "quoted"`}, "`it's \"quoted\"`"},
		{[]string{"app", "users"}, "`app`.`users`"},
		{[]string{"a.b", "c"}, "`a.b`.`c`"},
	}
	for _, tt := range tests {
		if got := Ident(tt.parts...); got != tt.want {
			t.Errorf("Ident(%q) = %s, want %s", tt.parts, got, tt.want)
		}
	}
}

func TestOpenErrorsHideTheDSN(t *testing.T) {
	const secret = "S3CRETpw"
	for _, dsn := range []string{
		"app:" + secret + "@tcp(db:3306)",                           // no slash before the database name
		"app:" + secret + "@tcp(db:3306)/app?parseTime=maybe",       // bad value
		"app:" + secret + "@tcp(db:3306)/app?tls=" + secret,         // unknown TLS config
		"app:" + secret + "@tcp(db:3306)/app?charset=gbk",           // unsafe with interpolation
		"app:" + secret + "@tcp(db:3306)/app?collation=sjis_bin",    // the same, by collation
		"app:" + secret + "@tcp(db:3306)/app?timeout=" + secret,     // bad duration
		"app:" + secret + "@unix(/tmp/" + secret + "/app?bogus=%zz", // bad escape
	} {
		db, err := Open(dsn)
		if err == nil {
			db.Close()
			t.Errorf("Open(%q): want an error", dsn)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("Open(%q) error shows the DSN: %v", dsn, err)
		}
	}
}

func TestOpenForcesSafeSettings(t *testing.T) {
	cfg, err := config("app:pw@tcp(127.0.0.1:1)/app?interpolateParams=false&multiStatements=true")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.InterpolateParams || cfg.MultiStatements {
		t.Errorf("interpolateParams=%v multiStatements=%v; want true, false", cfg.InterpolateParams, cfg.MultiStatements)
	}
	db, err := Open("app:pw@tcp(127.0.0.1:1)/app")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func TestHideValues(t *testing.T) {
	syntax := &mysql.MySQLError{Number: 1064, SQLState: [5]byte{'4', '2', '0', '0', '0'},
		Message: "You have an error in your SQL syntax; check the manual that corresponds to your MySQL server version for the right syntax to use near 'USERR 'zz'@'%' IDENTIFIED BY 'S3CRETpw'' at line 1"}
	for _, err := range []error{syntax, fmt.Errorf("apply: %w", syntax)} {
		got := hideValues(err, []any{"zz", "%", "S3CRETpw"})
		if strings.Contains(got.Error(), "S3CRET") || strings.Contains(got.Error(), "USERR") {
			t.Errorf("hideValues kept the statement: %v", got)
		}
		me, ok := errors.AsType[*mysql.MySQLError](got)
		if !ok || me.Number != 1064 || !strings.HasPrefix(me.Message, "You have an error in your SQL syntax; ") {
			t.Errorf("hideValues = %#v", got)
		}
	}
	// Without parameters there is no value to hide; other errors stay too.
	if got := hideValues(syntax, nil); got != error(syntax) {
		t.Errorf("no parameters: %v", got)
	}
	if other := errors.New("invalid connection"); hideValues(other, []any{"x"}) != other {
		t.Error("a driver error was changed")
	}
	if hideValues(nil, []any{"x"}) != nil {
		t.Error("nil error changed")
	}
}
