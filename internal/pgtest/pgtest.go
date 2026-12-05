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
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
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
	cfg := embeddedpostgres.DefaultConfig().
		Port(uint32(port)).
		RuntimePath(filepath.Join(dir, "runtime")).
		DataPath(filepath.Join(dir, "data")).
		Username(Admin).Password(Admin).Database(Admin).
		Logger(&log)
	if bin := sharedBinaries(); bin != "" {
		cfg = cfg.BinariesPath(bin)
	}
	pg := embeddedpostgres.NewDatabase(cfg)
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

var (
	binariesOnce sync.Once
	binariesDir  string
)

// sharedBinaries is where the PostgreSQL binaries are unpacked, once for every server of every
// test run on this machine: without it the library unpacks them again into each server's own
// folder, about seven seconds a server (the server itself starts in under one), so a package that
// starts one per test spends minutes unpacking. It is "" when that can't be had, and each server
// then unpacks its own, as before.
func sharedBinaries() string {
	binariesOnce.Do(func() {
		cache, err := os.UserCacheDir()
		if err != nil {
			return
		}
		binariesDir = unpackBinaries(filepath.Join(cache, "zoidberg", "postgres", libraryVersion()))
	})
	return binariesDir
}

// libraryVersion names the unpacked binaries: the version of embedded-postgres, which says which
// PostgreSQL it unpacks.
func libraryVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, d := range info.Deps {
			if d.Path == "github.com/fergusstrange/embedded-postgres" {
				return d.Version
			}
		}
	}
	return "unknown"
}

// unpackBinaries returns dir once it holds the binaries, making it if need be: the library
// unpacks them into the first server that starts with this folder, which is started and stopped
// in a folder of its own and then moved into place, so another test run, in another package at
// the same time, never sees half of it. "" says it could not be done (no network, say).
func unpackBinaries(dir string) string { return unpackWith(dir, unpackByStarting) }

// unpackByStarting makes the binaries in work/binaries by starting a server from there and
// stopping it, which is how the library unpacks them.
func unpackByStarting(work string) bool {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return false
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Port(uint32(port)).
		BinariesPath(filepath.Join(work, "binaries")).
		RuntimePath(filepath.Join(work, "runtime")).
		DataPath(filepath.Join(work, "data")).
		Username(Admin).Password(Admin).Database(Admin).
		Logger(io.Discard))
	if pg.Start() != nil {
		return false
	}
	pg.Stop()
	return true
}

// unpackWith is unpackBinaries with the step that makes work/binaries given, so that a test of
// how the cache is kept does not need PostgreSQL.
func unpackWith(dir string, unpack func(work string) bool) string {
	// Ready is every program the servers run, not one: a folder that has pg_ctl and not the rest
	// is not the binaries.
	ready := func() bool {
		for _, f := range []string{"pg_ctl", "initdb", "postgres"} {
			if _, err := os.Stat(filepath.Join(dir, "bin", f)); err != nil {
				return false
			}
		}
		return true
	}
	if ready() {
		return dir
	}
	parent := filepath.Dir(dir)
	if os.MkdirAll(parent, 0o755) != nil {
		return ""
	}
	sweepUnpacks(parent)
	work, err := os.MkdirTemp(parent, unpackPrefix+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(work)
	if !unpack(work) {
		return ""
	}
	if _, err := os.Stat(dir); err == nil && !ready() {
		// Not what this code leaves (a move is all or nothing): something else, half written,
		// and not in use, since nothing that isn't ready is used. It is replaced.
		os.RemoveAll(dir)
	}
	if err := os.Rename(filepath.Join(work, "binaries"), dir); err != nil && !ready() {
		return ""
	}
	return dir
}

// unpackPrefix starts the name of the folder a run unpacks in, with its process id after it, so
// that one a killed run left can be told from one another run is working in.
const unpackPrefix = "unpack-"

// sweepUnpacks removes the folders that runs which are gone left in parent.
func sweepUnpacks(parent string) {
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), unpackPrefix)
		if !ok {
			continue
		}
		pidText, _, _ := strings.Cut(rest, "-")
		if pid, err := strconv.Atoi(pidText); err == nil && !alive(pid) {
			os.RemoveAll(filepath.Join(parent, e.Name()))
		}
	}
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
