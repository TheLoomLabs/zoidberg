//go:build integration

// Package vaulttest starts throwaway Vault dev servers for integration
// tests, from the official Vault release for this platform: downloaded from
// releases.hashicorp.com on first use, checked against a pinned SHA-256 and
// kept in the user cache directory (zoidberg/vault in os.UserCacheDir).
// Nothing is installed. It is only built with the integration tag:
//
//	go test -tags integration ./...
//
// A dev server keeps everything in memory, listens on 127.0.0.1 only, and has
// a KV version 2 store mounted at secret/.
package vaulttest

import (
	"archive/zip"
	"bytes"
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
	"sync"
	"syscall"
	"testing"
	"time"
)

// Version is the Vault release the tests run against.
const Version = "1.21.2"

// RootToken is the dev server's root token.
const RootToken = "zoidberg-test-root"

// release is the official build for one platform.
type release struct {
	name   string // the zip's file name
	sha256 string
}

// releases are the builds for the platforms that have one, by GOOS/GOARCH.
// The checksums are from vault_<version>_SHA256SUMS on releases.hashicorp.com.
var releases = map[string]release{
	"darwin/arm64": {"vault_" + Version + "_darwin_arm64.zip", "d197adcb303cb527834774e19d6a67abcefb11cc9c57bd42f5bcdd4a1b21be9c"},
	"darwin/amd64": {"vault_" + Version + "_darwin_amd64.zip", "1bb297df6230212764f24df88b3123419c49be6528743cffcaf8d676547634dc"},
	"linux/amd64":  {"vault_" + Version + "_linux_amd64.zip", "d2005a053a2ab75318d395ca8151aef9116fde67f75dc8f43a4fa9def6f3fc9e"},
}

// Server is a running dev server.
type Server struct {
	// Bin is the path of the vault binary.
	Bin string
	// Addr is the server's address, for VAULT_ADDR.
	Addr string
}

// Start starts a dev server on 127.0.0.1 and a free port, stops it when the
// test ends, and returns it. The test is skipped where Vault has no build for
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

	var log bytes.Buffer
	server := exec.Command(bin, "server", "-dev", "-dev-listen-address="+addr, "-dev-root-token-id="+RootToken)
	// A server of its own: nothing from the person's Vault settings.
	server.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	server.Stdout, server.Stderr = &log, &log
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
			t.Errorf("Vault didn't stop within 30s of SIGTERM")
		}
	})

	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/v1/sys/health", nil)
		resp, err := http.DefaultClient.Do(req)
		cancel()
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return &Server{Bin: bin, Addr: "http://" + addr}
			}
		}
		select {
		case werr := <-exited:
			exited <- werr // for the cleanup
			t.Fatalf("Vault exited: %v\n%s", werr, log.String())
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("Vault didn't answer within 60s: %v\n%s", err, log.String())
		}
	}
}

// Env is the environment that points the vault CLI at the server with token
// (RootToken, or a token the test made), and at nothing else of the
// person's: no token file, no namespace. Each entry is NAME=value.
func (s *Server) Env(token string) []string {
	return []string{"VAULT_ADDR=" + s.Addr, "VAULT_TOKEN=" + token}
}

// Run runs the vault CLI against the server as the holder of token, with
// stdin as input, and fails the test if it fails. It returns what the CLI
// printed.
func (s *Server) Run(t testing.TB, token, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(s.Bin, args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, s.Env(token)...)
	if stdin != "" {
		cmd.Stdin = bytes.NewBufferString(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("vault %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// installMu keeps two tests in one package from unpacking at once; across
// packages, the rename into place settles it.
var installMu sync.Mutex

// install returns the path of the vault binary, downloading it into the
// cache first if needed.
func install(t testing.TB) string {
	t.Helper()
	rel, ok := releases[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		t.Skipf("Vault %s has no official build for %s/%s", Version, runtime.GOOS, runtime.GOARCH)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cache = filepath.Join(cache, "zoidberg", "vault", Version)
	bin := filepath.Join(cache, "vault")
	installMu.Lock()
	defer installMu.Unlock()
	if _, err := os.Stat(bin); err == nil {
		return bin
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	zipped, err := download("https://releases.hashicorp.com/vault/"+Version+"/"+rel.name, rel.sha256)
	if errors.Is(err, errChecksum) {
		t.Fatal(err)
	} else if err != nil {
		t.Skipf("Vault could not be downloaded (offline?): %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		t.Fatal(err)
	}
	var f *zip.File
	for _, zf := range zr.File {
		if zf.Name == "vault" {
			f = zf
		}
	}
	if f == nil {
		t.Fatalf("%s has no file vault", rel.name)
	}
	rc, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	tmp, err := os.CreateTemp(cache, "unpack")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, rc); err != nil {
		tmp.Close()
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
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
var errChecksum = errors.New("vaulttest: the Vault download's checksum doesn't match")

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
