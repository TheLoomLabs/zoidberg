package main

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/secret"
)

const token = "deploy-token-0123456789abcdef"

// world is a deploy platform with two services, as the real one is seen from
// outside. It keeps the state the real one would, so a step that does nothing,
// or a check that says done too soon, shows as a world in the wrong state.
type world struct {
	mu       sync.Mutex
	versions map[string]string  // service -> the version it runs
	rates    map[string]float64 // version -> the error rate while it runs
	// slow is how many readings of the health still show the old rate after
	// a version was put, as a platform whose window is still full of the old
	// failures does.
	slow, slowLeft int
	// drift is a version some other deploy puts on once the rollback is
	// made, as a pipeline that deploys again does.
	drift string
	// ignorePut answers a version change ok and does nothing.
	ignorePut bool
	// failPut makes that many version changes fail.
	failPut int
	// stateStatus and healthStatus answer a read with that status, when set;
	// stateBody and healthBody with that 200 body.
	stateStatus, healthStatus int
	stateBody, healthBody     string
	log                       []string // each change, in order
	requests                  []string // each request, as "METHOD host/path"
}

func newWorld() *world {
	return &world{
		versions: map[string]string{"checkout": "v42", "billing": "v7"},
		rates:    map[string]float64{"v42": 0.083, "v41": 0.002, "v7": 0.001, "v43": 0.001},
	}
}

func (w *world) puts() int {
	n := 0
	for _, l := range w.log {
		if strings.HasPrefix(l, "put ") {
			n++
		}
	}
	return n
}

func json200(v any) *http.Response {
	b, _ := json.Marshal(v)
	return httpexec.Response(200, string(b))
}

func (w *world) http(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, req.Method+" "+req.URL.Host+req.URL.Path)
	if req.Header.Get("Authorization") != "Bearer "+token {
		return httpexec.Response(401, `{"message":"bad token"}`), nil
	}
	m := regexp.MustCompile(`^/v1/services/([^/]+)(/health|/version)?$`).FindStringSubmatch(req.URL.Path)
	if req.URL.Host != "deploy.example.invalid" || m == nil {
		return httpexec.Response(404, ""), nil
	}
	svc, ok := w.versions[m[1]]
	if !ok {
		return httpexec.Response(404, `{"message":"no such service"}`), nil
	}
	switch {
	case req.Method == http.MethodGet && m[2] == "":
		if w.stateStatus != 0 {
			return httpexec.Response(w.stateStatus, `{"message":"unavailable"}`), nil
		}
		if w.stateBody != "" {
			return httpexec.Response(200, w.stateBody), nil
		}
		return json200(map[string]any{"version": svc}), nil
	case req.Method == http.MethodGet && m[2] == "/health":
		if w.healthStatus != 0 {
			return httpexec.Response(w.healthStatus, `{"message":"unavailable"}`), nil
		}
		if w.healthBody != "" {
			return httpexec.Response(200, w.healthBody), nil
		}
		if w.drift != "" && w.puts() > 0 {
			w.versions[m[1]] = w.drift
			svc = w.drift
		}
		rate := w.rates[svc]
		if w.slowLeft > 0 {
			w.slowLeft--
			rate = w.rates["v42"]
		}
		return json200(map[string]any{"error_rate": rate}), nil
	case req.Method == http.MethodPut && m[2] == "/version":
		if w.failPut > 0 {
			w.failPut--
			return httpexec.Response(502, `{"message":"try again"}`), nil
		}
		body, _ := io.ReadAll(req.Body)
		var put struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(body, &put) != nil || put.Version == "" || req.Header.Get("Content-Type") != "application/json" {
			return httpexec.Response(400, `{"message":"bad request"}`), nil
		}
		if w.ignorePut {
			return json200(map[string]any{"version": put.Version}), nil
		}
		w.versions[m[1]] = put.Version
		w.slowLeft = w.slow
		w.log = append(w.log, "put "+m[1]+" "+put.Version)
		return json200(map[string]any{"version": put.Version}), nil
	}
	return httpexec.Response(404, ""), nil
}

