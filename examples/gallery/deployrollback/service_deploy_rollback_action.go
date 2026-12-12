package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/secret"
)

// zoidberg:action service deploy rollback

// The deploy platform is a REST API of one common shape, which you adapt to
// yours (serviceState, serviceHealth and setVersion are all of it):
//
//	GET {api}/services/{service}         ->  {"version": "v42"}
//	GET {api}/services/{service}/health  ->  {"error_rate": 0.083}
//	PUT {api}/services/{service}/version  <-  {"version": "v41"}
//
// with "Authorization: Bearer <token>", the token being a secret reference.
// error_rate is the share of requests that failed in the platform's own recent
// window, between 0 and 1.

// The things a test replaces, and restores with t.Cleanup, so it runs this
// action's own steps with no network: the HTTP client (nil is the real one),
// the secret store, how often the process looks again while it waits, and how
// long a minute of that wait is.
var (
	httpClient httpexec.Executor

	secrets   secret.Resolver = &secret.Local{}
	pollEvery                 = 15 * time.Second
	minute                    = time.Minute
)

// serviceDeployRollback puts the version before a bad deploy back: it reads
// what runs and how it fails before any question, asks, changes the version,
// waits until the error rate is under the limit, and ends with what only a
// person can do. A rerun of a finished rollback changes nothing.
func serviceDeployRollback() cli.Action {
	return cli.Action{
		Name:  "rollback",
		Short: "Read which version a service runs and how often it fails, and after a confirmation put the previous version back, wait until the error rate is under the limit, and post the status",
		Params: []cli.Param{
			{Name: "api", Usage: "the deploy platform's API address, such as https://deploy.example.invalid/v1; from the target", Required: true, Validate: checkAPI},
			{Name: "token", Usage: "a secret reference to the platform's token, such as env:DEPLOY_TOKEN; from the target", Required: true, Validate: secret.RequireRef},
			{Name: "service", Usage: "the service, such as checkout; from the target", Required: true, Validate: checkService},
			{Name: "bad-version", Usage: "the version that was deployed and is failing, such as v42; the service must be running it, or the version to go back to", Required: true, Validate: checkVersion},
			{Name: "good-version", Usage: "the version to go back to, such as v41; the last one that worked", Required: true, Validate: checkVersion},
			{Name: "max-error-percent", Usage: "the error rate in percent the service must be under again (1 to 50)", Type: cli.Int, Default: "1", Validate: checkPercent},
			{Name: "within", Usage: "how many minutes the run waits for the error rate to come under the limit (1 to 60)", Type: cli.Int, Default: "10", Validate: checkWithin},
		},
		Examples: []cli.Example{
			{Args: "--target staging --bad-version v42 --good-version v41 --dry-run", Text: "Read what staging runs and its error rate, and see what the rollback would do, changing nothing"},
			{Args: "--target prod --bad-version v42 --good-version v41", Text: "Put v41 back on prod, wait up to ten minutes for the error rate to come under 1%, then post the status"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			// One parameter can't see the other, so the pair is checked here.
			if v["bad-version"] == v["good-version"] {
				return nil, fmt.Errorf("--bad-version and --good-version are both %s: there is nothing to go back to, so nothing was changed", v["bad-version"])
			}
			p := platform{api: v["api"], service: v["service"], token: v["token"]}
			maxPct := float64(v.Int("max-error-percent"))
			minutes := v.Int("within")
			within := time.Duration(minutes) * minute
			bad, good := v["bad-version"], v["good-version"]
			service := v["service"]
			// seen is what the person was last told while the run waits, so
			// the same reading is not printed every poll.
			seen := ""

			return []engine.Step{
				// Only reads, and before any question. A service that runs
				// neither version has been changed by someone else since the
				// alert: the person is refused here, with nothing changed, and
				// decides again from what is true.
				&funcStep{
					name: "diagnose",
					doc: "check: reads the version " + service + " runs and its error rate, and shows both; the run fails when it runs neither " + bad + " nor " + good + "\n" +
						"apply: none, it only reads",
					check: func(ctx context.Context, env *engine.Env) (bool, error) {
						s, err := p.state(ctx)
						if err != nil {
							return false, err
						}
						if s.Version != bad && s.Version != good {
							return false, fmt.Errorf("%s runs %s, which is neither %s nor %s: someone has changed it since, so nothing was changed", service, s.Version, bad, good)
						}
						h, err := p.health(ctx)
						if err != nil {
							return false, err
						}
						say(env, fmt.Sprintf("%s runs %s (%s), and %s of its requests fail; the limit is %s.", service, s.Version, which(s.Version, bad), percent(h), strconv.FormatFloat(maxPct, 'f', -1, 64)+"%"))
						return true, nil
					},
				},
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-rollback",
					Summary:  fmt.Sprintf("Put %s back from %s to %s.\nThe run changes the version, waits up to %d minutes for the error rate to be under %d%%, and a person posts the status.\nGoing back can be undone with --revert, which puts %s on again; it doesn't undo what %s changed in data.", service, bad, good, minutes, int(maxPct), bad, bad),
				},
				// Done when the service runs the good version already, which a
				// rerun of a finished rollback finds.
				engine.Purpose(engine.Undo(
					p.versionStep("roll-back", good, "the version before the bad deploy"),
					p.versionStep("put-bad-version-back", bad, "the version that was running"),
				), "the change that stops the failures"),
				// Only a check: waits until the service runs the good version and
				// its error rate is under the limit, at most --within minutes.
				engine.Limit(engine.Purpose(&funcStep{
					name: "wait-for-recovery",
					doc: "check: " + service + " runs " + good + " and its error rate is under " + strconv.FormatFloat(maxPct, 'f', -1, 64) + "%\n" +
						"apply: none, the run looks again until then, up to " + strconv.Itoa(minutes) + " minutes",
					check: func(ctx context.Context, env *engine.Env) (bool, error) {
						// The rate first and the version after, so the version is
						// the later reading: a rate is only good news for the
						// version that is still running when it was read.
						h, err := p.health(ctx)
						if err != nil {
							return false, err
						}
						s, err := p.state(ctx)
						if err != nil {
							return false, err
						}
						reading := fmt.Sprintf("%s runs %s, and %s of its requests fail", service, s.Version, percent(h))
						if reading != seen {
							seen = reading
							say(env, reading)
						}
						return s.Version == good && *h.ErrorRate*100 < maxPct, nil
					},
				}, "the rollback worked only if the failures stopped"), engine.Limits{Poll: pollEvery, Within: within}),
				// Nothing can read this back, so it has no Done: it is asked every run.
				&engine.Manual{
					StepName:    "post-status-and-open-follow-up",
					Instruction: fmt.Sprintf("Post on the status page that %s was rolled back from %s to %s, and open the follow-up for the cause of %s.", service, bad, good, bad),
				},
			}, nil
		},
	}
}

