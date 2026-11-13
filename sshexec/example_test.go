package sshexec_test

import (
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// A step that enables a service on a remote host unless it is already
// enabled. The host key must be in ~/.ssh/known_hosts; the login uses
// ssh-agent, then the key file, whose passphrase is read from the Keychain.
func ExampleStep() {
	web1 := &sshexec.Client{
		Addr:          "web1.example.com",
		User:          "ops",
		KeyFile:       "/home/ops/.ssh/id_ed25519",
		PassphraseRef: "keychain:ssh/id_ed25519",
	}
	unit := "nginx.service"

	_ = []engine.Step{
		&sshexec.Step{
			StepName:     "enable-nginx",
			CheckCommand: sshexec.Quote("systemctl", "is-enabled", "--quiet", unit),
			ApplyCommand: sshexec.Quote("sudo", "-n", "systemctl", "enable", "--now", unit),
			Exec:         web1,
		},
	}
}
