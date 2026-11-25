package mysqlexec

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// fakeServer plays the part of a MySQL server that ends a killed statement a
// little after KILL QUERY returns, as a real one does: the statement is on the
// processlist for lingers more polls, then gone.
type fakeServer struct {
	mu      sync.Mutex
	lingers int  // polls that still see the statement after the kill
	forever bool // the statement never ends
	killed  bool
	running bool // the victim's statement is on the processlist
	polls   int
	err     error // KILL's error
}

func (s *fakeServer) Connect(context.Context) (driver.Conn, error) { return &fakeConn{s: s}, nil }
func (s *fakeServer) Driver() driver.Driver                        { return nil }

type fakeConn struct{ s *fakeServer }

func (c *fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (c *fakeConn) Close() error                        { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }

func (c *fakeConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if !strings.HasPrefix(query, "KILL QUERY ") {
		return nil, errors.New("unexpected statement " + query)
	}
	c.s.killed = true
	return driver.ResultNoRows, c.s.err
}

func (c *fakeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if !strings.Contains(query, "information_schema.processlist") {
		return nil, errors.New("unexpected query " + query)
	}
	c.s.polls++
	if c.s.running && !c.s.forever && c.s.polls > c.s.lingers {
		c.s.running = false
	}
	if c.s.running {
		return &fakeRows{n: 1}, nil
	}
	return &fakeRows{}, nil
}

type fakeRows struct{ n, i int }

func (r *fakeRows) Columns() []string { return []string{"1"} }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.i >= r.n {
		return io.EOF
	}
	r.i++
	dest[0] = int64(1)
	return nil
}

func fakeDB(s *fakeServer) *DB {
	return &DB{DB: sql.OpenDB(s), connector: s}
}

// kill returns when the server has ended the statement, not when it has been
// told to: a caller that releases a lock the statement waited for must not
// find the statement still there.
func TestKillWaitsUntilTheStatementEnded(t *testing.T) {
	s := &fakeServer{running: true, lingers: 5}
	if err := fakeDB(s).kill(t.Context(), 42); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.killed {
		t.Error("no KILL QUERY was sent")
	}
	if s.running {
		t.Errorf("kill returned with the statement still on the server, after %d polls", s.polls)
	}
}

func TestKillReturnsAtOnceWhenTheStatementIsGone(t *testing.T) {
	// The statement finished before the kill arrived, or the server ended the
	// connection: nothing to wait for.
	s := &fakeServer{}
	start := time.Now()
	if err := fakeDB(s).kill(t.Context(), 42); err != nil {
		t.Fatal(err)
	}
	if s.polls != 1 || time.Since(start) > time.Second {
		t.Errorf("%d polls, %v", s.polls, time.Since(start))
	}
}

// A server that doesn't end the statement is reported, after cancelGrace.
func TestKillGivesUp(t *testing.T) {
	defer func(d time.Duration) { cancelGrace = d }(cancelGrace)
	cancelGrace = 100 * time.Millisecond
	s := &fakeServer{running: true, forever: true}
	start := time.Now()
	err := fakeDB(s).kill(t.Context(), 42)
	if err == nil || !strings.Contains(err.Error(), "didn't end it within 100ms") {
		t.Fatalf("err = %v, want it to say the server didn't end the statement", err)
	}
	if elapsed := time.Since(start); elapsed < 90*time.Millisecond || elapsed > 2*time.Second {
		t.Errorf("gave up after %v", elapsed)
	}
}

func TestKillOfAGoneConnection(t *testing.T) {
	// ER_NO_SUCH_THREAD: the server already ended the connection.
	s := &fakeServer{err: &mysql.MySQLError{Number: errUnknownThread, Message: "Unknown thread id: 42"}}
	if err := fakeDB(s).kill(t.Context(), 42); err != nil {
		t.Errorf("err = %v", err)
	}
}
