package main

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// server is a web server the test talks to in place of ssh: it keeps the
// state the real one would, so a step that does nothing, or a check that says
// done too soon, shows as a server in the wrong state.
type server struct {
	mu sync.Mutex
	// disk is the generation of the certificate on disk (0 the old one, 1 the
	// renewed one) and served the one nginx serves.
	disk, served int
	renewals     int // times certbot ran
	reloads      int // times nginx was reloaded
	failReload   int // make this many reloads fail
	hosts, users []string
}

func (s *server) run(command string) ([]byte, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := func() ([]byte, []byte, error) { return nil, nil, &sshexec.ExitError{Command: command, Code: 1} }
	switch {
	case strings.HasPrefix(command, "'true'"): // a command that does nothing, as the real one would
		return nil, nil, nil
	case strings.Contains(command, "certbot renew"):
		s.renewals++
		s.disk = 1
		return nil, nil, nil
	case strings.Contains(command, "-checkend"):
		if s.disk == 1 {
			return nil, nil, nil
		}
		return fail()
	case strings.Contains(command, "s_client"):
		if s.served == s.disk {
			return nil, nil, nil
		}
		return fail()
	case strings.Contains(command, "systemctl reload nginx"):
		if s.failReload > 0 {
			s.failReload--
			return fail()
		}
		s.reloads++
		s.served = s.disk
		return nil, nil, nil
	}
	return nil, []byte("unexpected command: " + command), &sshexec.ExitError{Command: command, Code: 127}
}

// rotation is the action run against s, with the real steps and a fake host.
func rotation(t *testing.T, s *server) (*processtest.Tool, *sshexec.Fake) {
	t.Helper()
	fake := &sshexec.Fake{Func: s.run}
	old := sshHost
	t.Cleanup(func() { sshHost = old })
	sshHost = func(host, user string) sshexec.Executor {
		s.hosts, s.users = append(s.hosts, host), append(s.users, user)
		return fake
	}
	return processtest.New(t, webCertRotate()).Answer("confirm-rotation", true), fake
}

var values = cli.Values{"host": "web-1.example.invalid", "site": "www.example.invalid", "cert-name": "www.example.invalid"}

func TestRotateRunsEveryStepAndASecondRunChangesNothing(t *testing.T) {
	s := &server{}
	tool, _ := rotation(t, s)

	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("confirm-rotation confirmed", "renew-cert applied", "reload-nginx applied")
	if s.renewals != 1 || s.reloads != 1 || s.disk != 1 || s.served != 1 {
		t.Errorf("server after the run: %+v", s)
	}
	if got := s.hosts[0]; got != "web-1.example.invalid" || s.users[0] != "deploy" {
		t.Errorf("connected to %s as %s", got, s.users[0])
	}

	// The gate asks again, and nothing is done twice.
	res = tool.Run(values)
	res.AssertOK()
	res.AssertSteps("confirm-rotation confirmed", "renew-cert skipped", "reload-nginx skipped")
	if s.renewals != 1 || s.reloads != 1 {
		t.Errorf("a second run renewed %d times and reloaded %d times", s.renewals, s.reloads)
	}
}

// If the reload fails after the renewal, the renewal isn't repeated and the
// reload isn't skipped, whether the run is resumed or started again.
func TestRotateAFailedReloadIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, again := range []string{"resume", "rerun"} {
		t.Run(again, func(t *testing.T) {
			s := &server{failReload: 1}
			tool, _ := rotation(t, s)
			res := tool.Run(values)
			res.AssertFailed("reload-nginx", "exit status 1")
			res.AssertSteps("confirm-rotation confirmed", "renew-cert applied", "reload-nginx failed")
			if s.disk != 1 || s.served != 0 {
				t.Fatalf("after the failed reload: %+v", s)
			}
			if again == "resume" {
				res = tool.Resume(values)
				res.AssertSteps("confirm-rotation resumed", "renew-cert resumed", "reload-nginx applied")
			} else {
				res = tool.Run(values)
				res.AssertSteps("confirm-rotation confirmed", "renew-cert skipped", "reload-nginx applied")
			}
			res.AssertOK()
			if s.renewals != 1 || s.reloads != 1 || s.served != 1 {
				t.Errorf("after finishing: %+v", s)
			}
		})
	}
}