// platform is the deploy platform's API for one service.
type platform struct{ api, service, token string }

func (p platform) base() string {
	return strings.TrimSuffix(p.api, "/") + "/services/" + url.PathEscape(p.service)
}

func (p platform) auth() []httpexec.SecretHeader {
	return []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: p.token}}
}

type serviceState struct {
	Version string `json:"version"`
}

// health is what the platform says about the service's failures. A reading
// with no error_rate is an error, never "no failures".
type health struct {
	ErrorRate *float64 `json:"error_rate"`
}

func (p platform) state(ctx context.Context) (serviceState, error) {
	var s serviceState
	status, body, err := read(ctx, p.base(), p.auth())
	if err != nil {
		return s, err
	}
	if status != http.StatusOK {
		return s, statusError(http.MethodGet, p.base(), status)
	}
	if err := json.Unmarshal(body, &s); err != nil || s.Version == "" {
		return s, fmt.Errorf("GET %s: no version in the answer", p.base())
	}
	return s, nil
}

func (p platform) health(ctx context.Context) (health, error) {
	var h health
	u := p.base() + "/health"
	status, body, err := read(ctx, u, p.auth())
	if err != nil {
		return h, err
	}
	if status != http.StatusOK {
		return h, statusError(http.MethodGet, u, status)
	}
	if err := json.Unmarshal(body, &h); err != nil || h.ErrorRate == nil || math.IsNaN(*h.ErrorRate) || *h.ErrorRate < 0 || *h.ErrorRate > 1 {
		return h, fmt.Errorf("GET %s: no error_rate between 0 and 1 in the answer", u)
	}
	return h, nil
}

