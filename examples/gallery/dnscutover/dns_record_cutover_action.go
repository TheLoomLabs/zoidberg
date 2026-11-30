package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	"github.com/TheLoomLabs/zoidberg/shell"
)

// zoidberg:action dns record cutover

// The provider is a REST API of one common shape, which you adapt to yours
// (recordURL, record and the PATCH bodies are all of it):
//
//	GET   {api}/zones/{zone}/records/{name}  ->  {"value": "192.0.2.10", "ttl": 3600, "modified_at": "2026-11-30T10:00:00Z"}
//	PATCH {api}/zones/{zone}/records/{name}  <-  {"ttl": 60}  or  {"value": "192.0.2.20"}
//
// with "Authorization: Bearer <token>", the token being a secret reference.
// modified_at is when the provider last changed the record.

// The things a test replaces, and restores with t.Cleanup, so it runs this
// action's own steps with no network: the HTTP client (nil is the real one),
// the secret store, the command that asks a resolver, the clock, and how
// often the process looks again while it waits.
var (
	dnsClient  httpexec.Executor
	dnsSecrets secret.Resolver = &secret.Local{}
	digCommand                 = func() shell.Executor { return shell.Exec{} }
	now                        = time.Now
	pollEvery                  = 15 * time.Second
)

// dnsRecordCutover moves a record to a new value. The steps before the change
// are each done when their own effect is in place or the record already has
// the new value, which is the cutover having happened: a rerun of a finished
// cutover changes nothing, and a run resumed after the change doesn't wait
// again.
func dnsRecordCutover() cli.Action {
	return cli.Action{
		Name:  "cutover",
		Short: "Point a DNS record at a new address: lower the TTL, wait it out, change the record, check resolvers, raise the TTL",
		Params: []cli.Param{
			{Name: "api", Usage: "the provider's API address, such as https://dns.example.invalid/v1; from the target", Required: true, Validate: checkAPI},
			{Name: "token", Usage: "a secret reference to the API token, such as env:DNS_TOKEN; from the target", Required: true, Validate: checkToken},
			{Name: "zone", Usage: "the zone, such as example.invalid; from the target", Required: true, Validate: checkZone},
			{Name: "name", Usage: "the record's name in the zone, such as www; from the target", Required: true, Validate: checkLabel},
			{Name: "new-value", Usage: "the IPv4 address the record should point at", Required: true, Validate: checkIPv4},
			{Name: "ttl", Usage: "the record's normal TTL in seconds: the process waits this long after lowering it, and sets it back (60 to 86400)", Type: cli.Int, Default: "3600", Validate: checkTTL},
			{Name: "low-ttl", Usage: "the TTL during the cutover in seconds (30 to 3600), below ttl", Type: cli.Int, Default: "60", Validate: checkLowTTL},
			{Name: "resolvers", Usage: "public resolvers that must answer with the new address, IPv4 addresses separated by commas", Default: "1.1.1.1,9.9.9.9", Validate: checkResolvers},
		},
		Examples: []cli.Example{
			{Args: "--target staging-www --new-value 192.0.2.20 --dry-run", Text: "See where staging's record stands, changing nothing"},
			{Args: "--target prod-www --new-value 192.0.2.20", Text: "Cut prod over to 192.0.2.20: it waits an hour, which is the TTL, so run it where it can stay open, or --resume it"},
		},
		Build: func(v cli.Values) ([]engine.Step, error) {
			ttl, _ := strconv.Atoi(v["ttl"])
			low, _ := strconv.Atoi(v["low-ttl"])
			want := v["new-value"]
			rec := recordURL(v["api"], v["zone"], v["name"])
			auth := []httpexec.SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: v["token"]}}
			// patch is a step that changes one field of the record. done says,
			// from the record, whether that field is already as wanted.
			patch := func(name, field string, value any, done func(record) (bool, error)) *httpexec.Step {
				body, _ := json.Marshal(map[string]any{field: value})
				return &httpexec.Step{
					StepName:     name,
					CheckRequest: httpexec.Request{URL: rec, SecretHeaders: auth},
					ApplyRequest: httpexec.Request{Method: http.MethodPatch, URL: rec, Header: map[string]string{"Content-Type": "application/json"}, SecretHeaders: auth, Body: body},
					Done:         recordDone(rec, done),
					Exec:         dnsClient,
					Secrets:      dnsSecrets,
				}
			}
			cutOver := func(r record) bool { return r.Value == want }
			// plain makes the Done of a step whose answer can't be an error.
			plain := func(f func(record) bool) func(record) (bool, error) {
				return func(r record) (bool, error) { return f(r), nil }
			}

			steps := []engine.Step{
				// Only a check, before any question: the wait is --ttl, so a record
				// whose TTL is longer than that has caches that hold the old address
				// longer than this run would wait, and raise-ttl would put the record
				// back at the shorter one. The person is refused before they answer
				// anything.
				&httpexec.Step{
					StepName:     "check-record",
					CheckRequest: httpexec.Request{URL: rec, SecretHeaders: auth},
					Done: recordDone(rec, func(r record) (bool, error) {
						// One parameter can't see the other, so the pair is checked here.
						if low >= ttl {
							return false, fmt.Errorf("--low-ttl %d must be below --ttl %d: the TTL during the cutover is the shorter one, so nothing was changed", low, ttl)
						}
						if !cutOver(r) && r.TTL > ttl {
							return false, fmt.Errorf("the record's TTL is %ds, longer than --ttl %d: caches may hold the old address for %ds, so pass --ttl %d (the record's TTL) and nothing was changed", r.TTL, ttl, r.TTL, r.TTL)
						}
						return true, nil
					}),
					Exec:    dnsClient,
					Secrets: dnsSecrets,
				},
				// Before the first change, on every run and in every environment.
				&engine.Gate{
					StepName: "confirm-cutover",
					Summary:  fmt.Sprintf("Cut %s.%s over to %s.\nThe TTL goes from %ds to %ds, the run waits %ds, changes the record, checks %s, and sets the TTL back.", v["name"], v["zone"], want, ttl, low, ttl, v["resolvers"]),
				},
				// Done when the TTL is low already, or the record is already cut over.
				engine.Purpose(patch("lower-ttl", "ttl", low, plain(func(r record) bool { return r.TTL <= low || cutOver(r) })),
					"resolvers cache the old address for at most the old TTL, so lower it first"),
				// Only a check: waits until the record was last changed at least a
				// TTL ago, which is when every cache has the low TTL. A record
				// already cut over has nothing to wait for.
				engine.Limit(engine.Purpose(&httpexec.Step{
					StepName:     "wait-old-ttl",
					CheckRequest: httpexec.Request{URL: rec, SecretHeaders: auth},
					Done: recordDone(rec, plain(func(r record) bool {
						return cutOver(r) || now().Sub(r.Modified) >= time.Duration(ttl)*time.Second
					})),
					Exec:    dnsClient,
					Secrets: dnsSecrets,
				}, "the old TTL has run out in every cache, so a change reaches everyone within the low TTL"),
					engine.Limits{Poll: pollEvery, Within: time.Duration(ttl)*time.Second + 15*time.Minute}),
				&engine.Gate{
					StepName: "confirm-switch",
					Summary:  fmt.Sprintf("The TTL has been low for at least %ds. Change %s.%s to %s now?", ttl, v["name"], v["zone"], want),
				},
				engine.Purpose(patch("change-record", "value", want, plain(cutOver)), "the cutover itself"),
			}
			for _, resolver := range strings.Split(v["resolvers"], ",") {
				steps = append(steps, engine.Limit(engine.Purpose(&funcStep{
					name: "verify-" + resolver,
					doc: "check: dig @" + resolver + " +short " + v["name"] + "." + v["zone"] + " A answers " + want + " (a CNAME line is not an address)\n" +
						"apply: none, the run waits for the resolver to answer it, up to two low TTLs",
					check: func(ctx context.Context) (bool, error) {
						return answers(ctx, digCommand(), resolver, v["name"]+"."+v["zone"], want)
					},
				}, "the new address is what the public sees"), engine.Limits{Poll: pollEvery, Within: 2*time.Duration(low)*time.Second + time.Minute}))
			}
			// Done when the TTL is back, which a record cut over days ago has too.
			return append(steps, engine.Purpose(patch("raise-ttl", "ttl", ttl, plain(func(r record) bool { return r.TTL >= ttl })),
				"a long TTL again, so resolvers cache the answer and the provider's servers are not asked all day")), nil
		},
	}
}

