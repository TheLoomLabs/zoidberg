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

func (e *ExitError) Error() string {
	msg := fmt.Sprintf("%s: %s: exit status %d", e.Host, e.Command, e.Code)
	if s := strings.TrimSpace(string(e.Stderr)); s != "" {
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
type Client struct {
	// Addr is host or host:port; the port defaults to 22.
	Addr string
	User string
	// KnownHosts is the known_hosts file to check host keys against.
	// Empty means ~/.ssh/known_hosts.
	KnownHosts string
	// KeyFile is a private key to try after the agent's keys.
	KeyFile string
	// PassphraseRef is a secret reference for KeyFile's passphrase, read
	// only if the key is encrypted and the agent's keys were refused.
	PassphraseRef string
	// Secrets resolves PassphraseRef. Nil means &secret.Local{}.
	Secrets secret.Resolver
	// DialTimeout bounds connecting and the SSH handshake. Zero means 15s.
	DialTimeout time.Duration

	mu   sync.Mutex
	conn *ssh.Client
}

// Run runs command through the remote shell. Cancelling ctx closes the
// session, which ends the command on servers that stop a command when its
// session closes, as OpenSSH does.
func (c *Client) Run(ctx context.Context, command string) ([]byte, []byte, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return nil, nil, err
	}
	session, err := conn.NewSession()
	if err != nil {
		// The connection may have dropped since the last run: try once more.
		c.drop(conn)
		if conn, err = c.connect(ctx); err != nil {
			return nil, nil, err
		}
		if session, err = conn.NewSession(); err != nil {
			return nil, nil, fmt.Errorf("%s: open session: %w", c.Addr, err)
		}
	}
	defer session.Close()

	var stdout, stderr strings.Builder
	session.Stdout, session.Stderr = &stdout, &stderr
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
		<-done
		return []byte(stdout.String()), []byte(stderr.String()), fmt.Errorf("%s: %s: %w", c.Addr, command, ctx.Err())
	}
	out, errOut := []byte(stdout.String()), []byte(stderr.String())
	if exit, ok := errors.AsType[*ssh.ExitError](err); ok {
		return out, errOut, &ExitError{Host: c.Addr, Command: command, Code: exit.ExitStatus(), Stderr: errOut}
	}
	if err != nil {
		return out, errOut, fmt.Errorf("%s: %s: %w", c.Addr, command, err)
	}
	return out, errOut, nil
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
	if c.conn == conn {
		c.conn.Close()
		c.conn = nil
	}
}

func (c *Client) connect(ctx context.Context) (*ssh.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		return c.conn, nil
	}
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

	auth, closeAgent := c.authMethods(ctx)
	defer closeAgent()
	timeout := c.DialTimeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	config := &ssh.ClientConfig{
		User:            c.User,
		Auth:            auth,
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
	// Stop the handshake if ctx ends first.
	stop := context.AfterFunc(ctx, func() { netConn.Close() })
	sshConn, chans, reqs, err := ssh.NewClientConn(netConn, addr, config)
	stop()
	if err != nil {
		netConn.Close()
		return nil, c.connectError(ctx, knownHostsFile, err)
	}
	c.conn = ssh.NewClient(sshConn, chans, reqs)
	return c.conn, nil
}

func (c *Client) connectError(ctx context.Context, knownHostsFile string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("connect to %s: %w", c.Addr, ctx.Err())
	}
	if keyErr, ok := errors.AsType[*knownhosts.KeyError](err); ok {
		if len(keyErr.Want) == 0 {
			return fmt.Errorf("%s: unknown host key: %s has no entry for this host; check the key and add it there", c.Addr, knownHostsFile)
		}
		return fmt.Errorf("%s: host key CHANGED: it doesn't match %s:%d; the host may have been reinstalled, or someone may be intercepting the connection", c.Addr, keyErr.Want[0].Filename, keyErr.Want[0].Line)
	}
	if strings.Contains(err.Error(), "unable to authenticate") {
		return fmt.Errorf("%s: the server refused every key (from ssh-agent and %s): %w", c.Addr, cmp.Or(c.KeyFile, "no key file"), err)
	}
	return fmt.Errorf("connect to %s: %w", c.Addr, err)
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

// authMethods returns the agent's keys, then KeyFile. closeAgent closes the
// agent connection once the handshake is over.
func (c *Client) authMethods(ctx context.Context) (methods []ssh.AuthMethod, closeAgent func()) {
	closeAgent = func() {}
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			methods = append(methods, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
			closeAgent = func() { conn.Close() }
		}
	}
	if c.KeyFile != "" {
		methods = append(methods, ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			signer, err := c.keyFileSigner(ctx)
			if err != nil {
				return nil, err
			}
			return []ssh.Signer{signer}, nil
		}))
	}
	return methods, closeAgent
}

// keyFileSigner reads KeyFile, resolving the passphrase only if the key is
// encrypted.
func (c *Client) keyFileSigner(ctx context.Context) (ssh.Signer, error) {
	pem, err := os.ReadFile(c.KeyFile)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if _, encrypted := errors.AsType[*ssh.PassphraseMissingError](err); !encrypted {
		if err != nil {
			return nil, fmt.Errorf("key file %s: %w", c.KeyFile, err)
		}
		return signer, nil
	}
	if c.PassphraseRef == "" {
		return nil, fmt.Errorf("key file %s is encrypted; set PassphraseRef", c.KeyFile)
	}
	resolver := c.Secrets
	if resolver == nil {
		resolver = &secret.Local{}
	}
	passphrase, err := resolver.Resolve(ctx, c.PassphraseRef)
	if err != nil {
		return nil, fmt.Errorf("key file %s passphrase: %w", c.KeyFile, err)
	}
	signer, err = ssh.ParsePrivateKeyWithPassphrase(pem, []byte(passphrase))
	if err != nil {
		// Don't wrap: the error says nothing about the passphrase's value.
		return nil, fmt.Errorf("key file %s: wrong passphrase or unreadable key", c.KeyFile)
	}
	return signer, nil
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

func (s *Step) Name() string { return s.StepName }

func (s *Step) Check(ctx context.Context, _ *engine.Env) (bool, error) {
	if s.CheckCommand == "" {
		return false, nil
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
	stdout, _, err := s.Exec.Run(ctx, s.ApplyCommand)
	if err == nil && env != nil && env.Out != nil {
		_, err = env.Out.Write(stdout)
	}
	return err
}
