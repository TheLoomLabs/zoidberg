# SSH

`sshexec.Step` runs a check command and an apply command on a remote host. SSH hands a command
to the remote user's shell as one string, so build it with `sshexec.Quote`, which quotes every
argument:

```go
func enableStep(host sshexec.Executor, unit string) *sshexec.Step {
	return &sshexec.Step{
		StepName:     "enable-" + unit,
		CheckCommand: sshexec.Quote("systemctl", "is-enabled", "--quiet", unit),
		ApplyCommand: sshexec.Quote("sudo", "systemctl", "enable", "--now", unit),
		Exec:         host,
	}
}
```

In production, `host` is a client for one host:

```go
func webHost() *sshexec.Client {
	return &sshexec.Client{Addr: "web-1.example.com", User: "deploy", KnownHosts: "/etc/ops/known_hosts"}
}
```

- Host keys are checked against `KnownHosts` (default `~/.ssh/known_hosts`). An unknown or
  changed key is an error; zoidberg never adds or accepts a key on its own. Ship a
  `known_hosts` file with the team's hosts.
- The login offers the keys in ssh-agent (`SSH_AUTH_SOCK`) first, then `KeyFile`, so a key file
  still works when the agent holds other keys (unless it holds more keys than the server allows
  attempts: OpenSSH allows 6). The passphrase of an encrypted key comes from `PassphraseRef`, and is
  read only when the server accepts that key.
- Commands and the remote stderr appear in errors and the audit log: never put a secret in a
  command.
- The client connects on its first command and keeps the connection; a run can share one
  client across its steps for a host.
- `DialTimeout` (15 seconds by default) bounds connecting and the handshake. Cancelling the run closes
  the session, which stops the command on OpenSSH servers, and also gives up on a connection that
  stopped answering.
- A non-zero exit gives an `*sshexec.ExitError` with the remote stderr. A command's stdout and stderr
  keep their first 1 MiB each.
- Not supported yet: copying files (SFTP), jump hosts, and reading `~/.ssh/config`.