// rollback is the action run against w, with the real steps and fakes, and a
// wait that polls fast and gives up after 20 ms a minute.
func rollback(t *testing.T, w *world) *processtest.Tool {
	t.Helper()
	oldH, oldS, oldP, oldM := httpClient, secrets, pollEvery, minute
	t.Cleanup(func() { httpClient, secrets, pollEvery, minute = oldH, oldS, oldP, oldM })
	httpClient = &httpexec.Fake{Func: w.http}
	secrets = secret.Fake{"env:DEPLOY_TOKEN": token}
	pollEvery = time.Millisecond
	minute = 100 * time.Millisecond
	return processtest.New(t, serviceDeployRollback()).Answer("confirm-rollback", true).Answer("post-status-and-open-follow-up", true)
}

var values = cli.Values{
	"api": "https://deploy.example.invalid/v1", "token": "env:DEPLOY_TOKEN", "service": "checkout",
	"bad-version": "v42", "good-version": "v41", "max-error-percent": "1", "within": "1",
}

func with(v cli.Values, k, x string) cli.Values {
	out := cli.Values{}
	for a, b := range v {
		out[a] = b
	}
	out[k] = x
	return out
}

func TestRollbackPutsTheGoodVersionBack(t *testing.T) {
	w := newWorld()
	res := rollback(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("diagnose skipped", "confirm-rollback confirmed", "roll-back applied", "wait-for-recovery skipped", "post-status-and-open-follow-up confirmed")
	if w.versions["checkout"] != "v41" || w.versions["billing"] != "v7" || w.puts() != 1 {
		t.Errorf("versions %v, changes %v", w.versions, w.log)
	}
	// The token is only ever a header, and never in what the run says.
	if strings.Contains(res.Stdout+res.Stderr, token) {
		t.Error("the token is in the output")
	}
}

// The person is told what runs and how it fails before they are asked anything.
func TestRollbackShowsWhatItFoundBeforeAnyQuestion(t *testing.T) {
	res := rollback(t, newWorld()).Run(values)
	out := res.Stderr
	found, asked := strings.Index(out, "checkout runs v42 (the bad version), and 8.3% of its requests fail; the limit is 1%."), strings.Index(out, "Put checkout back")
	if found < 0 || asked < 0 || found > asked {
		t.Errorf("what was found (at %d) should come before the question (at %d):\n%s", found, asked, out)
	}
}

// The recovery is waited for: a platform whose window is still full of the old
// failures fails the check until it empties, and the run goes on after.
func TestRollbackWaitsUntilTheErrorRateIsUnderTheLimit(t *testing.T) {
	w := newWorld()
	w.slow = 4
	res := rollback(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("diagnose skipped", "confirm-rollback confirmed", "roll-back applied", "wait-for-recovery waiting", "wait-for-recovery waited", "post-status-and-open-follow-up confirmed")
	if !strings.Contains(res.Stderr, "checkout runs v41, and 8.3% of its requests fail") || !strings.Contains(res.Stderr, "checkout runs v41, and 0.2% of its requests fail") {
		t.Errorf("the wait did not say what it saw:\n%s", res.Stderr)
	}
}

// A rollback that doesn't bring the failures down is not a success: the run
// fails at the wait, after the time it was given, and the person's step is
// not reached.
func TestRollbackFailsWhenTheErrorRateStaysHigh(t *testing.T) {
	for name, rate := range map[string]float64{"just over the limit": 0.0101, "exactly at the limit": 0.01} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.rates["v41"] = rate
			res := rollback(t, w).Run(values)
			res.AssertFailed("wait-for-recovery", "")
			for _, s := range res.Steps() {
				if strings.HasPrefix(s, "post-status") {
					t.Errorf("%s was reached after a rollback that didn't work", s)
				}
			}
		})
	}
	// Just under the limit is recovered.
	w := newWorld()
	w.rates["v41"] = 0.0099
	rollback(t, w).Run(values).AssertOK()
}

// The reading shows which side of the limit a rate is on: just under and just
// over a limit of 1% do not both print as "1%".
func TestRollbackShowsTheRateToTwoDecimals(t *testing.T) {
	for rate, want := range map[float64]string{0.0099: "0.99% of its requests fail", 0.0104: "1.04% of its requests fail"} {
		w := newWorld()
		w.versions["checkout"] = "v41"
		w.rates["v41"] = rate
		res := rollback(t, w).Run(values)
		if !strings.Contains(res.Stderr, "checkout runs v41 (the version to go back to), and "+want) {
			t.Errorf("rate %v: the reading is not shown as %q in %q", rate, want, res.Stderr)
		}
	}
}

