// Package sshexec runs commands on remote hosts over SSH for process steps.
//
// SSH runs a command as one string, through the remote user's shell. Build
// that string with Quote, which quotes each argument for a POSIX shell, so
// that a value such as a file name can't run as shell code:
//
//	client.Run(ctx, sshexec.Quote("systemctl", "restart", unit))
//
// Host keys are checked against known_hosts. An unknown or changed key is an
// error; sshexec never adds or accepts a key on its own. It authenticates
// with the keys in ssh-agent (SSH_AUTH_SOCK) first, then with a key file,
// whose passphrase can come from a secret reference.
package sshexec

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/limit"
	"github.com/TheLoomLabs/zoidberg/secret"
)

// Executor runs one command on a host and returns its output. A command
// that runs but exits non-zero returns an *ExitError.
type Executor interface {
	Run(ctx context.Context, command string) (stdout, stderr []byte, err error)
}

// ExitError reports a remote command that exited with a non-zero status.
type ExitError struct {
	Host, Command string
	Code          int
	Stderr        []byte
}

// Error shows at most the first 512 bytes of Stderr; the field has the rest.
func (e *ExitError) Error() string {
	msg := fmt.Sprintf("%s: %s: exit status %d", e.Host, e.Command, e.Code)
	if s := strings.TrimSpace(string(e.Stderr)); s != "" {
		if len(s) > 512 {
			s = s[:512] + "..."
		}
		msg += ": " + s
	}
	return msg
}

// Quote returns args as one command line for a POSIX shell, each argument
// in single quotes, so the remote shell passes them to the command as they
// are. Use it for every argument that isn't a fixed word.
func Quote(args ...string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// Client runs commands on one host. It connects on the first Run and keeps
// the connection for later ones; Close closes it.
//
// The command and the remote stderr appear in errors, and so in the audit
// log: don't put secrets in commands.
//
// Runs may share a Client across goroutines. A Run cancelled while the
// server doesn't answer for a second gives up the shared connection, which
// ends the other runs on it too.
type Client struct {
	// Addr is host or host:port; the port defaults to 22.
	Addr string
	User string
	// KnownHosts is the known_hosts file to check host keys against.
	// Empty means ~/.ssh/known_hosts.
	KnownHosts string
	// KeyFile is a private key to offer after the agent's keys. Servers
	// allow a few attempts (OpenSSH: 6), so an agent holding many other
	// keys can use them up before KeyFile is offered.
	KeyFile string
	// PassphraseRef is a secret reference for KeyFile's passphrase. It is
	// resolved only if the key is encrypted and the server accepts it.
	PassphraseRef string
	// Secrets resolves PassphraseRef. Nil means &secret.Local{}.
	Secrets secret.Resolver
	// DialTimeout bounds connecting and the SSH handshake, which includes
	// resolving PassphraseRef: allow for a secret source that may wait on a
	// person. Zero means 15s.
	DialTimeout time.Duration

	mu      sync.Mutex
	conn    *ssh.Client
	dialing chan struct{} // closed when the dial in progress ends
}

// Run runs command through the remote shell and returns at most the first
// 1 MiB of each of its stdout and stderr. Cancelling ctx closes the session,
// which ends the command on servers that stop a command when its session
// closes, as OpenSSH does.
func (c *Client) Run(ctx context.Context, command string) ([]byte, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("%s: %s: %w", c.Addr, command, err)
	}
	conn, err := c.connect(ctx)
	if err != nil {
		return nil, nil, err
	}
	session, err := c.newSession(ctx, conn)
	if err != nil && ctx.Err() == nil {
		// The connection may have dropped since the last run: try once more.
		c.drop(conn)
		if conn, err = c.connect(ctx); err != nil {
			return nil, nil, err
		}
		session, err = c.newSession(ctx, conn)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: open session: %w", c.Addr, err)
	}
	defer session.Close()

	stdout, stderr := &limit.Writer{}, &limit.Writer{}
	session.Stdout, session.Stderr = stdout, stderr
	if err := session.Start(command); err != nil {
		return nil, nil, fmt.Errorf("%s: start %s: %w", c.Addr, command, err)
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = session.Signal(ssh.SIGKILL) // most servers ignore it; closing is what counts
		session.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			// The server doesn't answer: give up on the connection.
			c.drop(conn)
			<-done
		}
		return stdout.Bytes(), stderr.Bytes(), fmt.Errorf("%s: %s: %w", c.Addr, command, ctx.Err())
	}
	out, errOut := stdout.Bytes(), stderr.Bytes()
	if exit, ok := errors.AsType[*ssh.ExitError](err); ok {
		return out, errOut, &ExitError{Host: c.Addr, Command: command, Code: exit.ExitStatus(), Stderr: errOut}
	}
	if err != nil {
		return out, errOut, fmt.Errorf("%s: %s: %w", c.Addr, command, err)
	}
	return out, errOut, nil
}

