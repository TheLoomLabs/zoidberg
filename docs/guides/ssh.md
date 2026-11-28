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
- The login uses the keys in ssh-agent first, then `KeyFile`, whose passphrase can come from
  `PassphraseRef`.
- Commands and the remote stderr appear in errors and the audit log: never put a secret in a
  command.
- The client connects on its first command and keeps the connection; a run can share one
  client across its steps for a host.