// A service that runs neither version has been changed since the alert, so
// the run stops before any question, and nothing is changed.
func TestRollbackRefusesAServiceOnAThirdVersion(t *testing.T) {
	w := newWorld()
	w.versions["checkout"] = "v43"
	res := rollback(t, w).Run(values)
	res.AssertFailed("diagnose", "neither v42 nor v41")
	if len(res.Asked()) != 0 || len(w.log) != 0 {
		t.Errorf("asked %v, changed %v", res.Asked(), w.log)
	}
}

// A rerun of a finished rollback changes nothing, and says what it found.
func TestRollbackRerunChangesNothing(t *testing.T) {
	w := newWorld()
	tool := rollback(t, w)
	tool.Run(values).AssertOK()
	before := len(w.log)
	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("diagnose skipped", "confirm-rollback confirmed", "roll-back skipped", "wait-for-recovery skipped", "post-status-and-open-follow-up confirmed")
	if len(w.log) != before {
		t.Errorf("the rerun changed %v", w.log[before:])
	}
	if !strings.Contains(res.Stderr, "checkout runs v41 (the version to go back to)") {
		t.Errorf("the rerun did not say what it found:\n%s", res.Stderr)
	}
}

// A dry run reads and changes nothing, and asks nothing.
func TestRollbackDryRunOnlyReads(t *testing.T) {
	w := newWorld()
	res := rollback(t, w).DryRun(values)
	res.AssertCode(0)
	for _, r := range w.requests {
		if !strings.HasPrefix(r, "GET ") {
			t.Errorf("a dry run sent %s", r)
		}
	}
	if len(res.Asked()) != 0 || len(w.log) != 0 || w.versions["checkout"] != "v42" {
		t.Errorf("asked %v, changed %v, runs %s", res.Asked(), w.log, w.versions["checkout"])
	}
}

// The person declines: nothing is changed.
func TestRollbackDeclinedChangesNothing(t *testing.T) {
	w := newWorld()
	res := rollback(t, w).Answer("confirm-rollback", false).Run(values)
	res.AssertAsked("confirm-rollback")
	if len(w.log) != 0 || w.versions["checkout"] != "v42" {
		t.Errorf("changed %v", w.log)
	}
}

// A failed change stops the run, and a rerun or --resume does it once.
func TestRollbackFailureThenRerun(t *testing.T) {
	w := newWorld()
	w.failPut = 1
	tool := rollback(t, w)
	res := tool.Run(values)
	res.AssertFailed("roll-back", "502")
	if w.versions["checkout"] != "v42" {
		t.Fatalf("runs %s", w.versions["checkout"])
	}
	tool.Run(values).AssertOK()
	if w.puts() != 1 || w.versions["checkout"] != "v41" {
		t.Errorf("changes %v, runs %s", w.log, w.versions["checkout"])
	}
}

// A platform that answers ok and changes nothing is a failure, not an
// "applied" the wait then builds on.
func TestRollbackAChangeThatDidNothingIsAFailureNotApplied(t *testing.T) {
	w := newWorld()
	w.ignorePut = true
	res := rollback(t, w).Run(values)
	res.AssertFailed("roll-back", "reading it back shows it did not happen")
	for _, s := range res.Steps() {
		if strings.HasPrefix(s, "wait-for-recovery") || strings.HasPrefix(s, "post-status") {
			t.Errorf("%s ran after a change that did nothing", s)
		}
	}
}