// newSession opens a session. When ctx ends first it waits a second for the
// server, and gives up on the connection only if the server still hasn't
// answered: a link that died silently would otherwise block until the OS
// noticed, while a live connection is shared with other runs.
func (c *Client) newSession(ctx context.Context, conn *ssh.Client) (*ssh.Session, error) {
	type result struct {
		session *ssh.Session
		err     error
	}
	ch := make(chan result, 1)
	go func() {
		s, err := conn.NewSession()
		ch <- result{s, err}
	}()
	select {
	case r := <-ch:
		return r.session, r.err
	case <-ctx.Done():
	}
	select {
	case r := <-ch:
		if r.session != nil {
			r.session.Close()
		}
	case <-time.After(time.Second):
		c.drop(conn) // unblocks NewSession
		go func() {
			if r := <-ch; r.session != nil {
				r.session.Close()
			}
		}()
	}
	return nil, ctx.Err()
}

// Close closes the connection, if there is one.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

func (c *Client) drop(conn *ssh.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn.Close()
	if c.conn == conn {
		c.conn = nil
	}
}

// connect returns the connection, dialing it if there is none. Only one
// caller dials at a time, without holding mu, and the others wait for it
// or for their own ctx.
func (c *Client) connect(ctx context.Context) (*ssh.Client, error) {
	for {
		c.mu.Lock()
		if c.conn != nil {
			conn := c.conn
			c.mu.Unlock()
			return conn, nil
		}
		if wait := c.dialing; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue // connected, or failed: look again
			case <-ctx.Done():
				return nil, fmt.Errorf("connect to %s: %w", c.Addr, ctx.Err())
			}
		}
		c.dialing = make(chan struct{})
		c.mu.Unlock()

		conn, err := c.dial(ctx)

		c.mu.Lock()
		if err == nil {
			c.conn = conn
		}
		close(c.dialing)
		c.dialing = nil
		c.mu.Unlock()
		return conn, err
	}
}

func (c *Client) dial(ctx context.Context) (*ssh.Client, error) {
	addr := c.Addr
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "22")
	}
	knownHostsFile := c.KnownHosts
	if knownHostsFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find known_hosts: %w", err)
		}
		knownHostsFile = filepath.Join(home, ".ssh", "known_hosts")
	}
	hostKeys, err := knownhosts.New(knownHostsFile)
	if err != nil {
		return nil, fmt.Errorf("read known_hosts: %w", err)
	}

	auth := &keys{client: c, ctx: ctx}
	defer auth.close()
	timeout := cmp.Or(c.DialTimeout, 15*time.Second)
	config := &ssh.ClientConfig{
		User:            c.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeysCallback(auth.signers)},
		HostKeyCallback: hostKeys,
		Timeout:         timeout,
	}

	dialer := net.Dialer{Timeout: timeout}
	netConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", c.Addr, err)
	}
	// Ask only for the key types known_hosts has for this host. Otherwise
	// the server may present a type we have no line for (x/crypto prefers
	// ECDSA, OpenSSH records Ed25519), and a correct host looks CHANGED.
	config.HostKeyAlgorithms = knownAlgorithms(hostKeys, addr, netConn.RemoteAddr())
	// Bound the handshake, and stop it if ctx ends first.
	netConn.SetDeadline(time.Now().Add(timeout))
	stop := context.AfterFunc(ctx, func() { netConn.Close() })
	sshConn, chans, reqs, err := ssh.NewClientConn(netConn, addr, config)
	stop()
	if err != nil {
		netConn.Close()
		return nil, c.connectError(ctx, knownHostsFile, auth.keyFileErr, err)
	}
	netConn.SetDeadline(time.Time{})
	return ssh.NewClient(sshConn, chans, reqs), nil
}