func TestRotateDeclinedGateChangesNothing(t *testing.T) {
	s := &server{}
	tool, fake := rotation(t, s)
	res := tool.Answer("confirm-rotation", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if len(fake.Calls()) != 0 || s.renewals != 0 {
		t.Errorf("a declined gate ran %v", fake.Calls())
	}
}

// Every value that reaches a command is refused when it doesn't belong.
func TestRotateRefusesValuesThatCouldBecomeCommands(t *testing.T) {
	for field, bad := range map[string][]string{
		"host":      {"web-1;reboot", "$(id)", "-oProxyCommand=x", "web 1", "a:b:c"},
		"user":      {"root; id", "Deploy", "$(id)"},
		"site":      {"www.example.invalid;id", "a b", "-x", "$(id)"},
		"cert-name": {"../other", "a/b", "x;y", "-all", ".."},
		"listen":    {"127.0.0.1", "a;b:443", "$(id):443", "x:443 y"},
		"min-days":  {"0", "31", "-1", "x", "30; id"},
	} {
		for _, v := range bad {
			s := &server{}
			tool, fake := rotation(t, s)
			vals := cli.Values{}
			for k, x := range values {
				vals[k] = x
			}
			vals[field] = v
			res := tool.Run(vals)
			if res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(fake.Calls()) != 0 {
				t.Errorf("%s %q ran %v", field, v, fake.Calls())
			}
		}
	}
}

// The commands say what they should: the days become seconds in the check
// and in the apply, and the site is the name nginx is asked for.
func TestRotateCommands(t *testing.T) {
	s := &server{}
	tool, fake := rotation(t, s)
	v := cli.Values{"host": "web-1.example.invalid:2222", "user": "ops", "site": "www.example.invalid", "cert-name": "www.example.invalid", "min-days": "7"}
	tool.Run(v).AssertOK()
	calls := strings.Join(fake.Calls(), "\n")
	for _, want := range []string{
		// Each word is quoted: a value can't become another command.
		"'-checkend' '604800' '-in' '/etc/letsencrypt/live/www.example.invalid/fullchain.pem'",
		"certbot renew --cert-name",
		"'sh' 'www.example.invalid' '604800'",
		"-servername \"$1\"",
		"'sh' 'www.example.invalid' '/etc/letsencrypt/live/www.example.invalid/fullchain.pem'",
		"nginx -t && systemctl reload nginx",
		"-fingerprint -sha256",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("no command has %q:\n%s", want, calls)
		}
	}
	if s.hosts[0] != "web-1.example.invalid:2222" || s.users[0] != "ops" {
		t.Errorf("connected to %s as %s", s.hosts[0], s.users[0])
	}
}

// The checks read certbot's files, which only root can open, so they run under
// sudo -n like the applies; the fakes don't model file modes, so this is
// asserted on the commands.
func TestRotateChecksReadAsRoot(t *testing.T) {
	s := &server{}
	tool, fake := rotation(t, s)
	v := cli.Values{"host": "web-1.example.invalid", "site": "www.example.invalid", "cert-name": "www.example.invalid", "listen": "10.0.0.5:8443"}
	tool.Run(v).AssertOK()
	seen := 0
	for _, c := range fake.Calls() {
		if strings.Contains(c, "'-in'") || strings.Contains(c, " -in ") {
			if !strings.HasPrefix(c, "'sudo' '-n'") {
				t.Errorf("a command reads the certificate without sudo -n: %s", c)
			}
		}
		if strings.Contains(c, "s_client") {
			seen++
			if !strings.Contains(c, "'10.0.0.5:8443'") {
				t.Errorf("the check doesn't use the listen address: %s", c)
			}
		}
	}
	if seen == 0 {
		t.Error("no reload check ran")
	}
}

// targets.json is what the README says it is: every setting is a parameter of
// the action, every target gives the required ones, prod targets confirm, and
// the Examples name targets that exist.
func TestTargetsFile(t *testing.T) {
	b, err := os.ReadFile("targets.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Targets map[string]struct {
			Confirm  bool              `json:"confirm"`
			Settings map[string]string `json:"settings"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	act := webCertRotate()
	params := map[string]cli.Param{}
	for _, p := range act.Params {
		params[p.Name] = p
	}
	for name, target := range file.Targets {
		for k, v := range target.Settings {
			p, ok := params[k]
			if !ok {
				t.Errorf("target %s sets %q, which is not a parameter", name, k)
			} else if p.Validate != nil {
				if err := p.Validate(v); err != nil {
					t.Errorf("target %s: %v", name, err)
				}
			}
		}
		for k, p := range params {
			if _, ok := target.Settings[k]; p.Required && !ok {
				t.Errorf("target %s doesn't set the required %q", name, k)
			}
		}
		if strings.HasPrefix(name, "web-") && !target.Confirm {
			t.Errorf("prod target %s doesn't confirm", name)
		}
	}
	for _, ex := range act.Examples {
		for _, word := range strings.Fields(ex.Args) {
			if _, ok := file.Targets[word]; !ok && (strings.HasPrefix(word, "web-") || word == "staging") {
				t.Errorf("example %q names the target %q, which targets.json lacks", ex.Args, word)
			}
		}
	}
	if len(file.Targets) < 3 {
		t.Errorf("targets.json has %d targets", len(file.Targets))
	}
}
