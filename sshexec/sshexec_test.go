package sshexec

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/limit"
	"github.com/TheLoomLabs/zoidberg/secret"
)

// server is an SSH server on 127.0.0.1 that runs each exec request with the
// local sh. Commands still running when their session closes are killed
// and counted.
type server struct {
	addr     string
	hostKey  ssh.Signer
	accepted atomic.Int32
	killed   atomic.Int32
	// stall, when set, never answers a request to open a session.
	stall atomic.Bool
}

func newServer(t *testing.T, authorized ...ssh.PublicKey) *server {
	t.Helper()
	return newServerWithHostKeys(t, []ssh.Signer{newSigner(t)}, authorized...)
}

// newServerWithHostKeys starts a server that offers every key in hostKeys;
// s.hostKey is the first.
func newServerWithHostKeys(t *testing.T, hostKeys []ssh.Signer, authorized ...ssh.PublicKey) *server {
	t.Helper()
	s := &server{hostKey: hostKeys[0]}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		for _, a := range authorized {
			if bytes.Equal(a.Marshal(), key.Marshal()) {
				return nil, nil
			}
		}
		return nil, errors.New("key not authorized")
	}}
	for _, k := range hostKeys {
		config.AddHostKey(k)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s.addr = ln.Addr().String()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.accepted.Add(1)
			go s.serve(conn, config)
		}
	}()
	return s
}

func (s *server) serve(conn net.Conn, config *ssh.ServerConfig) {
	defer conn.Close()
	_, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if s.stall.Load() {
			continue // never accept or reject
		}
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.session(ch, reqs)
	}
}

func (s *server) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	var cmd *exec.Cmd
	var done chan struct{} // nil until a command starts
	for {
		select {
		case req, ok := <-reqs:
			if !ok { // the client closed the session
				if cmd != nil {
					select {
					case <-done:
					default:
						cmd.Process.Kill()
						s.killed.Add(1)
					}
				}
				return
			}
			if req.Type != "exec" || cmd != nil {
				req.Reply(false, nil)
				continue
			}
			var p struct{ Command string }
			if err := ssh.Unmarshal(req.Payload, &p); err != nil {
				req.Reply(false, nil)
				continue
			}
			cmd = exec.Command("sh", "-c", p.Command)
			cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
			err := cmd.Start()
			req.Reply(err == nil, nil)
			if err != nil {
				return
			}
			done = make(chan struct{})
			go func() { cmd.Wait(); close(done) }()
		case <-done:
			status := struct{ Status uint32 }{uint32(cmd.ProcessState.ExitCode())}
			ch.SendRequest("exit-status", false, ssh.Marshal(&status))
			return
		}
	}
}

