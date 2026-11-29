//go:build integration

// Package versitytest starts throwaway S3 servers for integration tests, from
// the official versitygw release for this platform: downloaded from GitHub on
// first use, checked against a pinned SHA-256 and kept in the user cache
// directory (zoidberg/versitygw in os.UserCacheDir). Nothing is installed. It
// is only built with the integration tag:
//
//	go test -tags integration ./...
//
// versitygw is an S3 gateway over a directory. It honours the conditional
// writes the lock needs (If-None-Match: * and If-Match on a PUT, answered 412
// when they fail), which the probe in the commit that added it checked, also
// with twenty writers at once. Each server has its own directory and
// listens on 127.0.0.1 only.
package versitytest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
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
)

// Version is the versitygw release the tests run against.
const Version = "1.11.0"

// The server's credentials.
const (
	AccessKey = "zoidbergtest"
	SecretKey = "zoidbergtestsecret"
)

// release is the official build for one platform.
type release struct {
	name   string // the tarball's file name
	sha256 string
}

// releases are the builds for the platforms that have one, by GOOS/GOARCH.
// The checksums are from checksums.txt of the v1.11.0 release.
var releases = map[string]release{
	"darwin/arm64": {"versitygw_v" + Version + "_Darwin_arm64.tar.gz", "678555913e0eb574f38d1daef36fcc584392e9ae2bb966ee6d3d6bbab1e14c31"},
	"darwin/amd64": {"versitygw_v" + Version + "_Darwin_x86_64.tar.gz", "1a2b405a3c2e4d771510d528c2b1ea364d382b2afe1e3b08f0295a16613a6674"},
	"linux/amd64":  {"versitygw_v" + Version + "_Linux_x86_64.tar.gz", "1f075c9dc92fef232f5b3c7465711ddc5e1b062b2b6df4a3bd246a4be5b35b52"},
	"linux/arm64":  {"versitygw_v" + Version + "_Linux_arm64.tar.gz", "8bd88019511c288de3ce2e5f0efb86f4092a98f7067371a1a8fa461ec0cc161b"},
}

// Server is a running server.
type Server struct {
	// Endpoint is its URL.
	Endpoint string
	dir      string
	pid      int
}

// Start starts a server on 127.0.0.1 and a free port, stops it when the test
// ends, and returns it. The test is skipped where versitygw has no build for
// this platform, or when the binary can't be downloaded.
func Start(t testing.TB) *Server {
	t.Helper()
	bin := install(t)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	data := t.TempDir()
	var log bytes.Buffer
	server := exec.Command(bin, "--access", AccessKey, "--secret", SecretKey, "--port", addr, "posix", data)
	server.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	server.Stdout, server.Stderr = &log, &log
	// Its own process group, so that the guard below can stop it and anything
	// it started.
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	guard("sh", os.Getpid(), server.Process.Pid)
	exited := make(chan error, 1)
	go func() { exited <- server.Wait() }()
	t.Cleanup(func() {
		server.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			server.Process.Kill()
			<-exited
			t.Errorf("versitygw didn't stop within 30s of SIGTERM")
		}
	})

	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", nil)
		resp, err := http.DefaultClient.Do(req)
		cancel()
		if err == nil {
			resp.Body.Close() // any answer, even 403 for no signature: it is up
			return &Server{Endpoint: "http://" + addr, dir: data, pid: server.Process.Pid}
		}
		select {
		case werr := <-exited:
			exited <- werr // for the cleanup
			t.Fatalf("versitygw exited: %v\n%s", werr, log.String())
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("versitygw didn't answer within 60s: %v\n%s", err, log.String())
		}
	}
}

// guardScript waits until $1, the test process, or $2, the server, is gone;
// if the server is still there, it signals the server's process group.
const guardScript = `while kill -0 "$1" 2>/dev/null && kill -0 "$2" 2>/dev/null; do sleep 0.5; done
if kill -0 "$2" 2>/dev/null; then
  kill -s TERM -- "-$2"
  n=0; while kill -0 "$2" 2>/dev/null && [ "$n" -lt 10 ]; do sleep 0.5; n=$((n+1)); done
  kill -s KILL -- "-$2" 2>/dev/null
fi`

// guard stops the server, a process group of its own, when the process that
// started it is gone, however that happened: the cleanup in Start doesn't run
// when a test run is killed (SIGKILL, or the timeout of go test). It is a
// separate shell, since a process can't act after SIGKILL and macOS has no
// parent-death signal. The shell ends by itself when either process is gone,
// so a server the cleanup stopped leaves no guard behind.
//
// The script must run in any POSIX shell: on Debian and Ubuntu sh is dash, whose
// kill rejects "kill -TERM -- -pgid" ("Illegal number") but takes
// "kill -s TERM -- -pgid", which bash and macOS's sh take too. The test runs
// it under each shell the machine has.
func guard(shell string, parent, server int) {
	g := exec.Command(shell, "-c", guardScript, "sh", strconv.Itoa(parent), strconv.Itoa(server))
	g.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // not stopped by the test run's own group
	if err := g.Start(); err != nil {
		return // the cleanup still stops the server when the test ends normally
	}
	go g.Wait()
}

// Dir is the directory the server keeps its buckets in, whose files are the
// objects: a test can read every object that was stored.
func (s *Server) Dir() string { return s.dir }

// Bucket makes a bucket, which is a directory of the server's, and returns its name.
func (s *Server) Bucket(t testing.TB, name string) string {
	t.Helper()
	if err := os.Mkdir(filepath.Join(s.dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	return name
}

// installMu keeps two tests in one package from unpacking at once; across
// packages, the rename into place settles it.
var installMu sync.Mutex

// install returns the path of the versitygw binary, downloading it into the
// cache first if needed.
func install(t testing.TB) string {
	t.Helper()
	rel, ok := releases[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		t.Skipf("versitygw %s has no official build for %s/%s", Version, runtime.GOOS, runtime.GOARCH)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cache = filepath.Join(cache, "zoidberg", "versitygw", Version)
	bin := filepath.Join(cache, "versitygw")
	installMu.Lock()
	defer installMu.Unlock()
	if _, err := os.Stat(bin); err == nil {
		return bin
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	tarball, err := download("https://github.com/versity/versitygw/releases/download/v"+Version+"/"+rel.name, rel.sha256)
	if errors.Is(err, errChecksum) {
		t.Fatal(err)
	} else if err != nil {
		t.Skipf("versitygw could not be downloaded (offline?): %v", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(tarball))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	tmp, err := os.CreateTemp(cache, "unpack")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(h.Name) == "versitygw" && h.Typeflag == tar.TypeReg {
			if _, err := io.Copy(tmp, tr); err != nil {
				t.Fatal(err)
			}
			found = true
			break
		}
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("%s has no file versitygw", rel.name)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp.Name(), bin); err != nil {
		t.Fatal(err)
	}
	return bin
}

// errChecksum is a download that doesn't match its pinned checksum: not a
// network failure to skip for, so the test fails.
var errChecksum = errors.New("versitytest: the versitygw download's checksum doesn't match")

// download fetches url and checks it against the SHA-256 sum.
func download(url, sum string) ([]byte, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(body)
	if got := hex.EncodeToString(h[:]); got != sum {
		return nil, fmt.Errorf("%w: %s has SHA-256 %s, want %s", errChecksum, url, got, sum)
	}
	return body, nil
}