// recordURL is the record's address in the provider's API. The zone and name
// are validated, and escaped anyway.
func recordURL(api, zone, name string) string {
	return strings.TrimSuffix(api, "/") + "/zones/" + url.PathEscape(zone) + "/records/" + url.PathEscape(name)
}

// record is what the provider says about a record.
type record struct {
	Value    string    `json:"value"`
	TTL      int       `json:"ttl"`
	Modified time.Time `json:"modified_at"`
}

// recordDone makes the Done of a step that reads the record: it is done when
// done says so of the record. Anything but a 200 with a record is an error,
// never "not done": a record that can't be read is not a record to change.
func recordDone(u string, done func(record) (bool, error)) func(int, []byte) (bool, error) {
	return func(status int, body []byte) (bool, error) {
		if status != http.StatusOK {
			return false, &httpexec.StatusError{Method: http.MethodGet, URL: u, StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status))}
		}
		var r record
		if err := json.Unmarshal(body, &r); err != nil {
			return false, fmt.Errorf("the provider's answer is not a record: %w", err)
		}
		if r.Value == "" || r.TTL <= 0 || r.Modified.IsZero() {
			return false, errors.New("the provider's answer lacks the record's value, ttl or modified_at")
		}
		return done(r)
	}
}

// answers asks one resolver for a name and says whether an address in its
// answer is want. dig prints CNAME targets too: only lines that are addresses
// count.
func answers(ctx context.Context, exec shell.Executor, resolver, host, want string) (bool, error) {
	out, stderr, err := exec.Run(ctx, "dig", "@"+resolver, "+short", "+time=3", "+tries=1", host, "A")
	if err != nil {
		return false, fmt.Errorf("dig @%s: %w: %s", resolver, err, strings.TrimSpace(string(stderr)))
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if ip := net.ParseIP(strings.TrimSpace(line)); ip != nil && ip.String() == want {
			return true, nil
		}
	}
	return false, nil
}

