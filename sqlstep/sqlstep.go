// Package sqlstep has the steps and the fake for SQL processes, with no
// database driver in them: a check query that says whether a change is
// already made, and a statement that makes it. The executors that run them
// are in sqlexec (PostgreSQL), mysqlexec (MySQL and MariaDB) and mssqlexec
// (SQL Server), so a process using one of them never downloads the others'
// drivers.
//
// A step's SQL is the database's own: bind parameters are $1, $2 for
// PostgreSQL, ? for MySQL and @p1 for SQL Server, and each executor's
// package says how to quote what can't be a parameter.
package sqlstep

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// Executor runs queries for steps.
type Executor interface {
	// Exists reports whether query returns at least one row.
	Exists(ctx context.Context, query string, args ...any) (bool, error)
	// Exec runs a statement.
	Exec(ctx context.Context, stmt string, args ...any) error
}

// Call is one query or statement a Fake received.
type Call struct {
	Exists bool // true for Exists, false for Exec
	SQL    string
	Args   []any
}

// Fake records calls and answers them with Func, for tests.
// A nil Func makes every Exists report false and every Exec succeed.
type Fake struct {
	Func func(Call) (exists bool, err error)

	mu    sync.Mutex
	calls []Call
}

func (f *Fake) Exists(_ context.Context, query string, args ...any) (bool, error) {
	return f.call(Call{Exists: true, SQL: query, Args: args})
}

func (f *Fake) Exec(_ context.Context, stmt string, args ...any) error {
	_, err := f.call(Call{SQL: stmt, Args: args})
	return err
}

func (f *Fake) call(c Call) (bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.Func == nil {
		return false, nil
	}
	return f.Func(c)
}

// Calls returns every call so far, in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Query is SQL text with its bind parameters.
type Query struct {
	SQL  string
	Args []any
}

// Step is an engine.Step made of a check query and an apply statement.
//
// The step is done when CheckQuery returns at least one row; an empty
// CheckQuery means never done. Apply runs ApplyQuery.
type Step struct {
	StepName   string
	CheckQuery Query
	ApplyQuery Query
	Exec       Executor
	// Change, when set, is what a dry run and a gate's plan show the step
	// would change, such as the statement it would run. It is shown as it
	// is, so it must not hold a secret. Role and Grant set it.
	Change string
}

func init() {
	engine.RegisterLinter(func(s engine.Step) ([]engine.Finding, bool) {
		if st, ok := s.(*Step); ok { // this exact type, not one that embeds it
			return st.lint(), true
		}
		return nil, false
	})
}

// lint says what is wrong with how the step is written: no check query, so
// apply runs every time, or a check that is the apply statement.
func (s *Step) lint() []engine.Finding {
	check, apply := strings.TrimSpace(s.CheckQuery.SQL), strings.TrimSpace(s.ApplyQuery.SQL)
	switch {
	case check == "":
		return []engine.Finding{{Rule: engine.RuleNoCheck, Message: "CheckQuery is empty, so the apply runs on every run and a dry run can't tell whether it would change anything"}}
	case check == apply && (len(s.CheckQuery.Args) == 0 && len(s.ApplyQuery.Args) == 0 || reflect.DeepEqual(s.CheckQuery.Args, s.ApplyQuery.Args)):
		return []engine.Finding{{Rule: engine.RuleCheckIsApply, Message: "CheckQuery is the same statement as ApplyQuery, so the check makes the change"}}
	}
	return nil
}

func (s *Step) Name() string { return s.StepName }

// Doc returns the check query and the apply statement, for docs; bind
// parameters show as $1, $2 and so on, not their values.
func (s *Step) Doc() string {
	check := "none, so apply always runs"
	if s.CheckQuery.SQL != "" {
		check = sqlText(s.CheckQuery.SQL)
	}
	return "check: " + check + "\napply: " + sqlText(s.ApplyQuery.SQL)
}

// sqlText is SQL as docs show it: trimmed, with the indentation the lines
// after the first share removed, and those lines indented by two spaces.
// Blank lines stay empty.
func sqlText(sql string) string {
	lines := strings.Split(strings.TrimSpace(sql), "\n")
	indent, found := "", false
	for _, l := range lines[1:] {
		body := strings.TrimLeft(l, " \t")
		if lead := l[:len(l)-len(body)]; body != "" && (!found || len(lead) < len(indent)) {
			indent, found = lead, true
		}
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			lines[i] = ""
		} else {
			lines[i] = "  " + strings.TrimPrefix(lines[i], indent)
		}
	}
	return strings.Join(lines, "\n")
}

// Describe returns Change.
func (s *Step) Describe(context.Context, *engine.Env) (string, error) { return s.Change, nil }

func (s *Step) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	if s.CheckQuery.SQL == "" {
		return false, nil
	}
	if s.Exec == nil {
		return false, errors.New("no SQL executor")
	}
	done, err := s.Exec.Exists(ctx, s.CheckQuery.SQL, s.CheckQuery.Args...)
	if err != nil {
		return false, fmt.Errorf("check query: %w", err)
	}
	return done, nil
}

func (s *Step) Apply(ctx context.Context, _ *engine.Env) error {
	if s.ApplyQuery.SQL == "" {
		return errors.New("no apply statement")
	}
	if s.Exec == nil {
		return errors.New("no SQL executor")
	}
	return s.Exec.Exec(ctx, s.ApplyQuery.SQL, s.ApplyQuery.Args...)
}