// knownHosts writes a known_hosts file naming key for addr.
func knownHosts(t *testing.T, addr string, key ssh.PublicKey) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(addr)}, key)
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	signer, err := ssh.NewSignerFromKey(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func publicKey(t *testing.T, key ed25519.PrivateKey) ssh.PublicKey {
	t.Helper()
	pub, err := ssh.NewPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// startAgent serves an ssh-agent holding keys and points SSH_AUTH_SOCK at it.
func startAgent(t *testing.T, keys ...ed25519.PrivateKey) {
	t.Helper()
	keyring := agent.NewKeyring()
	for _, k := range keys {
		if err := keyring.Add(agent.AddedKey{PrivateKey: k}); err != nil {
			t.Fatal(err)
		}
	}
	// A unix socket path must be short: t.TempDir's can be too long on macOS.
	dir, err := os.MkdirTemp("", "agent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { agent.ServeAgent(keyring, conn); conn.Close() }()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sock)
}

// noAgent makes sure the tests never use the agent of whoever runs them.
func noAgent(t *testing.T) { t.Setenv("SSH_AUTH_SOCK", "") }

// writeKey writes key to a file, encrypted when passphrase isn't empty.
func writeKey(t *testing.T, key ed25519.PrivateKey, passphrase string) string {
	t.Helper()
	var block *pem.Block
	var err error
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(key, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunWithAgent(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })

	out, _, err := c.Run(t.Context(), "echo hello")
	if err != nil || string(out) != "hello\n" {
		t.Fatalf("Run = %q, %v", out, err)
	}
	_, stderr, err := c.Run(t.Context(), "echo oops >&2; exit 3")
	exit, ok := errors.AsType[*ExitError](err)
	if !ok || exit.Code != 3 || string(stderr) != "oops\n" || !strings.Contains(err.Error(), "exit status 3: oops") {
		t.Errorf("non-zero exit: %v, stderr %q", err, stderr)
	}
	if n := srv.accepted.Load(); n != 1 {
		t.Errorf("connected %d times, want 1 (the connection is reused)", n)
	}
}

func TestKeyFile(t *testing.T) {
	noAgent(t)
	key := newKey(t)
	srv := newServer(t, publicKey(t, key))
	hosts := knownHosts(t, srv.addr, srv.hostKey.PublicKey())
	run := func(c *Client) error {
		t.Helper()
		c.Addr, c.User, c.KnownHosts = srv.addr, "ops", hosts
		defer c.Close()
		_, _, err := c.Run(t.Context(), "true")
		return err
	}

	if err := run(&Client{KeyFile: writeKey(t, key, "")}); err != nil {
		t.Errorf("plain key: %v", err)
	}
	encrypted := writeKey(t, key, "correct horse")
	if err := run(&Client{KeyFile: encrypted, PassphraseRef: "env:PASS", Secrets: secret.Fake{"env:PASS": "correct horse"}}); err != nil {
		t.Errorf("encrypted key: %v", err)
	}
	err := run(&Client{KeyFile: encrypted, PassphraseRef: "env:PASS", Secrets: secret.Fake{"env:PASS": "wrong battery"}})
	if err == nil || !strings.Contains(err.Error(), "wrong passphrase") || strings.Contains(err.Error(), "battery") {
		t.Errorf("wrong passphrase: %v", err)
	}
	if err := run(&Client{KeyFile: encrypted}); err == nil || !strings.Contains(err.Error(), "is encrypted; set PassphraseRef") {
		t.Errorf("no passphrase: %v", err)
	}
}

// TestAgentFirst: when the agent's key works, the key file's passphrase is
// never resolved.
func TestAgentFirst(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	never := resolverFunc(func(_ context.Context, ref string) (string, error) {
		t.Errorf("resolved %s", ref)
		return "", errors.New("not here")
	})
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey()),
		KeyFile: writeKey(t, newKey(t), "pw"), PassphraseRef: "env:PASS", Secrets: never}
	t.Cleanup(func() { c.Close() })
	if _, _, err := c.Run(t.Context(), "true"); err != nil {
		t.Error(err)
	}
}

func TestHostKeys(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	tests := []struct{ name, knownHosts, want string }{
		{"unknown", knownHosts(t, "127.0.0.1:1", srv.hostKey.PublicKey()), "unknown host key"},
		{"empty file", emptyFile(t), "unknown host key"},
		{"changed", knownHosts(t, srv.addr, newSigner(t).PublicKey()), "host key CHANGED"},
		{"missing file", filepath.Join(t.TempDir(), "nope"), "read known_hosts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{Addr: srv.addr, User: "ops", KnownHosts: tt.knownHosts}
			_, _, err := c.Run(t.Context(), "true")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestHostKeyTypes: a server with several host keys is accepted when
// known_hosts has any one of them, whatever type x/crypto would prefer, and
// a key of the same type with different bytes is still reported CHANGED.
func TestHostKeyTypes(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	ed, ec, rsaKey := newSigner(t), signerFor(t, mustECDSA(t)), signerFor(t, mustRSA(t))
	srv := newServerWithHostKeys(t, []ssh.Signer{ed, ec, rsaKey}, publicKey(t, key))
	tests := []struct {
		name  string
		known ssh.PublicKey
		want  string // "" for success
	}{
		{"only ed25519 on file", ed.PublicKey(), ""},
		{"only ecdsa on file", ec.PublicKey(), ""},
		{"only rsa on file", rsaKey.PublicKey(), ""},
		{"different ed25519", newSigner(t).PublicKey(), "host key CHANGED"},
		{"different ecdsa", signerFor(t, mustECDSA(t)).PublicKey(), "host key CHANGED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, tt.known)}
			defer c.Close()
			_, _, err := c.Run(t.Context(), "true")
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("err = %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func mustECDSA(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func mustRSA(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func signerFor(t *testing.T, key any) ssh.Signer {
	t.Helper()
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func emptyFile(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestDefaultKnownHosts reads ~/.ssh/known_hosts, with HOME pointed at a
// temporary directory.
func TestDefaultKnownHosts(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	line := knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, srv.hostKey.PublicKey())
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{Addr: srv.addr, User: "ops"}
	t.Cleanup(func() { c.Close() })
	if _, _, err := c.Run(t.Context(), "true"); err != nil {
		t.Error(err)
	}
}

func TestRefusedKeys(t *testing.T) {
	startAgent(t, newKey(t))
	srv := newServer(t) // authorizes nothing
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	_, _, err := c.Run(t.Context(), "true")
	if err == nil || !strings.Contains(err.Error(), "the server refused every key") {
		t.Errorf("err = %v", err)
	}
}

func TestCancel(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, _, err := c.Run(ctx, "exec sleep 10")
	if !errors.Is(err, context.Canceled) || time.Since(start) > 3*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
	deadline := time.Now().Add(3 * time.Second)
	for srv.killed.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.killed.Load() != 1 {
		t.Error("the remote command was still running after its session closed")
	}
	// The connection still works for the next run.
	if out, _, err := c.Run(t.Context(), "echo again"); err != nil || string(out) != "again\n" {
		t.Errorf("after cancel: %q, %v", out, err)
	}
}

// TestQuote runs hostile arguments through a real remote shell and checks
// they arrive as they were, and that none of them ran as code.
func TestQuote(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })
	marker := filepath.Join(t.TempDir(), "pwned")
	args := []string{
		"plain", "two words", "", "'", "''", `"`, `\`, `\'`, "$HOME", "${HOME}", "$(touch " + marker + ")",
		"`touch " + marker + "`", "; touch " + marker, "| touch " + marker, "&& touch " + marker, "*", "~",
		"line\nbreak", "tab\there", "-n", "--", "it's", "é ünï", "#comment", "a'b\"c$d`e\\f",
	}
	out, _, err := c.Run(t.Context(), "printf '%s\\0' "+Quote(args...))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(got) != len(args) {
		t.Fatalf("got %d arguments, want %d: %q", len(got), len(args), got)
	}
	for i := range args {
		if got[i] != args[i] {
			t.Errorf("argument %d: got %q, want %q", i, got[i], args[i])
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("an argument ran as shell code")
	}
}

func TestStep(t *testing.T) {
	fake := &Fake{Func: func(cmd string) ([]byte, []byte, error) {
		if strings.HasPrefix(cmd, "'test'") {
			return nil, nil, &ExitError{Code: 1}
		}
		return []byte("restarted\n"), nil, nil
	}}
	s := &Step{StepName: "restart", CheckCommand: Quote("test", "-f", "/run/ok"), ApplyCommand: Quote("systemctl", "restart", "app"), Exec: fake}
	if done, err := s.Check(t.Context(), nil); done || err != nil {
		t.Errorf("Check = %v, %v", done, err)
	}
	var out bytes.Buffer
	if err := s.Apply(t.Context(), &engine.Env{Out: &out}); err != nil || out.String() != "restarted\n" {
		t.Errorf("Apply: %v, %q", err, out.String())
	}
	if calls := fake.Calls(); len(calls) != 2 || calls[1] != "'systemctl' 'restart' 'app'" {
		t.Errorf("calls = %q", calls)
	}
	// Any error other than an exit status fails the check.
	failing := &Step{CheckCommand: "true", Exec: &Fake{Func: func(string) ([]byte, []byte, error) { return nil, nil, errors.New("host key CHANGED") }}}
	if _, err := failing.Check(t.Context(), nil); err == nil {
		t.Error("a connection error counted as not done")
	}
	if done, err := (&Step{Exec: &Fake{}}).Check(t.Context(), nil); done || err != nil {
		t.Errorf("no check: %v, %v", done, err)
	}
}

func TestConcurrentRuns(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			if out, _, err := c.Run(t.Context(), Quote("echo", string(rune('a'+i)))); err != nil || len(out) != 2 {
				t.Errorf("run %d: %q, %v", i, out, err)
			}
		})
	}
	wg.Wait()
	if n := srv.accepted.Load(); n != 1 {
		t.Errorf("connected %d times, want 1", n)
	}
}

// countingResolver resolves every reference to value and counts calls.
type countingResolver struct {
	value string
	calls atomic.Int32
}

func (r *countingResolver) Resolve(context.Context, string) (string, error) {
	r.calls.Add(1)
	return r.value, nil
}

// TestAgentRefusedThenKeyFile: an agent holding only a key the server
// refuses (the usual macOS case) falls through to KeyFile. Its passphrase
// is resolved once, when the server has accepted the key.
func TestAgentRefusedThenKeyFile(t *testing.T) {
	good := newKey(t)
	startAgent(t, newKey(t)) // a key the server refuses
	srv := newServer(t, publicKey(t, good))
	pass := &countingResolver{value: "correct horse"}
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey()),
		KeyFile: writeKey(t, good, "correct horse"), PassphraseRef: "env:PASS", Secrets: pass}
	defer c.Close()
	if _, _, err := c.Run(t.Context(), "true"); err != nil {
		t.Fatal(err)
	}
	if n := pass.calls.Load(); n != 1 {
		t.Errorf("passphrase resolved %d times, want 1", n)
	}

	// An empty agent works the same way.
	startAgent(t)
	c2 := &Client{Addr: srv.addr, User: "ops", KnownHosts: c.KnownHosts, KeyFile: writeKey(t, good, "")}
	defer c2.Close()
	if _, _, err := c2.Run(t.Context(), "true"); err != nil {
		t.Errorf("empty agent: %v", err)
	}
}

// TestRefusedKeyFileNotDecrypted: when the server refuses the key file's
// key too, its passphrase is never resolved.
func TestRefusedKeyFileNotDecrypted(t *testing.T) {
	startAgent(t, newKey(t))
	srv := newServer(t, publicKey(t, newKey(t))) // accepts neither key
	pass := &countingResolver{value: "pw"}
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey()),
		KeyFile: writeKey(t, newKey(t), "pw"), PassphraseRef: "env:PASS", Secrets: pass}
	_, _, err := c.Run(t.Context(), "true")
	if err == nil || !strings.Contains(err.Error(), "the server refused every key") {
		t.Errorf("err = %v", err)
	}
	if n := pass.calls.Load(); n != 0 {
		t.Errorf("passphrase resolved %d times, want 0", n)
	}
	// A missing key file is named in the error.
	noAgent(t)
	missing := &Client{Addr: srv.addr, User: "ops", KnownHosts: c.KnownHosts, KeyFile: filepath.Join(t.TempDir(), "nope")}
	if _, _, err := missing.Run(t.Context(), "true"); err == nil || !strings.Contains(err.Error(), "key file: open") {
		t.Errorf("missing key file: %v", err)
	}
}

