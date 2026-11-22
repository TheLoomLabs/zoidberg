package mssqlexec

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/TheLoomLabs/zoidberg/sqlexec"
)

// DB plugs into sqlexec's steps.
var _ sqlexec.Executor = (*DB)(nil)

func TestIdent(t *testing.T) {
	tests := []struct {
		parts []string
		want  string
	}{
		{[]string{"app"}, "[app]"},
		{[]string{"bad]; DROP DATABASE x; --"}, "[bad]]; DROP DATABASE x; --]"},
		{[]string{"[x]"}, "[[x]]]"},
		{[]string{`it's "quoted"`}, `[it's "quoted"]`},
		{[]string{"app", "dbo", "users"}, "[app].[dbo].[users]"},
		{[]string{"a.b", "c"}, "[a.b].[c]"},
	}
	for _, tt := range tests {
		if got := Ident(tt.parts...); got != tt.want {
			t.Errorf("Ident(%q) = %s, want %s", tt.parts, got, tt.want)
		}
	}
}

func TestLiteral(t *testing.T) {
	for s, want := range map[string]string{
		"plain":       "N'plain'",
		"":            "N''",
		"it's":        "N'it''s'",
		`back\slash'`: `N'back\slash'''`,
		"'; DROP --":  "N'''; DROP --'",
		"žluť 😀":      "N'žluť 😀'",
		"line\nbreak": "N'line\nbreak'",
	} {
		if got, err := Literal(s); err != nil || got != want {
			t.Errorf("Literal(%q) = %s, %v; want %s", s, got, err, want)
		}
	}
	if _, err := Literal("nul\x00"); err == nil {
		t.Error("Literal with a NUL: want an error")
	}
}

func TestOpenErrorsHideTheDSN(t *testing.T) {
	const secret = "S3CRETpw"
	for _, dsn := range []string{
		"sqlserver://app:" + secret + "@db:notaport",
		"sqlserver://app:" + secret + "@db?log=" + secret,
		"sqlserver://app:" + secret + "@db?dial+timeout=" + secret,
		"server=db;user id=app;password=" + secret + ";port=" + secret,
		"server=db;password=" + secret + ";connection timeout=x" + secret,
		"sqlserver://app:" + secret + "@db%zz",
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

func TestOpenRefusesCharactersTheDriverCantSend(t *testing.T) {
	dsn := func(user, password, database string) string {
		u := url.URL{Scheme: "sqlserver", User: url.UserPassword(user, password), Host: "db", RawQuery: url.Values{"database": {database}}.Encode()}
		return u.String()
	}
	for field, dsn := range map[string]string{
		"user name":     dsn("app😀", "pw", "app"),
		"password":      dsn("app", "pw😀x", "app"),
		"database name": "server=db;user id=app;password=pw;database=app😀",
	} {
		_, err := Open(dsn)
		if err == nil || !strings.Contains(err.Error(), "connection string's "+field+" has a character outside") {
			t.Errorf("%s: Open = %v; want a refusal naming the field", field, err)
		} else if strings.Contains(err.Error(), "😀") || strings.Contains(err.Error(), "pw") {
			t.Errorf("%s: the error shows the value: %v", field, err)
		}
	}
	// Other Unicode is fine.
	db, err := Open(dsn("žluť", "日本 ]pw", "ž"))
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func TestHideValues(t *testing.T) {
	dup := mssql.Error{Number: 2627, State: 1, Class: 14,
		Message: "Violation of PRIMARY KEY constraint 'PK_u'. Cannot insert duplicate key in object 'dbo.u'. The duplicate key value is (S3CRET)."}
	conv := mssql.Error{Number: 245, State: 1, Class: 16,
		Message: "Conversion failed when converting the nvarchar value 'S3CRET' to data type int."}
	both := dup
	both.All = []mssql.Error{conv, dup}

	for _, tt := range []struct {
		name string
		err  error
		stmt string
		args []any
		hide bool
	}{
		{"parameters", dup, "INSERT INTO u VALUES (@p1)", []any{"S3CRET"}, true},
		{"literal", conv, "CREATE LOGIN [x] WITH PASSWORD = N'S3CRET'", nil, true},
		{"wrapped, all messages", fmt.Errorf("apply: %w", both), "INSERT INTO u VALUES (@p1)", []any{"S3CRET"}, true},
		{"double-quoted literal", conv, `SET QUOTED_IDENTIFIER OFF; SELECT CAST("S3CRET" AS int)`, nil, true},
		{"no values", dup, "INSERT INTO u SELECT v FROM w", nil, false},
	} {
		got := hideValues(tt.err, tt.stmt, tt.args)
		if shown := strings.Contains(got.Error(), "S3CRET"); shown == tt.hide {
			t.Errorf("%s: hideValues = %v", tt.name, got)
		}
		orig, _ := errors.AsType[mssql.Error](tt.err)
		if me, ok := errors.AsType[mssql.Error](got); !ok || me.Number != orig.Number {
			t.Errorf("%s: error number lost: %#v", tt.name, got)
		}
	}
	if other := errors.New("driver: bad connection"); hideValues(other, "SELECT @p1", []any{"x"}) != other {
		t.Error("a driver error was changed")
	}
	if hideValues(nil, "SELECT @p1", []any{"x"}) != nil {
		t.Error("nil error changed")
	}
}