// --revert puts the bad version back where it was, and says what it can't undo.
func TestRollbackRevertPutsTheBadVersionBack(t *testing.T) {
	w := newWorld()
	tool := rollback(t, w)
	res := tool.Run(values)
	res.AssertOK()
	rev := tool.Revert(values, res.RunID())
	if w.versions["checkout"] != "v42" || w.puts() != 2 {
		t.Errorf("the revert left %s running, changes %v", w.versions["checkout"], w.log)
	}
	// The status that was posted and the follow-up are not taken back, and the
	// revert says so.
	out := rev.Stdout + rev.Stderr
	for _, want := range []string{`"step":"undo roll-back","result":"applied"`, `"step":"undo post-status-and-open-follow-up","result":"not-undone"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the revert did not report %s:\n%s", want, out)
		}
	}
	rev.AssertCode(1)
}

// What is not a version, a service or an address never reaches a request.
func TestRollbackRefusesValuesThatAreNotWhatTheyShouldBe(t *testing.T) {
	for k, bad := range map[string][]string{
		"service":           {"Check out", "../x", "checkout/health", "-x", ""},
		"bad-version":       {"v 42", "v42/../x", "v42?x=1", "-v", "v42\n"},
		"good-version":      {"v 41", "v41#x", "../v41"},
		"api":               {"http://deploy.example.invalid/v1", "https://a b", "ftp://x"},
		"token":             {token, "plain"},
		"max-error-percent": {"0", "51", "1.5", "x"},
		"within":            {"0", "61", "x"},
	} {
		for _, x := range bad {
			w := newWorld()
			res := rollback(t, w).Run(with(values, k, x))
			res.AssertCode(2)
			if len(w.requests) != 0 {
				t.Errorf("%s=%q sent %v", k, x, w.requests)
			}
		}
	}
	// The two versions must differ, and nothing is changed.
	w := newWorld()
	res := rollback(t, w).Run(with(values, "good-version", "v42"))
	if len(w.requests) != 0 || res.Result("diagnose") != "" {
		t.Errorf("the same version twice sent %v", w.requests)
	}
}

// The requests are the ones the platform expects, and a change is made once.
func TestRollbackRequests(t *testing.T) {
	w := newWorld()
	rollback(t, w).Run(values).AssertOK()
	var changes []string
	for _, r := range w.requests {
		if !strings.HasPrefix(r, "GET ") {
			changes = append(changes, r)
		}
	}
	if want := "PUT deploy.example.invalid/v1/services/checkout/version"; strings.Join(changes, "\n") != want {
		t.Errorf("the changes sent were %v, want %s", changes, want)
	}
}

// An answer that is not what it should be is an error, never "done" or "no
// failures": a health with no error_rate is not a service without failures.
func TestRollbackAnAnswerThatIsNotWhatItShouldBeIsAnError(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*world)
		step string
		want string
	}{
		"a platform that can't answer":      {func(w *world) { w.stateStatus = 500 }, "diagnose", "500"},
		"a platform that refuses the read":  {func(w *world) { w.stateStatus = 403 }, "diagnose", "403"},
		"a state with no version":           {func(w *world) { w.stateBody = `{}` }, "diagnose", "no version"},
		"a state that is not JSON":          {func(w *world) { w.stateBody = `ok` }, "diagnose", "no version"},
		"a health that can't answer":        {func(w *world) { w.healthStatus = 503 }, "diagnose", "503"},
		"a health with no error rate":       {func(w *world) { w.healthBody = `{}` }, "diagnose", "no error_rate"},
		"an error rate above 1":             {func(w *world) { w.healthBody = `{"error_rate": 8.3}` }, "diagnose", "no error_rate"},
		"an error rate below 0":             {func(w *world) { w.healthBody = `{"error_rate": -0.1}` }, "diagnose", "no error_rate"},
		"an error rate that is not numeric": {func(w *world) { w.healthBody = `{"error_rate": "low"}` }, "diagnose", "no error_rate"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			tc.edit(w)
			res := rollback(t, w).Run(values)
			res.AssertFailed(tc.step, tc.want)
			if len(w.log) != 0 {
				t.Errorf("a change was made on an answer that said nothing: %v", w.log)
			}
		})
	}
}

// A health that can't be read while waiting is a failure of the wait, not a
// recovery.
func TestRollbackAHealthThatFailsWhileWaitingIsNotARecovery(t *testing.T) {
	w := newWorld()
	w.slow = 1
	tool := rollback(t, w)
	// Reads fine for the diagnosis, and fails from the first change on.
	httpClient = &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/health") && w.puts() > 0 {
			return httpexec.Response(503, `{"message":"down"}`), nil
		}
		return w.http(req)
	}}
	res := tool.Run(values)
	res.AssertFailed("wait-for-recovery", "503")
}

// The wait is for the version that was put back, not for any version that
// fails less: a service that another deploy has moved on to a version that
// happens to be quiet has not recovered by the rollback.
func TestRollbackAServiceMovedOnDuringTheWaitHasNotRecovered(t *testing.T) {
	w := newWorld()
	w.drift = "v43"
	res := rollback(t, w).Run(values)
	res.AssertFailed("wait-for-recovery", "")
}

// What the wait says is each new reading once, not one line every poll.
func TestRollbackSaysEachReadingOnce(t *testing.T) {
	w := newWorld()
	w.slow = 6
	res := rollback(t, w).Run(values)
	res.AssertOK()
	if n := strings.Count(res.Stderr, "checkout runs v41, and 8.3% of its requests fail"); n != 1 {
		t.Errorf("the same reading was said %d times:\n%s", n, res.Stderr)
	}
}