// within runs f and fails the test at once if it takes longer than d, so a
// regression that blocks shows up as a failure rather than a hung run.
func within(t *testing.T, d time.Duration, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		t.Fatalf("still running after %v", d)
		return nil
	}
}

// blackHole accepts TCP connections and never says anything.
func blackHole(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	return ln.Addr().String()
}

func TestHandshakeTimeout(t *testing.T) {
	noAgent(t)
	addr := blackHole(t)
	c := &Client{Addr: addr, User: "ops", KnownHosts: emptyFile(t), DialTimeout: 300 * time.Millisecond}
	start := time.Now()
	err := within(t, 5*time.Second, func() error { _, _, err := c.Run(context.Background(), "true"); return err })
	if err == nil || !strings.Contains(err.Error(), "no SSH handshake within 300ms") || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

// TestStalledSession: a connection that stops answering doesn't hold Run
// past its context, and the next Run reconnects.
func TestStalledSession(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })
	if _, _, err := c.Run(t.Context(), "true"); err != nil {
		t.Fatal(err)
	}
	srv.stall.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := within(t, 5*time.Second, func() error { _, _, err := c.Run(ctx, "true"); return err })
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Errorf("stalled: err = %v after %v", err, time.Since(start))
	}
	srv.stall.Store(false)
	if _, _, err := c.Run(t.Context(), "true"); err != nil || srv.accepted.Load() != 2 {
		t.Errorf("after the stall: %v, %d connections (want a new one)", err, srv.accepted.Load())
	}
}