// versionStep makes the service run version: done when it does, and it reads
// the version again after the change.
func (p platform) versionStep(name, version, why string) *funcStep {
	return &funcStep{
		name: name,
		doc: "check: " + p.service + " runs " + version + "\n" +
			"apply: PUT the version " + version + " (" + why + ")",
		check: func(ctx context.Context, _ *engine.Env) (bool, error) {
			s, err := p.state(ctx)
			return s.Version == version, err
		},
		apply: func(ctx context.Context) error {
			body, _ := json.Marshal(map[string]string{"version": version})
			step := &httpexec.Step{
				StepName:     "set-version",
				ApplyRequest: httpexec.Request{Method: http.MethodPut, URL: p.base() + "/version", Header: map[string]string{"Content-Type": "application/json"}, SecretHeaders: p.auth(), Body: body},
				Exec:         httpClient,
				Secrets:      secrets,
			}
			return step.Apply(ctx, &engine.Env{})
		},
	}
}

func which(version, bad string) string {
	if version == bad {
		return "the bad version"
	}
	return "the version to go back to"
}

func percent(h health) string {
	return strconv.FormatFloat(math.Round(*h.ErrorRate*10000)/100, 'f', -1, 64) + "%"
}

// read sends a GET and gives back the status and body, whatever the status is:
// the caller says which statuses mean what.
func read(ctx context.Context, u string, auth []httpexec.SecretHeader) (int, []byte, error) {
	var code int
	var data []byte
	step := &httpexec.Step{
		StepName:     "read",
		CheckRequest: httpexec.Request{URL: u, SecretHeaders: auth},
		Done: func(status int, body []byte) (bool, error) {
			code, data = status, body
			return true, nil
		},
		Exec:    httpClient,
		Secrets: secrets,
	}
	if _, err := step.Check(ctx, &engine.Env{}); err != nil {
		return 0, nil, err
	}
	return code, data, nil
}

func statusError(method, u string, status int) error {
	return &httpexec.StatusError{Method: method, URL: u, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
}

// say writes to the person running the process, as a question's text goes.
func say(env *engine.Env, text string) {
	w := env.Prompt
	if w == nil {
		w = env.Out
	}
	if w != nil {
		fmt.Fprintln(w, text)
	}
}

// funcStep is a step of functions, so its check can tell "not done" from
// "couldn't tell". A step with no apply only checks.
type funcStep struct {
	name, doc string
	check     func(ctx context.Context, env *engine.Env) (bool, error)
	apply     func(ctx context.Context) error
}

func (s *funcStep) Name() string { return s.name }

func (s *funcStep) Check(ctx context.Context, env *engine.Env) (bool, error) {
	return s.check(ctx, env)
}

// Apply does the change and then reads it back with the step's own check: a
// provider that answers "ok" and changes nothing is a failure here, not an
// "applied" the next step builds on.
func (s *funcStep) Apply(ctx context.Context, env *engine.Env) error {
	if s.apply == nil {
		return errors.New(s.name + " only checks") // not reached: its check fails instead
	}
	if err := s.apply(ctx); err != nil {
		return err
	}
	done, err := s.check(ctx, env)
	if err != nil {
		return fmt.Errorf("%s: the change was sent, and reading it back failed: %w", s.name, err)
	}
	if !done {
		return fmt.Errorf("%s: the platform accepted the change, and reading it back shows it did not happen", s.name)
	}
	return nil
}

// Doc says what the step checks and does, for docs.
func (s *funcStep) Doc() string { return s.doc }

var (
	serviceRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	apiRE     = regexp.MustCompile(`^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)
)

func checkService(s string) error {
	if !serviceRE.MatchString(s) {
		return fmt.Errorf("%q is not a service name: lower-case letters, digits and - only", s)
	}
	return nil
}

func checkVersion(s string) error {
	if !versionRE.MatchString(s) {
		return fmt.Errorf("%q is not a version: letters, digits and . _ + - only", s)
	}
	return nil
}

func checkAPI(s string) error {
	if !apiRE.MatchString(s) {
		return fmt.Errorf("%q is not an https address such as https://deploy.example.invalid/v1", s)
	}
	return nil
}

func checkPercent(s string) error { return checkRange(s, "max-error-percent", 1, 50) }

func checkWithin(s string) error { return checkRange(s, "within", 1, 60) }

func checkRange(s, name string, lo, hi int) error {
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return fmt.Errorf("--%s is %q: a whole number from %d to %d", name, s, lo, hi)
	}
	return nil
}
