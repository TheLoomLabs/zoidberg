package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
)

const token = "tok-dns-0123456789abcdef"

// world is the DNS provider and the public resolvers as the test's fakes see
// them. It keeps the state the real ones would, so a step that does nothing,
// or a check that says done too soon, shows as a record in the wrong state.
type world struct {
	mu sync.Mutex
	// The record at the provider.
	value    string
	ttl      int
	modified time.Time
	// patches are the changes the provider accepted, in order: "ttl=60",
	// "value=192.0.2.20". failPatch makes that many of the changes to a field
	// fail with a 500.
	patches   []string
	failPatch map[string]int
	status    int // answer every request with this status, when set
	// The clock: every call moves it on, so waiting out a TTL takes a few polls.
	clock time.Time
	// Each resolver answers with the old address for this many questions, and
	// with a CNAME line holding the new address's digits before that when
	// cname is set.
	resolvers map[string]int
	asked     map[string]int
	cname     bool
}

func newWorld() *world {
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	return &world{
		value: "192.0.2.10", ttl: 3600, modified: start.Add(-30 * 24 * time.Hour),
		clock: start, failPatch: map[string]int{},
		resolvers: map[string]int{"1.1.1.1": 2, "9.9.9.9": 0}, asked: map[string]int{},
	}
}

// tick is the clock the process reads: ten minutes pass at each look.
func (w *world) tick() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clock = w.clock.Add(10 * time.Minute)
	return w.clock
}

func (w *world) patchCount(prefix string) int {
	n := 0
	for _, p := range w.patches {
		if strings.HasPrefix(p, prefix) {
			n++
		}
	}
	return n
}

func (w *world) do(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if req.Header.Get("Authorization") != "Bearer "+token {
		return httpexec.Response(401, `{"error":"bad token"}`), nil
	}
	if req.URL.Path != "/v1/zones/example.invalid/records/www" {
		return httpexec.Response(404, `{"error":"no such record"}`), nil
	}
	if w.status != 0 {
		return httpexec.Response(w.status, `{"error":"unavailable"}`), nil
	}
	switch req.Method {
	case http.MethodGet:
		b, _ := json.Marshal(map[string]any{"value": w.value, "ttl": w.ttl, "modified_at": w.modified})
		return httpexec.Response(200, string(b)), nil
	case http.MethodPatch:
		body, _ := io.ReadAll(req.Body)
		var change map[string]any
		if err := json.Unmarshal(body, &change); err != nil || len(change) != 1 {
			return httpexec.Response(400, `{"error":"bad change"}`), nil
		}
		for field, v := range change {
			if w.failPatch[field] > 0 {
				w.failPatch[field]--
				return httpexec.Response(500, `{"error":"try again"}`), nil
			}
			switch field {
			case "ttl":
				w.ttl = int(v.(float64))
			case "value":
				w.value = v.(string)
			default:
				return httpexec.Response(400, `{"error":"unknown field"}`), nil
			}
			w.patches = append(w.patches, fmt.Sprintf("%s=%v", field, v))
		}
		w.clock = w.clock.Add(time.Minute)
		w.modified = w.clock
		return httpexec.Response(200, "{}"), nil
	}
	return httpexec.Response(405, ""), nil
}

// dig answers a resolver's question: the old address until the resolver has
// been asked enough times, a CNAME line before the address when cname is set.
func (w *world) dig(argv []string) ([]byte, []byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if argv[0] != "dig" || len(argv) < 5 || !strings.HasPrefix(argv[1], "@") {
		return nil, []byte("unexpected command"), errors.New("exit status 1")
	}
	r := strings.TrimPrefix(argv[1], "@")
	w.asked[r]++
	addr := "192.0.2.10" // what the caches still hold
	if w.asked[r] > w.resolvers[r] {
		addr = w.value
	}
	if w.cname {
		return []byte("192.0.2.20.cdn.example.invalid.\n" + addr + "\n"), nil, nil
	}
	return []byte(addr + "\n"), nil, nil
}