func (c *Client) connectError(ctx context.Context, knownHostsFile string, keyFileErr, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("connect to %s: %w", c.Addr, ctx.Err())
	}
	if keyErr, ok := errors.AsType[*knownhosts.KeyError](err); ok {
		if len(keyErr.Want) == 0 {
			return fmt.Errorf("%s: unknown host key: %s has no entry for this host; check the key and add it there", c.Addr, knownHostsFile)
		}
		return fmt.Errorf("%s: host key CHANGED: it doesn't match %s:%d; the host may have been reinstalled, or someone may be intercepting the connection", c.Addr, keyErr.Want[0].Filename, keyErr.Want[0].Line)
	}
	if keyFileErr != nil {
		return fmt.Errorf("%s: %w", c.Addr, keyFileErr)
	}
	if strings.Contains(err.Error(), "unable to authenticate") {
		return fmt.Errorf("%s: the server refused every key (from ssh-agent and %s): %w", c.Addr, cmp.Or(c.KeyFile, "no key file"), err)
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("connect to %s: no SSH handshake within %v", c.Addr, cmp.Or(c.DialTimeout, 15*time.Second))
	}
	return fmt.Errorf("connect to %s: %w", c.Addr, err)
}

// keys gives the handshake the agent's keys, then KeyFile's. It is one
// auth method on purpose: x/crypto tries each method name once, so a
// second "publickey" method would never run after the agent's keys were
// refused.
type keys struct {
	client     *Client
	ctx        context.Context
	agentConn  net.Conn
	keyFileErr error // why KeyFile couldn't be used, for the error message
}

func (k *keys) close() {
	if k.agentConn != nil {
		k.agentConn.Close()
	}
}

func (k *keys) signers() ([]ssh.Signer, error) {
	var signers []ssh.Signer
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			k.agentConn = conn
			if s, err := agent.NewClient(conn).Signers(); err == nil {
				signers = append(signers, s...)
			}
		}
	}
	if k.client.KeyFile != "" {
		s, err := k.client.keyFileSigner(k.ctx)
		if err != nil {
			k.keyFileErr = err
		} else {
			signers = append(signers, s)
		}
	}
	return signers, nil
}

// keyFileSigner reads KeyFile. An encrypted key's public part is readable
// without the passphrase, so the server is asked about it first, and the
// passphrase is resolved only when the server accepts the key and it must
// sign.
func (c *Client) keyFileSigner(ctx context.Context) (ssh.Signer, error) {
	pem, err := os.ReadFile(c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(pem)
	missing, encrypted := errors.AsType[*ssh.PassphraseMissingError](err)
	switch {
	case !encrypted && err != nil:
		return nil, fmt.Errorf("key file %s: %w", c.KeyFile, err)
	case !encrypted:
		return signer, nil
	case c.PassphraseRef == "":
		return nil, fmt.Errorf("key file %s is encrypted; set PassphraseRef", c.KeyFile)
	case missing.PublicKey == nil:
		return nil, fmt.Errorf("key file %s: its public key can't be read without the passphrase", c.KeyFile)
	}
	return &lazySigner{pub: missing.PublicKey, load: func() (ssh.Signer, error) {
		resolver := c.Secrets
		if resolver == nil {
			resolver = &secret.Local{}
		}
		passphrase, err := resolver.Resolve(ctx, c.PassphraseRef)
		if err != nil {
			return nil, fmt.Errorf("key file %s passphrase: %w", c.KeyFile, err)
		}
		signer, err := ssh.ParsePrivateKeyWithPassphrase(pem, []byte(passphrase))
		if err != nil {
			// Don't wrap: say nothing about the passphrase's value.
			return nil, fmt.Errorf("key file %s: wrong passphrase or unreadable key", c.KeyFile)
		}
		return signer, nil
	}}, nil
}

// lazySigner offers a public key and decrypts the private key only to sign.
type lazySigner struct {
	pub    ssh.PublicKey
	load   func() (ssh.Signer, error)
	once   sync.Once
	signer ssh.Signer
	err    error
}

func (l *lazySigner) PublicKey() ssh.PublicKey { return l.pub }

func (l *lazySigner) loaded() (ssh.Signer, error) {
	l.once.Do(func() { l.signer, l.err = l.load() })
	return l.signer, l.err
}

func (l *lazySigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	s, err := l.loaded()
	if err != nil {
		return nil, err
	}
	return s.Sign(r, data)
}

// SignWithAlgorithm lets an RSA key sign with rsa-sha2-256 or -512.
func (l *lazySigner) SignWithAlgorithm(r io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	s, err := l.loaded()
	if err != nil {
		return nil, err
	}
	as, ok := s.(ssh.AlgorithmSigner)
	if !ok {
		return nil, fmt.Errorf("key can't sign with %s", algorithm)
	}
	return as.SignWithAlgorithm(r, data, algorithm)
}

// knownAlgorithms returns the host key algorithms for the key types that
// known_hosts lists for addr, or nil (x/crypto's defaults) when it lists
// none, so that an unknown host still reports an unknown key.
func knownAlgorithms(hostKeys ssh.HostKeyCallback, addr string, remote net.Addr) []string {
	// A fresh key is in no file, so the check fails and lists what is.
	_, probe, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}
	signer, err := ssh.NewSignerFromKey(probe)
	if err != nil {
		return nil
	}
	keyErr, ok := errors.AsType[*knownhosts.KeyError](hostKeys(addr, remote, signer.PublicKey()))
	if !ok {
		return nil
	}
	var algorithms []string
	for _, k := range keyErr.Want {
		switch t := k.Key.Type(); t {
		case ssh.KeyAlgoRSA:
			// An RSA key signs with any of these.
			algorithms = append(algorithms, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
		default:
			algorithms = append(algorithms, t)
		}
	}
	slices.Sort(algorithms)
	return slices.Compact(algorithms)
}

// Fake records commands and answers them with Func, for tests. A nil Func
// makes every command succeed with no output.
type Fake struct {
	Func func(command string) (stdout, stderr []byte, err error)

	mu    sync.Mutex
	calls []string
}

func (f *Fake) Run(_ context.Context, command string) ([]byte, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, command)
	f.mu.Unlock()
	if f.Func == nil {
		return nil, nil, nil
	}
	return f.Func(command)
}