// TestNoLockDuringHandshake: while one Run waits on a slow handshake,
// another Run gives up when its own context ends, and Close doesn't wait.
func TestNoLockDuringHandshake(t *testing.T) {
	noAgent(t)
	c := &Client{Addr: blackHole(t), User: "ops", KnownHosts: emptyFile(t), DialTimeout: 2 * time.Second}
	first := make(chan error, 1)
	go func() {
		_, _, err := c.Run(context.Background(), "true")
		first <- err
	}()
	time.Sleep(100 * time.Millisecond) // let the first Run start dialing

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := c.Run(ctx, "true"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Errorf("second Run: err = %v after %v", err, time.Since(start))
	}
	start = time.Now()
	c.Close()
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("Close took %v", d)
	}
	if err := <-first; err == nil || !strings.Contains(err.Error(), "no SSH handshake") {
		t.Errorf("first Run: %v", err)
	}
}

// TestCancelledRunSparesOthers: a Run whose context is already done, or
// ends right away, must not touch the shared connection when the server is
// healthy: a long command on the same Client finishes.
func TestCancelledRunSparesOthers(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })
	long := make(chan error, 1)
	go func() {
		out, _, err := c.Run(t.Context(), "sleep 1; echo ok")
		if err == nil && string(out) != "ok\n" {
			err = errors.New("output " + string(out))
		}
		long <- err
	}()
	time.Sleep(200 * time.Millisecond) // the long command is running

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	past, cancel2 := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel2()
	for _, ctx := range []context.Context{cancelled, past} {
		if _, _, err := c.Run(ctx, "true"); err == nil {
			t.Error("a Run with a done context succeeded")
		}
	}
	for range 10 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		c.Run(ctx, "true")
		cancel()
	}
	if err := <-long; err != nil {
		t.Errorf("the long command: %v", err)
	}
	if n := srv.accepted.Load(); n != 1 {
		t.Errorf("connected %d times, want 1", n)
	}
}