// cutover is the action run against w, with the real steps, a fake provider
// and fake resolvers.
func cutover(t *testing.T, w *world) *processtest.Tool {
	t.Helper()
	oldC, oldS, oldD, oldN, oldP := dnsClient, dnsSecrets, digCommand, now, pollEvery
	t.Cleanup(func() { dnsClient, dnsSecrets, digCommand, now, pollEvery = oldC, oldS, oldD, oldN, oldP })
	dnsClient = &httpexec.Fake{Func: w.do}
	dnsSecrets = secret.Fake{"env:DNS_TOKEN": token}
	digCommand = func() shell.Executor { return &shell.Fake{Func: w.dig} }
	now = w.tick
	pollEvery = time.Millisecond
	return processtest.New(t, dnsRecordCutover()).Answer("confirm-cutover", true).Answer("confirm-switch", true)
}

var values = cli.Values{
	"api": "https://dns.example.invalid/v1", "token": "env:DNS_TOKEN",
	"zone": "example.invalid", "name": "www", "new-value": "192.0.2.20",
}

func TestCutoverRunsEveryStepInOrder(t *testing.T) {
	w := newWorld()
	res := cutover(t, w).Run(values)
	res.AssertOK()
	steps := res.Steps()
	order := []string{"check-record skipped", "confirm-cutover confirmed", "lower-ttl applied", "wait-old-ttl waited", "confirm-switch confirmed", "change-record applied",
		"verify-1.1.1.1 waited", "verify-9.9.9.9 skipped", "raise-ttl applied"}
	pos := -1
	for _, want := range order {
		i := slices.Index(steps, want)
		if i < 0 || i < pos {
			t.Fatalf("steps %v lack %q after position %d", steps, want, pos)
		}
		pos = i
	}
	if want := []string{"ttl=60", "value=192.0.2.20", "ttl=3600"}; !slices.Equal(w.patches, want) {
		t.Errorf("changes were %v, want %v", w.patches, want)
	}
	if w.value != "192.0.2.20" || w.ttl != 3600 {
		t.Errorf("record after the run: %s ttl %d", w.value, w.ttl)
	}
	if w.asked["1.1.1.1"] < 3 {
		t.Errorf("resolver 1.1.1.1 was asked %d times, but caches held the old address for 2", w.asked["1.1.1.1"])
	}
	// The token is only ever a header, and never in what the run says.
	if strings.Contains(res.Stdout+res.Stderr, token) {
		t.Error("the run's output holds the token")
	}
}

// A finished cutover is not done again: its TTL isn't lowered, nothing waits
// and nothing changes. The gates ask again, as they always do.
func TestCutoverARerunAfterAFinishedCutoverChangesNothing(t *testing.T) {
	w := newWorld()
	tool := cutover(t, w)
	tool.Run(values).AssertOK()
	before := len(w.patches)
	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("check-record skipped", "confirm-cutover confirmed", "lower-ttl skipped", "wait-old-ttl skipped", "confirm-switch confirmed", "change-record skipped",
		"verify-1.1.1.1 skipped", "verify-9.9.9.9 skipped", "raise-ttl skipped")
	if len(w.patches) != before {
		t.Errorf("a second run changed %v", w.patches[before:])
	}
}