// funcStep is a step of a function, for a step that only waits for something
// to be true. Its Apply is never run: the runner polls its check.
type funcStep struct {
	name, doc string
	check     func(ctx context.Context) (bool, error)
}

func (s *funcStep) Name() string { return s.name }

func (s *funcStep) Check(ctx context.Context, _ *engine.Env) (bool, error) { return s.check(ctx) }

func (s *funcStep) Apply(context.Context, *engine.Env) error {
	return errors.New(s.name + " only waits") // not reached: the runner polls the check
}

// Doc says what the step checks, for docs.
func (s *funcStep) Doc() string { return s.doc }

var (
	apiRE   = regexp.MustCompile(`^https://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)
	zoneRE  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	labelRE = regexp.MustCompile(`^(\*|@|[A-Za-z0-9_]([A-Za-z0-9_.-]{0,251}[A-Za-z0-9_])?)$`)
)

func checkAPI(s string) error {
	if !apiRE.MatchString(s) {
		return fmt.Errorf("%q is not an https API address such as https://dns.example.invalid/v1", s)
	}
	return nil
}

func checkToken(s string) error {
	if !secret.IsRef(s) {
		return errors.New("use a secret reference to the token, such as env:DNS_TOKEN, not the token itself")
	}
	return nil
}

func checkZone(s string) error {
	if !zoneRE.MatchString(s) {
		return fmt.Errorf("%q is not a zone name", s)
	}
	return nil
}

func checkLabel(s string) error {
	if !labelRE.MatchString(s) {
		return fmt.Errorf("%q is not a record name", s)
	}
	return nil
}

func checkIPv4(s string) error {
	if ip := net.ParseIP(s); ip == nil || ip.To4() == nil || strings.Contains(s, ":") || ip.String() != s {
		return fmt.Errorf("%q is not an IPv4 address in its usual form", s)
	}
	return nil
}

func checkTTL(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 60 || n > 86400 {
		return fmt.Errorf("%q is not a TTL from 60 to 86400 seconds", s)
	}
	return nil
}

func checkLowTTL(s string) error {
	if n, err := strconv.Atoi(s); err != nil || n < 30 || n > 3600 {
		return fmt.Errorf("%q is not a TTL from 30 to 3600 seconds", s)
	}
	return nil
}

func checkResolvers(s string) error {
	seen := map[string]bool{}
	for _, r := range strings.Split(s, ",") {
		if err := checkIPv4(r); err != nil {
			return fmt.Errorf("resolver %w", err)
		}
		if seen[r] {
			return fmt.Errorf("resolver %s is listed twice", r)
		}
		seen[r] = true
	}
	return nil
}
