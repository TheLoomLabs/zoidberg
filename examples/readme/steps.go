package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/shell"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// The README's parameters example.
var tenantAdd = cli.Action{
	Name:  "add",
	Short: "Create a tenant's data directory",
	Params: []cli.Param{
		{Name: "name", Usage: "tenant name", Required: true, Validate: func(n string) error {
			if n == "." || n == ".." || strings.Contains(n, "/") {
				return fmt.Errorf("%q is not a tenant name: it would leave the root", n)
			}
			return nil
		}},
		{Name: "root", Usage: "directory that holds tenants", Default: "/srv/app/tenants"},
		{Name: "quota", Usage: "disk quota in GiB", Type: cli.Int, Default: "10"},
		{Name: "tier", Usage: "service tier", Choices: []string{"free", "pro"}, Default: "free"},
	},
	Build: func(v cli.Values) ([]engine.Step, error) {
		dir := filepath.Join(v["root"], v["name"])
		return []engine.Step{
			&shell.Step{
				StepName:  "tenant-dir",
				CheckArgv: []string{"test", "-d", dir},
				ApplyArgv: []string{"mkdir", "-p", dir},
			},
		}, nil
	},
}

// The README's HTTP example.
func httpSteps() []engine.Step {
	auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "keychain:dns-api/ops"}}
	record := "https://dns.example.com/v1/zones/example.com/records/www"

	steps := []engine.Step{
		&httpexec.Step{
			StepName:     "create-www-record",
			CheckRequest: httpexec.Request{URL: record, SecretHeaders: auth}, // 200: done, 404: not yet
			ApplyRequest: httpexec.Request{
				Method:        http.MethodPut,
				URL:           record,
				Header:        map[string]string{"Content-Type": "application/json"},
				SecretHeaders: auth,
				Body:          []byte(`{"type":"A","value":"203.0.113.10"}`),
			},
		},
	}
	return steps
}

// The README's SSH example.
func sshSteps() []engine.Step {
	web1 := &sshexec.Client{
		Addr:          "web1.example.com",
		User:          "ops",
		KeyFile:       "/home/ops/.ssh/id_ed25519",
		PassphraseRef: "keychain:ssh/id_ed25519",
	}
	unit := "nginx.service"

	steps := []engine.Step{
		&sshexec.Step{
			StepName:     "enable-nginx",
			CheckCommand: sshexec.Quote("systemctl", "is-enabled", "--quiet", unit),
			ApplyCommand: sshexec.Quote("sudo", "-n", "systemctl", "enable", "--now", unit),
			Exec:         web1,
		},
	}
	return steps
}