// A failure after the TTL was lowered or after the change is finished by
// --resume or by a rerun without lowering, waiting or changing again.
func TestCutoverAFailureIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, field := range []string{"value", "ttl-raise"} {
		for _, again := range []string{"resume", "rerun"} {
			t.Run(field+"/"+again, func(t *testing.T) {
				w := newWorld()
				tool := cutover(t, w)
				failedStep := "change-record"
				if field == "value" {
					w.failPatch["value"] = 1
				} else {
					// The provider refuses the second TTL change: the raise.
					w.failPatch["ttl"] = 0
					failedStep = "raise-ttl"
					tool = cutover(t, w)
					orig := dnsClient
					dnsClient = &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
						if req.Method == http.MethodPatch && w.value == "192.0.2.20" && w.failPatch["raise"] == 0 {
							w.failPatch["raise"] = 1
							return httpexec.Response(500, `{"error":"try again"}`), nil
						}
						return orig.(*httpexec.Fake).Do(req)
					}}
				}
				res := tool.Run(values)
				res.AssertFailed(failedStep, "500")
				if again == "resume" {
					res = tool.Resume(values)
				} else {
					res = tool.Run(values)
				}
				res.AssertOK()
				if n := w.patchCount("ttl=60"); n != 1 {
					t.Errorf("the TTL was lowered %d times: %v", n, w.patches)
				}
				if n := w.patchCount("value="); n != 1 {
					t.Errorf("the record was changed %d times: %v", n, w.patches)
				}
				if w.value != "192.0.2.20" || w.ttl != 3600 {
					t.Errorf("record after finishing: %s ttl %d", w.value, w.ttl)
				}
			})
		}
	}
}

// A record whose TTL is longer than --ttl would be waited on for less than its
// caches hold the old address, and then put back at the shorter TTL: the run
// stops before changing anything and says which --ttl to pass, and with it the
// run goes through.
func TestCutoverARecordWithALongerTTLThanTheFlagIsRefused(t *testing.T) {
	w := newWorld()
	w.ttl = 86400
	res := cutover(t, w).Run(values)
	// Refused by a check before the first question, so nobody answered one.
	res.AssertFailed("check-record", "--ttl 86400")
	if len(w.patches) != 0 || slices.Contains(res.Steps(), "confirm-cutover confirmed") {
		t.Errorf("a refused run changed %v and asked %v", w.patches, res.Steps())
	}
	w = newWorld()
	w.ttl = 86400
	vals := cli.Values{"ttl": "86400"}
	for k, x := range values {
		vals[k] = x
	}
	cutover(t, w).Run(vals).AssertOK()
	if w.ttl != 86400 || w.value != "192.0.2.20" {
		t.Errorf("record after the run: %s ttl %d", w.value, w.ttl)
	}
}

func with(v cli.Values, k, x string) cli.Values {
	out := cli.Values{}
	for a, b := range v {
		out[a] = b
	}
	out[k] = x
	return out
}

// --low-ttl must be below --ttl: refused before anything runs.
func TestCutoverRefusesALowTTLThatIsNotBelowTheTTL(t *testing.T) {
	for _, low := range []string{"600", "700"} {
		w := newWorld()
		vals := with(with(values, "ttl", "600"), "low-ttl", low)
		w.ttl = 600
		res := cutover(t, w).Run(vals)
		res.AssertFailed("check-record", "must be below --ttl 600")
		if len(w.patches) != 0 || len(w.asked) != 0 || slices.Contains(res.Steps(), "confirm-cutover confirmed") {
			t.Errorf("--low-ttl %s: changes %v, steps %v", low, w.patches, res.Steps())
		}
	}
	w := newWorld()
	w.ttl = 600
	cutover(t, w).Run(with(with(values, "ttl", "600"), "low-ttl", "60")).AssertOK()
}

