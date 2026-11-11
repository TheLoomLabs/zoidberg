//go:build integration

// Package pgtest starts throwaway PostgreSQL servers for integration tests,
// from the embedded-postgres binaries (downloaded on first use and cached in
// ~/.embedded-postgres-go). It is only built with the integration tag:
//
//	go test -tags integration ./...
package pgtest

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
)

// Admin is the superuser name and password of every test server, and the
// name of its database.
const Admin = "zoidberg"

// Start starts a server on a free port with its data in t.TempDir(), stops
// it when the test ends, and returns its port. If the binaries can't be
// downloaded, the test is skipped.
func Start(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	dir := t.TempDir()
	var log bytes.Buffer
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Port(uint32(port)).
		RuntimePath(filepath.Join(dir, "runtime")).
		DataPath(filepath.Join(dir, "data")).
		Username(Admin).Password(Admin).Database(Admin).
		Logger(&log))
	if err := pg.Start(); err != nil {
		if fetchFailed(err) {
			t.Skipf("PostgreSQL binaries could not be downloaded (offline?): %v", err)
		}
		t.Fatalf("start PostgreSQL: %v\n%s", err, log.String())
	}
	t.Cleanup(func() {
		if err := pg.Stop(); err != nil {
			t.Errorf("stop PostgreSQL: %v", err)
		}
	})
	return port
}

// DSN is the connection string for user with password on the test server
// at port.
func DSN(port int, user, password string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password),
		Host: fmt.Sprintf("127.0.0.1:%d", port), Path: Admin, RawQuery: "sslmode=disable"}
	return u.String()
}

// fetchFailed reports whether embedded-postgres failed while downloading its
// binaries. The library only returns string errors, so this matches their text.
func fetchFailed(err error) bool {
	// "unable to connect to <repository URL>" is the download failing; the
	// library also says "unable to connect to create database ..." when the
	// server it started is unreachable, which must fail the test instead.
	for _, s := range []string{"unable to connect to http", "download sha256", "error fetching postgres", "no version found"} {
		if strings.Contains(err.Error(), s) {
			return true
		}
	}
	return false
}