func TestExitErrorMessageLimit(t *testing.T) {
	e := &ExitError{Host: "h", Command: "c", Code: 1, Stderr: []byte(strings.Repeat("e", 5000))}
	if msg := e.Error(); len(msg) > 600 || !strings.HasSuffix(msg, "...") {
		t.Errorf("message is %d bytes", len(msg))
	}
}

func TestOutputLimit(t *testing.T) {
	key := newKey(t)
	startAgent(t, key)
	srv := newServer(t, publicKey(t, key))
	c := &Client{Addr: srv.addr, User: "ops", KnownHosts: knownHosts(t, srv.addr, srv.hostKey.PublicKey())}
	t.Cleanup(func() { c.Close() })
	out, stderr, err := c.Run(t.Context(), "head -c 3000000 /dev/zero; head -c 3000000 /dev/zero >&2")
	if err != nil || len(out) != limit.Max || len(stderr) != limit.Max {
		t.Errorf("err = %v, stdout %d bytes, stderr %d bytes; want %d each", err, len(out), len(stderr), limit.Max)
	}
}

func TestStepWithoutExec(t *testing.T) {
	s := &Step{CheckCommand: "true", ApplyCommand: "true"}
	if _, err := s.Check(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "no Exec") {
		t.Errorf("Check: %v", err)
	}
	if err := s.Apply(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "no Exec") {
		t.Errorf("Apply: %v", err)
	}
}

type resolverFunc func(context.Context, string) (string, error)

func (f resolverFunc) Resolve(ctx context.Context, ref string) (string, error) { return f(ctx, ref) }