// Calls returns every command run so far, in order.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Step is an engine.Step made of two remote commands.
//
// Check runs CheckCommand: exit 0 means done, a non-zero exit means not
// done, and any other error (for example a refused host key) fails the
// step. An empty CheckCommand means never done. Apply runs ApplyCommand and
// writes its stdout to env.Out. Build both with Quote.
type Step struct {
	StepName     string
	CheckCommand string
	ApplyCommand string
	// Exec runs the commands, usually a *Client for the host.
	Exec Executor
}

var errNoExec = errors.New("no Exec: set the Step's Exec, usually to a *Client")

func init() {
	engine.RegisterLinter(func(s engine.Step) ([]engine.Finding, bool) {
		if st, ok := s.(*Step); ok { // this exact type, not one that embeds it
			return st.lint(), true
		}
		return nil, false
	})
}

// lint says what is wrong with how the step is written: no check, so apply
// runs every time, or a check that is the apply.
func (s *Step) lint() []engine.Finding {
	switch {
	case strings.TrimSpace(s.CheckCommand) == "":
		return []engine.Finding{{Rule: engine.RuleNoCheck, Message: "CheckCommand is empty, so the apply runs on every run and a dry run can't tell whether it would change anything"}}
	case strings.TrimSpace(s.CheckCommand) == strings.TrimSpace(s.ApplyCommand):
		return []engine.Finding{{Rule: engine.RuleCheckIsApply, Message: "CheckCommand is the same command as ApplyCommand, so the check makes the change"}}
	}
	return nil
}

func (s *Step) Name() string { return s.StepName }

// Doc returns the host, when Exec is a *Client, and the check and apply
// commands, for docs.
func (s *Step) Doc() string {
	var lines []string
	if c, ok := s.Exec.(*Client); ok {
		host := c.Addr
		if c.User != "" {
			host = c.User + "@" + host
		}
		lines = append(lines, "on: "+host)
		if c.PassphraseRef != "" {
			lines = append(lines, "secret: the key's passphrase from "+c.PassphraseRef)
		}
	}
	check := s.CheckCommand
	if check == "" {
		check = "none, so apply always runs"
	}
	return strings.Join(append(lines, "check: "+check, "apply: "+s.ApplyCommand), "\n")
}

func (s *Step) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	if s.CheckCommand == "" {
		return false, nil
	}
	if s.Exec == nil {
		return false, errNoExec
	}
	_, _, err := s.Exec.Run(ctx, s.CheckCommand)
	if _, ok := errors.AsType[*ExitError](err); ok {
		return false, nil
	}
	return err == nil, err
}

func (s *Step) Apply(ctx context.Context, env *engine.Env) error {
	if s.ApplyCommand == "" {
		return errors.New("no apply command")
	}
	if s.Exec == nil {
		return errNoExec
	}
	stdout, _, err := s.Exec.Run(ctx, s.ApplyCommand)
	if err == nil && env != nil && env.Out != nil {
		_, err = env.Out.Write(stdout)
	}
	return err
}
