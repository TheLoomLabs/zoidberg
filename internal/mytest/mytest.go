//go:build integration

// Package mytest starts throwaway MySQL servers for integration tests, from
// the official MySQL tarball for this platform: downloaded from
// cdn.mysql.com on first use, checked against a pinned SHA-256 and kept in
// the user cache directory (zoidberg/mysql in os.UserCacheDir). Nothing is
// installed. It is only built with the integration tag:
//
//	go test -tags integration ./...
//
// On Linux the server needs libaio (libaio1, or libaio1t64 with a
// libaio.so.1 link on Ubuntu 24.04 and later) and libnuma.
package mytest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Version is the MySQL version the tests run against, from the series
// directory of the archive.
const (
	Version = "8.4.7"
	series  = "8.4"
)

// Admin is the name and password of the test server's administrator, who
// has every privilege, and the name of its database.
const Admin = "zoidberg"

// tarball is the official build for one platform.
type tarball struct {
	name   string // file name on cdn.mysql.com, without the extension
	ext    string
	sha256 string
}

// tarballs are the builds for the platforms that have one, by GOOS/GOARCH.
// The checksums were taken from the files as downloaded.
var tarballs = map[string]tarball{
	"darwin/arm64": {"mysql-" + Version + "-macos15-arm64", ".tar.gz", "697e2810ef53b24839eb34066b2452aa187b533474411096234ca59a08532058"},
	"darwin/amd64": {"mysql-" + Version + "-macos15-x86_64", ".tar.gz", "bdb84b8d61040769189af351a884e2fd7bbb9370948962e83684f1d0b6dd3c2d"},
	"linux/amd64":  {"mysql-" + Version + "-linux-glibc2.17-x86_64-minimal", ".tar.xz", "c0016f9688952358e4e650b70dc3aec34c95ca2631bbeac77f983a34f5be6333"},
}

// Start starts a server on 127.0.0.1 and a free port, with its data in a
// temporary directory, stops it when the test ends, and returns its port.
// The test is skipped where MySQL has no build for this platform, or when
// the tarball can't be downloaded.
func Start(t testing.TB) int {
	t.Helper()
	base := install(t)

	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	// A Unix socket path must be short (104 bytes on macOS); t.TempDir()
	// can be longer.
	sock, err := os.MkdirTemp("", "my")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sock) })

	initFile := filepath.Join(dir, "init.sql")
	q := "'" + Admin + "'@'127.0.0.1'"
	if err := os.WriteFile(initFile, []byte(
		"CREATE USER "+q+" IDENTIFIED BY '"+Admin+"';\n"+
			"GRANT ALL ON *.* TO "+q+" WITH GRANT OPTION;\n"+
			"CREATE DATABASE "+Admin+";\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mysqld := filepath.Join(base, "bin", "mysqld")
	common := []string{"--no-defaults", "--basedir=" + base, "--datadir=" + data,
		"--log-error=" + filepath.Join(dir, "error.log")}
	init := exec.Command(mysqld, append(common, "--initialize-insecure", "--init-file="+initFile)...)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("initialize MySQL: %v\n%s%s", err, out, readLog(dir))
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	server := exec.Command(mysqld, append(common,
		"--port="+strconv.Itoa(port), "--bind-address=127.0.0.1",
		"--socket="+filepath.Join(sock, "s"), "--mysqlx=OFF", "--skip-name-resolve",
		"--pid-file="+filepath.Join(dir, "mysqld.pid"))...)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- server.Wait() }()
	t.Cleanup(func() {
		server.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			server.Process.Kill()
			<-exited
			t.Errorf("MySQL didn't stop within 30s of SIGTERM")
		}
	})

	db, err := sql.Open("mysql", DSN(port, Admin, Admin))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err = db.PingContext(ctx)
		cancel()
		if err == nil {
			return port
		}
		select {
		case werr := <-exited:
			exited <- werr // for the cleanup
			t.Fatalf("MySQL exited: %v\n%s", werr, readLog(dir))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("MySQL didn't accept connections within 60s: %v\n%s", err, readLog(dir))
		}
	}
}

// DSN is the connection string for user with password on the test server
// at port, for the Admin database.
func DSN(port int, user, password string) string {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd = user, password
	cfg.Net, cfg.Addr = "tcp", "127.0.0.1:"+strconv.Itoa(port)
	cfg.DBName = Admin
	return cfg.FormatDSN()
}

func readLog(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "error.log"))
	return string(b)
}

// installMu keeps two tests in one package from unpacking at once; across
// packages, the rename into place settles it.
var installMu sync.Mutex

// install returns the directory of the unpacked tarball, downloading and
// unpacking it into the cache first if needed.
func install(t testing.TB) string {
	t.Helper()
	tb, ok := tarballs[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		t.Skipf("MySQL %s has no official build for %s/%s", Version, runtime.GOOS, runtime.GOARCH)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cache = filepath.Join(cache, "zoidberg", "mysql")
	base := filepath.Join(cache, tb.name)
	installMu.Lock()
	defer installMu.Unlock()
	if _, err := os.Stat(filepath.Join(base, "bin", "mysqld")); err == nil {
		return base
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(cache, tb.name+tb.ext)
	if err := download(archive, "https://cdn.mysql.com/archives/mysql-"+series+"/"+tb.name+tb.ext, tb.sha256); errors.Is(err, errChecksum) {
		t.Fatal(err)
	} else if err != nil {
		t.Skipf("MySQL binaries could not be downloaded (offline?): %v", err)
	}
	tmp, err := os.MkdirTemp(cache, "unpack")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	if out, err := exec.Command("tar", "-xf", archive, "-C", tmp).CombinedOutput(); err != nil {
		t.Fatalf("unpack %s: %v\n%s", archive, err, out)
	}
	if err := os.Rename(filepath.Join(tmp, tb.name), base); err != nil {
		if _, serr := os.Stat(filepath.Join(base, "bin", "mysqld")); serr != nil {
			t.Fatal(err)
		}
	}
	os.Remove(archive)
	return base
}

// errChecksum is a download that doesn't match its pinned checksum: not a
// network failure to skip for, so the test fails.
var errChecksum = errors.New("mytest: the MySQL tarball's checksum doesn't match")

// download fetches url into path unless path already holds a file with the
// given SHA-256.
func download(path, url, sum string) error {
	if f, err := os.Open(path); err == nil {
		h := sha256.New()
		_, err := io.Copy(h, f)
		f.Close()
		if err == nil && hex.EncodeToString(h.Sum(nil)) == sum {
			return nil
		}
	}
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "download")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("%w: %s has SHA-256 %s, want %s", errChecksum, url, got, sum)
	}
	return os.Rename(tmp.Name(), path)
}