// A person who declines either question changes nothing past it.
func TestCutoverDeclinedGates(t *testing.T) {
	w := newWorld()
	res := cutover(t, w).Answer("confirm-cutover", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if len(w.patches) != 0 {
		t.Errorf("a declined first gate changed %v", w.patches)
	}

	w = newWorld()
	res = cutover(t, w).Answer("confirm-switch", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if want := []string{"ttl=60"}; !slices.Equal(w.patches, want) || w.value != "192.0.2.10" {
		t.Errorf("a declined switch left %v, value %s", w.patches, w.value)
	}
}

// A CNAME line holding the new address's digits is not the address: the
// resolver isn't done until an address line says so.
func TestCutoverACnameLineIsNotTheAddress(t *testing.T) {
	w := newWorld()
	w.cname = true
	w.resolvers = map[string]int{"1.1.1.1": 3, "9.9.9.9": 3}
	cutover(t, w).Run(values).AssertOK()
	if w.asked["1.1.1.1"] < 4 || w.asked["9.9.9.9"] < 4 {
		t.Errorf("the resolvers were asked %v times: a CNAME line ended the wait", w.asked)
	}
}

// Anything but a record is an error, not "not done".
func TestCutoverARecordThatCantBeReadFailsTheRun(t *testing.T) {
	for name, edit := range map[string]func(*world, cli.Values){
		"provider down":  func(w *world, v cli.Values) { w.status = 503 },
		"no such record": func(w *world, v cli.Values) { v["name"] = "missing" },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			v := cli.Values{}
			for k, x := range values {
				v[k] = x
			}
			edit(w, v)
			res := cutover(t, w).Run(v)
			if res.Err == nil || res.Code != cli.ExitFailed {
				t.Fatalf("run ended with %v", res.Err)
			}
			if len(w.patches) != 0 {
				t.Errorf("a record that can't be read was changed: %v", w.patches)
			}
		})
	}
	// A wrong token is refused by the provider and fails the run.
	w := newWorld()
	tool := cutover(t, w)
	dnsSecrets = secret.Fake{"env:DNS_TOKEN": "tok-another-0123456789abcdef"}
	if res := tool.Run(values); res.Err == nil || len(w.patches) != 0 {
		t.Errorf("a wrong token: %v, changes %v", res.Err, w.patches)
	}
}

func TestCutoverRefusesValuesThatCouldBecomeRequestsOrCommands(t *testing.T) {
	for field, bad := range map[string][]string{
		"api":       {"http://dns.example.invalid/v1", "https://a b/v1", "https://dns.example.invalid/v1?x=1", "dns.example.invalid"},
		"token":     {token, "plain", "env:"},
		"zone":      {"example.invalid;id", "a b", "../x", "-x"},
		"name":      {"../x", "a/b", "w w", "www;id", "$(id)"},
		"new-value": {"192.0.2.20; id", "999.1.1.1", "::1", "192.000.002.020", "192.0.2", "1.1.1.1 "},
		"ttl":       {"59", "86401", "x", "3600; id"},
		"low-ttl":   {"29", "3601", "x"},
		"resolvers": {"1.1.1.1,1.1.1.1", "1.1.1.1;id", "dns.example.invalid", "1.1.1.1,"},
	} {
		for _, v := range bad {
			w := newWorld()
			vals := cli.Values{}
			for k, x := range values {
				vals[k] = x
			}
			vals[field] = v
			if res := cutover(t, w).Run(vals); res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(w.patches) != 0 || len(w.asked) != 0 {
				t.Errorf("%s %q ran something", field, v)
			}
		}
	}
}

func TestAnswers(t *testing.T) {
	for _, c := range []struct {
		out  string
		want bool
	}{
		{"192.0.2.20\n", true},
		{"cdn.example.invalid.\n192.0.2.20\n", true},
		{"192.0.2.10\n192.0.2.20\n", true},
		{"192.0.2.20.cdn.example.invalid.\n", false},
		{"192.0.2.10\n", false},
		{"", false},
		{";; connection timed out; no servers could be reached\n", false},
		{"192.0.2.200\n", false},
	} {
		got, err := answers(t.Context(), &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return []byte(c.out), nil, nil }}, "1.1.1.1", "www.example.invalid", "192.0.2.20")
		if err != nil || got != c.want {
			t.Errorf("answers(%q) = %v, %v; want %v", c.out, got, err, c.want)
		}
	}
	// A dig that fails is an error, never "the resolver hasn't answered yet".
	if _, err := answers(t.Context(), &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return nil, []byte("no dig"), errors.New("exit status 9") }}, "1.1.1.1", "www.example.invalid", "192.0.2.20"); err == nil {
		t.Error("a failing dig was not an error")
	}
}
