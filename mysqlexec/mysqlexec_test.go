package mysqlexec

import (
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

// DB plugs into sqlexec's steps.
var _ sqlexec.Executor = (*DB)(nil)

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
