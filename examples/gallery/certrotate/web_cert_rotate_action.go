package main

import (
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/sshexec"
)

// zoidberg:action web cert rotate

// sshHost makes the executor for a web server. The real client by default,
// which checks the host's key against ~/.ssh/known_hosts and signs in with
// your ssh-agent; a test replaces it with a fake and restores it with
// t.Cleanup, so the test runs this action's own steps.
var sshHost = func(host, user string) sshexec.Executor {
	return &sshexec.Client{Addr: host, User: user}
}

// liveDir is where certbot keeps a certificate's current files.
const liveDir = "/etc/letsencrypt/live"

// webCertRotate renews one host's certificate and reloads nginx there. Run it
// on several hosts one at a time with the fleet flags:
//
//	certrotate --targets 'web-*' --canary 1 --max-failures 0 web cert rotate
func webCertRotate() cli.Action {
	return cli.Action{
		Name:  "rotate",
		Short: "Renew the certificate on a web server and reload nginx, so it serves the new one",
		Params: []cli.Param{
			{Name: "host", Usage: "the web server, a name or address with an optional :port; from the target", Required: true, Validate: checkHost},
			{Name: "user", Usage: "the ssh user, which can run sudo -n without a password for certbot, openssl, nginx and systemctl (the checks read certbot's root-only files too)", Default: "deploy", Validate: checkUser},
			{Name: "site", Usage: "the name the site is served under, which nginx answers TLS for", Required: true, Validate: checkSite},
			{Name: "cert-name", Usage: "certbot's name for the certificate (certbot certificates lists them)", Required: true, Validate: checkCertName},
			{Name: "listen", Usage: "where nginx answers TLS for the site, host:port, as the server itself sees it", Default: "127.0.0.1:443", Validate: checkListen},
			{Name: "min-days", Usage: "the certificate counts as renewed when it is valid for at least this many more days (1 to 30: certbot renews only inside its 30 day window)", Type: cli.Int, Default: "30", Validate: checkDays},
		},
		Examples: []cli.Example{
			{Args: "--target staging --dry-run", Text: "See what would change on staging"},
			{Args: "--target web-1", Text: "Rotate on one prod server"},
			{Args: "--targets 'web-*' --canary 1 --max-failures 0", Text: "Rotate on every prod server: web-1 first, the rest only if it succeeded, stopping at the first failure"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			host := sshHost(v["host"], v["user"])
			site, cert := v["site"], v["cert-name"]
			days, _ := strconv.Atoi(v["min-days"])
			pem := liveDir + "/" + cert + "/fullchain.pem"
			return []engine.Step{
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-rotation",
					Summary:  fmt.Sprintf("Renew the certificate %s on %s, then reload nginx there.\nnginx keeps serving while it reloads; the certificate is checked afterwards.", cert, v["host"]),
				},
				engine.Limit(engine.Purpose(&sshexec.Step{
					StepName: "renew-cert",
					// Done when the certificate on disk stays valid for min-days more. sudo:
					// certbot's live directory is readable by root only.
					CheckCommand: sshexec.Quote("sudo", "-n", "openssl", "x509", "-noout", "-checkend", strconv.Itoa(days*86400), "-in", pem),
					// certbot renews it, then the same test proves it did: a certbot
					// that exits 0 without renewing (not yet due) fails the step.
					ApplyCommand: sshexec.Quote("sudo", "-n", "sh", "-c",
						`certbot renew --cert-name "$1" && openssl x509 -noout -checkend "$2" -in "$3"`,
						"sh", cert, strconv.Itoa(days*86400), pem),
					Exec: host,
				}, "the new certificate is on disk"), engine.Limits{Timeout: 5 * time.Minute}),
				// A second step, not part of the first: if certbot succeeds and the
				// reload fails, the check of renew-cert passes next time, and only
				// this step's check, the certificate nginx serves, sees that nginx
				// still serves the old one.
				engine.Limit(engine.Purpose(&sshexec.Step{
					StepName: "reload-nginx",
					// Done when nginx serves, for this site, the certificate that is on
					// disk: the same SHA-256 fingerprint, not only the same expiry.
					CheckCommand: sshexec.Quote("sudo", "-n", "sh", "-c",
						`served=$(openssl s_client -connect "$3" -servername "$1" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256) && [ -n "$served" ] && [ "$served" = "$(openssl x509 -noout -fingerprint -sha256 -in "$2")" ]`,
						"sh", site, pem, v["listen"]),
					ApplyCommand: sshexec.Quote("sudo", "-n", "sh", "-c", "nginx -t && systemctl reload nginx"),
					Exec:         host,
				}, "nginx serves the new certificate"), engine.Limits{Timeout: time.Minute}),
			}, nil
		},
	}
}

var (
	hostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	userRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	siteRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	certRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func checkHost(s string) error {
	if len(s) > 261 || !hostRE.MatchString(s) {
		return fmt.Errorf("%q is not a host name or address, with an optional :port", s)
	}
	return nil
}

func checkUser(s string) error {
	if !userRE.MatchString(s) {
		return fmt.Errorf("%q is not a user name", s)
	}
	return nil
}

func checkSite(s string) error {
	if len(s) > 253 || !siteRE.MatchString(s) {
		return fmt.Errorf("%q is not a site name", s)
	}
	return nil
}

// checkCertName keeps the name a single path element, so it can't leave
// certbot's live directory.
func checkCertName(s string) error {
	if !certRE.MatchString(s) || s == ".." {
		return fmt.Errorf("%q is not a certbot certificate name", s)
	}
	return nil
}

var listenRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?:[0-9]{1,5}$`)

func checkListen(s string) error {
	if len(s) > 261 || !listenRE.MatchString(s) {
		return fmt.Errorf("%q is not host:port", s)
	}
	return nil
}

func checkDays(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 30 {
		return fmt.Errorf("%q is not a number of days from 1 to 30", s)
	}
	return nil
}
