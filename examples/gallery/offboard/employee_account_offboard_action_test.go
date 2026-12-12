package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/TheLoomLabs/zoidberg/cli"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/processtest"
	"github.com/TheLoomLabs/zoidberg/secret"
)

const (
	idpToken    = "idp-token-0123456789abcdef"
	saasToken   = "saas-token-0123456789abcdef"
	githubToken = "github-token-0123456789abcdef"
)

// account is a person's account at one provider.
type account struct {
	id, userName, name, email, manager string
	active                             bool
}

// directory is a SCIM 2.0 service: the identity provider or the SaaS app.
type directory struct {
	accounts []*account
	// ignoreFilter answers every lookup with all the accounts, as a provider
	// that doesn't apply the filter does.
	ignoreFilter bool
	// omitActive leaves the active flag out of every user, and total
	// reports this many users when it is set, as a provider that pages does.
	omitActive bool
	total      int
}

// world is the identity provider, the SaaS app and GitHub as the test's fakes
// see them. It keeps the state the real ones would, so a step that does
// nothing, or a check that says done too soon, shows as a world in the wrong
// state.
type world struct {
	mu                           sync.Mutex
	idp                          directory
	saas                         directory
	sessions                     map[string]int  // identity provider user id -> open sessions
	members                      map[string]bool // GitHub login -> member of the organization
	invited                      map[string]bool // GitHub login -> invited, not yet a member
	breakAfterDelete, listBroken bool            // the sessions list fails once the sessions are deleted
	ignore                       string          // "idp", "sessions", "saas" or "github": that provider answers ok to a change and does nothing
	githubBody                   string          // answer a membership read with 200 and this body, when set
	// failPatch, failSessions and failRemove make that many attempts fail.
	failPatch, failSessions, failRemove int
	idpStatus                           int      // answer every identity provider request with this status, when set
	sessionsBody                        string   // answer a list of sessions with this body, when set
	githubStatus                        int      // answer a GitHub membership read with this status, when set
	log                                 []string // each change, in order
	requests                            []string // each request, as "METHOD host/path"
}

func newWorld() *world {
	return &world{
		idp: directory{accounts: []*account{
			{id: "u-1", userName: "jo.smith@example.invalid", name: "Jo Smith", email: "jo.smith@example.invalid", manager: "Maria Garcia", active: true},
			{id: "u-2", userName: "al.jones@example.invalid", name: "Al Jones", email: "al.jones@example.invalid", active: true},
		}},
		saas: directory{accounts: []*account{
			{id: "s-1", userName: "jo.smith@example.invalid", name: "Jo Smith", active: true},
			{id: "s-2", userName: "al.jones@example.invalid", name: "Al Jones", active: true},
		}},
		sessions: map[string]int{"u-1": 3, "u-2": 1},
		members:  map[string]bool{"josmith": true, "aljones": true},
		invited:  map[string]bool{},
	}
}

func (w *world) did(what string) { w.log = append(w.log, what) }

func (w *world) count(prefix string) int {
	n := 0
	for _, l := range w.log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

var filterRE = regexp.MustCompile(`^userName eq "(.*)"$`)

func json200(v any) *http.Response {
	b, _ := json.Marshal(v)
	return httpexec.Response(200, string(b))
}

// scim answers a SCIM 2.0 request for the directory d.
func (w *world) scim(d *directory, who string, req *http.Request) *http.Response {
	rest := req.URL.Path[strings.Index(req.URL.Path, "/scim/v2")+len("/scim/v2"):]
	switch {
	case req.Method == http.MethodGet && rest == "/Users":
		m := filterRE.FindStringSubmatch(req.URL.Query().Get("filter"))
		if m == nil {
			return httpexec.Response(400, `{"detail":"bad filter"}`)
		}
		var found []map[string]any
		for _, a := range d.accounts {
			if !d.ignoreFilter && !strings.EqualFold(a.userName, m[1]) {
				continue
			}
			u := map[string]any{"id": a.id, "userName": a.userName, "displayName": a.name, "active": a.active}
			if d.omitActive {
				delete(u, "active")
			}
			if a.email != "" {
				u["emails"] = []map[string]any{{"value": a.email, "primary": true}}
			}
			if a.manager != "" {
				u[scimEnterprise] = map[string]any{"manager": map[string]any{"displayName": a.manager}}
			}
			found = append(found, u)
		}
		total := len(found)
		if d.total != 0 {
			total = d.total
		}
		return json200(map[string]any{"totalResults": total, "Resources": found})
	case req.Method == http.MethodPatch && strings.HasPrefix(rest, "/Users/"):
		if w.failPatch > 0 {
			w.failPatch--
			return httpexec.Response(500, `{"detail":"try again"}`)
		}
		if req.Header.Get("Content-Type") != "application/scim+json" {
			return httpexec.Response(415, `{"detail":"want application/scim+json"}`)
		}
		if w.ignore == who {
			return json200(map[string]any{})
		}
		body, _ := io.ReadAll(req.Body)
		var patch struct {
			Schemas    []string `json:"schemas"`
			Operations []struct {
				Op    string `json:"op"`
				Path  string `json:"path"`
				Value *bool  `json:"value"`
			} `json:"Operations"`
		}
		if err := json.Unmarshal(body, &patch); err != nil || len(patch.Schemas) != 1 || patch.Schemas[0] != scimPatchOp ||
			len(patch.Operations) != 1 || patch.Operations[0].Op != "replace" || patch.Operations[0].Path != "active" || patch.Operations[0].Value == nil {
			return httpexec.Response(400, `{"detail":"bad patch"}`)
		}
		id := rest[len("/Users/"):]
		for _, a := range d.accounts {
			if a.id == id {
				a.active = *patch.Operations[0].Value
				w.did(who + " active=" + map[bool]string{true: "true", false: "false"}[a.active] + " " + id)
				return json200(map[string]any{"id": id, "active": a.active})
			}
		}
		return httpexec.Response(404, `{"detail":"no such user"}`)
	}
	return httpexec.Response(404, "")
}

func (w *world) http(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.requests = append(w.requests, req.Method+" "+req.URL.Host+req.URL.Path)
	bearer := func(token string) bool { return req.Header.Get("Authorization") == "Bearer "+token }
	switch req.URL.Host {
	case "idp.example.invalid":
		if !bearer(idpToken) {
			return httpexec.Response(401, `{"detail":"bad token"}`), nil
		}
		if w.idpStatus != 0 {
			return httpexec.Response(w.idpStatus, `{"detail":"unavailable"}`), nil
		}
		if strings.HasPrefix(req.URL.Path, "/scim/v2") {
			return w.scim(&w.idp, "idp", req), nil
		}
		m := regexp.MustCompile(`^/api/v1/users/([^/]+)/sessions$`).FindStringSubmatch(req.URL.Path)
		if m == nil {
			return httpexec.Response(404, ""), nil
		}
		switch req.Method {
		case http.MethodGet:
			if w.listBroken {
				return httpexec.Response(500, `{"detail":"down"}`), nil
			}
			if w.sessionsBody != "" {
				return httpexec.Response(200, w.sessionsBody), nil
			}
			list := []map[string]string{}
			for i := 0; i < w.sessions[m[1]]; i++ {
				list = append(list, map[string]string{"id": "s"})
			}
			return json200(map[string]any{"sessions": list}), nil
		case http.MethodDelete:
			if w.failSessions > 0 {
				w.failSessions--
				return httpexec.Response(500, `{"detail":"try again"}`), nil
			}
			if w.ignore == "sessions" {
				return httpexec.Response(204, ""), nil
			}
			w.sessions[m[1]] = 0
			w.listBroken = w.breakAfterDelete
			w.did("end-sessions " + m[1])
			return httpexec.Response(204, ""), nil
		}
	case "chat.example.invalid":
		if !bearer(saasToken) {
			return httpexec.Response(401, `{"detail":"bad token"}`), nil
		}
		return w.scim(&w.saas, "saas", req), nil
	case "github.example.invalid":
		if !bearer(githubToken) || req.Header.Get("Accept") != "application/vnd.github+json" || req.Header.Get("X-GitHub-Api-Version") == "" {
			return httpexec.Response(401, `{"message":"bad credentials"}`), nil
		}
		m := regexp.MustCompile(`^/api/v3/orgs/example/memberships/([^/]+)$`).FindStringSubmatch(req.URL.Path)
		if m == nil {
			return httpexec.Response(404, ""), nil
		}
		switch req.Method {
		case http.MethodGet:
			if w.githubStatus != 0 {
				return httpexec.Response(w.githubStatus, `{"message":"unavailable"}`), nil
			}
			if w.githubBody != "" {
				return httpexec.Response(200, w.githubBody), nil
			}
			if w.members[m[1]] {
				return httpexec.Response(200, `{"state":"active"}`), nil
			}
			if w.invited[m[1]] {
				return httpexec.Response(200, `{"state":"pending"}`), nil
			}
			return httpexec.Response(404, `{"message":"Not Found"}`), nil
		case http.MethodDelete:
			if w.failRemove > 0 {
				w.failRemove--
				return httpexec.Response(502, `{"message":"try again"}`), nil
			}
			if w.ignore == "github" {
				return httpexec.Response(200, ""), nil
			}
			delete(w.members, m[1])
			delete(w.invited, m[1])
			w.did("remove-member " + m[1])
			return httpexec.Response(204, ""), nil
		}
	}
	return httpexec.Response(404, ""), nil
}

// offboarding is the action run against w, with the real steps and fakes.
func offboarding(t *testing.T, w *world) *processtest.Tool {
	t.Helper()
	oldH, oldS := httpClient, secrets
	t.Cleanup(func() { httpClient, secrets = oldH, oldS })
	httpClient = &httpexec.Fake{Func: w.http}
	secrets = secret.Fake{"env:IDP_TOKEN": idpToken, "env:SAAS_TOKEN": saasToken, "env:GITHUB_TOKEN": githubToken}
	return processtest.New(t, employeeAccountOffboard()).Answer("confirm-offboarding", true).Answer("hand-over-equipment-and-files", true)
}

var values = cli.Values{
	"employee": "jo.smith@example.invalid", "github-login": "josmith",
	"scim-url": "https://idp.example.invalid/scim/v2", "idp-api": "https://idp.example.invalid/api/v1", "idp-token": "env:IDP_TOKEN",
	"saas-url": "https://chat.example.invalid/scim/v2", "saas-token": "env:SAAS_TOKEN",
	"github-api": "https://github.example.invalid/api/v3", "github-org": "example", "github-token": "env:GITHUB_TOKEN",
}

func with(v cli.Values, k, x string) cli.Values {
	out := cli.Values{}
	for a, b := range v {
		out[a] = b
	}
	out[k] = x
	return out
}

func TestOffboardCutsAccessInTheOrderThatMatters(t *testing.T) {
	w := newWorld()
	res := offboarding(t, w).Run(values)
	res.AssertOK()
	res.AssertSteps("find-employee skipped", "confirm-offboarding confirmed", "suspend-account applied", "end-sessions applied", "deactivate-saas-account applied", "remove-from-github applied", "hand-over-equipment-and-files confirmed")
	if want := "idp active=false u-1,end-sessions u-1,saas active=false s-1,remove-member josmith"; strings.Join(w.log, ",") != want {
		t.Errorf("changes were %v", w.log)
	}
	// Only the person named: the other employee keeps everything.
	if w.idp.accounts[0].active || w.sessions["u-1"] != 0 || w.saas.accounts[0].active || w.members["josmith"] {
		t.Errorf("Jo Smith still has access: %+v %v %+v %v", *w.idp.accounts[0], w.sessions, *w.saas.accounts[0], w.members)
	}
	if !w.idp.accounts[1].active || w.sessions["u-2"] != 1 || !w.saas.accounts[1].active || !w.members["aljones"] {
		t.Errorf("Al Jones lost access: %+v %v %+v %v", *w.idp.accounts[1], w.sessions, *w.saas.accounts[1], w.members)
	}
	out := res.Stdout + res.Stderr
	for _, s := range []string{idpToken, saasToken, githubToken} {
		if strings.Contains(out, s) {
			t.Errorf("the run's output holds a secret: %q", s)
		}
	}
}

// The person who confirms is shown who the account is before being asked,
// and what is asked is about that account.
func TestOffboardShowsWhoItIsBeforeAnyQuestion(t *testing.T) {
	w := newWorld()
	res := offboarding(t, w).Run(values)
	out := res.Stderr // what the person reads; stdout has the events
	who := strings.Index(out, "Jo Smith <jo.smith@example.invalid>")
	ask := strings.Index(out, "Offboard jo.smith@example.invalid")
	if who < 0 || ask < 0 || who > ask {
		t.Fatalf("the account is shown at %d and the question at %d:\n%s", who, ask, out)
	}
	for _, want := range []string{"manager    Maria Garcia", "status     active"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output has no %q:\n%s", want, out)
		}
	}
	// A person with no manager is shown as having none, not as an empty line.
	w = newWorld()
	res = offboarding(t, w).Run(with(values, "employee", "al.jones@example.invalid"))
	if out := res.Stderr; !strings.Contains(out, "manager    (none)") {
		t.Errorf("no manager is not said:\n%s", out)
	}
}

// A name that matches nothing, or more than one account, or that a provider
// answers with another person's account, is refused before the question, and
// nothing is changed.
func TestOffboardRefusesAnAccountItCannotTellFromOthers(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*world)
		who  string
		want string
	}{
		"nobody has that name": {func(*world) {}, "bo.nobody@example.invalid", "no account has the user name"},
		"two accounts have it": {func(w *world) {
			w.idp.accounts = append(w.idp.accounts, &account{id: "u-9", userName: "Jo.Smith@example.invalid", active: true})
		}, "jo.smith@example.invalid", "2 accounts have the user name"},
		"a provider that ignores the filter": {func(w *world) { w.idp.ignoreFilter = true }, "jo.smith@example.invalid", "did not apply the filter"},
		"an unavailable provider":            {func(w *world) { w.idpStatus = 503 }, "jo.smith@example.invalid", "503"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			tc.edit(w)
			res := offboarding(t, w).Run(with(values, "employee", tc.who))
			res.AssertFailed("find-employee", tc.want)
			if len(w.log) != 0 {
				t.Errorf("a refused run changed %v", w.log)
			}
			for _, s := range res.Steps() {
				if strings.HasPrefix(s, "confirm-offboarding") {
					t.Errorf("the question was asked: %v", res.Steps())
				}
			}
		})
	}
}

// A rerun after a finished offboarding changes nothing: only the gate and the
// person's step are asked again.
func TestOffboardARerunAfterAFinishedOffboardingChangesNothing(t *testing.T) {
	w := newWorld()
	tool := offboarding(t, w)
	tool.Run(values).AssertOK()
	before := len(w.log)
	res := tool.Run(values)
	res.AssertOK()
	res.AssertSteps("find-employee skipped", "confirm-offboarding confirmed", "suspend-account skipped", "end-sessions skipped", "deactivate-saas-account skipped", "remove-from-github skipped", "hand-over-equipment-and-files confirmed")
	if len(w.log) != before {
		t.Errorf("a second run did %v", w.log[before:])
	}
	if out := res.Stderr; !strings.Contains(out, "status     suspended") {
		t.Errorf("the rerun doesn't say the account is suspended:\n%s", out)
	}
}

// A dry run reads everything and changes nothing, and asks nothing.
func TestOffboardADryRunChangesNothing(t *testing.T) {
	w := newWorld()
	res := offboarding(t, w).DryRun(values)
	res.AssertOK()
	if len(w.log) != 0 {
		t.Errorf("a dry run did %v", w.log)
	}
	if len(res.Asked()) != 0 {
		t.Errorf("a dry run asked %v", res.Asked())
	}
	for _, s := range w.requests {
		if !strings.HasPrefix(s, "GET ") {
			t.Errorf("a dry run sent %s", s)
		}
	}
}

// An app with no account for the person has nothing to do, and a person with
// no GitHub login never touches GitHub.
func TestOffboardWhatThePersonDoesNotHaveIsLeftAlone(t *testing.T) {
	w := newWorld()
	w.saas.accounts = w.saas.accounts[1:] // no account for Jo in the SaaS app
	res := offboarding(t, w).Run(with(values, "github-login", ""))
	res.AssertOK()
	res.AssertSteps("find-employee skipped", "confirm-offboarding confirmed", "suspend-account applied", "end-sessions applied", "deactivate-saas-account skipped", "remove-from-github skipped", "hand-over-equipment-and-files confirmed")
	for _, r := range w.requests {
		if strings.Contains(r, "github.example.invalid") {
			t.Errorf("a request went to GitHub: %s", r)
		}
	}
	if !w.members["josmith"] || !w.members["aljones"] {
		t.Errorf("GitHub members changed: %v", w.members)
	}
}

// Two accounts in the SaaS app are not guessed between.
func TestOffboardTwoSaaSAccountsAreNotGuessedBetween(t *testing.T) {
	w := newWorld()
	w.saas.accounts = append(w.saas.accounts, &account{id: "s-9", userName: "jo.smith@example.invalid", active: true})
	res := offboarding(t, w).Run(values)
	res.AssertFailed("deactivate-saas-account", "2 accounts")
	for _, a := range w.saas.accounts {
		if !a.active {
			t.Errorf("an account was deactivated: %+v", *a)
		}
	}
	for _, s := range res.Steps() {
		if strings.HasPrefix(s, "remove-from-github") {
			t.Errorf("the run went on: %v", res.Steps())
		}
	}
}

// A failure at any change is finished by --resume or by a rerun, and nothing
// that was done is done again.
func TestOffboardAFailureIsFinishedByResumeOrByARerun(t *testing.T) {
	for _, failure := range []string{"suspend", "sessions", "github"} {
		for _, again := range []string{"resume", "rerun"} {
			t.Run(failure+"/"+again, func(t *testing.T) {
				w := newWorld()
				failed := map[string]string{"suspend": "suspend-account", "sessions": "end-sessions", "github": "remove-from-github"}[failure]
				switch failure {
				case "suspend":
					w.failPatch = 1
				case "sessions":
					w.failSessions = 1
				case "github":
					w.failRemove = 1
				}
				tool := offboarding(t, w)
				tool.Run(values).AssertFailed(failed, "")
				if again == "resume" {
					tool.Resume(values).AssertOK()
				} else {
					tool.Run(values).AssertOK()
				}
				for _, what := range []string{"idp active=false", "end-sessions", "saas active=false", "remove-member"} {
					if n := w.count(what); n != 1 {
						t.Errorf("%s happened %d times: %v", what, n, w.log)
					}
				}
			})
		}
	}
}

// The order is the point: when the account can't be suspended, nothing after
// it is cut, so a person who can still sign in keeps everything else.
func TestOffboardNothingIsCutWhenTheSuspensionFails(t *testing.T) {
	w := newWorld()
	w.failPatch = 1
	offboarding(t, w).Run(values).AssertFailed("suspend-account", "500")
	if len(w.log) != 0 || w.sessions["u-1"] != 3 || !w.members["josmith"] {
		t.Errorf("changes were %v, sessions %v, members %v", w.log, w.sessions, w.members)
	}
}

func TestOffboardADeclinedGateChangesNothing(t *testing.T) {
	w := newWorld()
	res := offboarding(t, w).Answer("confirm-offboarding", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	if len(w.log) != 0 {
		t.Errorf("a declined gate did %v", w.log)
	}
}

// The person's step is asked on every run: nothing can read it back.
func TestOffboardTheEquipmentIsAPersonsWork(t *testing.T) {
	w := newWorld()
	res := offboarding(t, w).Answer("hand-over-equipment-and-files", false).Run(values)
	res.AssertCode(cli.ExitFailed)
	res.AssertAsked("confirm-offboarding", "hand-over-equipment-and-files")
}

// A revert gives back what can be given back, the wrong person caught early:
// the sign-in and the SaaS account. Ended sessions and a removed GitHub member
// are not given back, and the revert says so.
func TestOffboardARevertReactivatesAndSaysWhatItCannotUndo(t *testing.T) {
	w := newWorld()
	tool := offboarding(t, w)
	run := tool.Run(values)
	run.AssertOK()
	res := tool.Revert(values, run.RunID())
	res.AssertCode(cli.ExitFailed)
	if !w.idp.accounts[0].active || !w.saas.accounts[0].active {
		t.Errorf("the accounts are not active again: %+v %+v", *w.idp.accounts[0], *w.saas.accounts[0])
	}
	if w.sessions["u-1"] != 0 || w.members["josmith"] {
		t.Errorf("the revert gave back sessions %v or GitHub members %v, which it can't", w.sessions, w.members)
	}
	steps := strings.Join(res.Steps(), ",")
	for _, want := range []string{"undo remove-from-github not-undone", "undo end-sessions not-undone", "undo suspend-account applied", "undo deactivate-saas-account applied"} {
		if !strings.Contains(steps, want) {
			t.Errorf("the revert's steps have no %q: %v", want, res.Steps())
		}
	}
}

// Every value that reaches a filter, a path or a request is refused when it
// doesn't belong.
func TestOffboardRefusesValuesThatCouldBecomeFiltersOrPaths(t *testing.T) {
	for field, bad := range map[string][]string{
		"employee":     {`jo" or userName pr`, `jo"x`, "jo smith", "jo\\x", "../x", "-jo", "jo;id", "$(id)", "jo/smith", "jo?x=1", ""},
		"github-login": {"jo smith", "jo/x", "-jo", "jo-", "jo--smith", "jo;id", "../x"},
		"scim-url":     {"http://idp.example.invalid/scim/v2", "https://a b", "https://x/y?z=1"},
		"idp-api":      {"http://idp.example.invalid/api/v1", "https://a b"},
		"idp-token":    {idpToken, "plain"},
		"saas-url":     {"http://chat.example.invalid/scim/v2", "https://a b"},
		"saas-token":   {saasToken, "plain"},
		"github-api":   {"http://github.example.invalid/api/v3", "https://a b"},
		"github-org":   {"ex ample", "../x", "-x", "x/y"},
		"github-token": {githubToken, "plain"},
	} {
		for _, v := range bad {
			w := newWorld()
			if res := offboarding(t, w).Run(with(values, field, v)); res.Err == nil {
				t.Errorf("%s %q was accepted", field, v)
			}
			if len(w.log) != 0 || len(w.requests) != 0 {
				t.Errorf("%s %q ran something", field, v)
			}
		}
	}
}

// What is sent: the filter names the account exactly (and escapes it), the
// tokens go as bearer tokens, and each change is the one the provider's
// documentation gives.
func TestOffboardRequests(t *testing.T) {
	w := newWorld()
	var urls []string
	tool := offboarding(t, w)
	httpClient = &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/Users") {
			urls = append(urls, req.URL.RawQuery)
		}
		return w.http(req)
	}}
	tool.Run(with(values, "employee", "jo+smith@example.invalid")).AssertFailed("find-employee", "no account has the user name")
	if len(urls) == 0 {
		t.Fatal("no lookup was sent")
	}
	if got, _ := url.QueryUnescape(urls[0]); got != `filter=userName eq "jo+smith@example.invalid"` {
		t.Errorf("the lookup was %q", urls[0])
	}
	if strings.Contains(urls[0], " ") || strings.Contains(urls[0], `"`) {
		t.Errorf("the lookup is not escaped: %q", urls[0])
	}
	w = newWorld()
	offboarding(t, w).Run(values).AssertOK()
	want := []string{"PATCH idp.example.invalid/scim/v2/Users/u-1", "DELETE idp.example.invalid/api/v1/users/u-1/sessions", "PATCH chat.example.invalid/scim/v2/Users/s-1", "DELETE github.example.invalid/api/v3/orgs/example/memberships/josmith"}
	var changes []string
	for _, r := range w.requests {
		if !strings.HasPrefix(r, "GET ") {
			changes = append(changes, r)
		}
	}
	if strings.Join(changes, "\n") != strings.Join(want, "\n") {
		t.Errorf("the changes sent were:\n%s\nwant:\n%s", strings.Join(changes, "\n"), strings.Join(want, "\n"))
	}
}

// An answer that isn't what it should be is an error, never "nothing there"
// or "already done": an account with no active flag is not taken for a
// suspended one, a page of a longer list is not taken for the whole list, a
// list of sessions that isn't one is not taken for none, and a GitHub that
// can't answer is not taken for "not a member".
func TestOffboardAnAnswerThatIsNotWhatItShouldBeIsAnErrorNotDone(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*world)
		step string
		want string
	}{
		"a user with no active flag":       {func(w *world) { w.idp.omitActive = true }, "find-employee", "no active flag"},
		"a page of a longer list":          {func(w *world) { w.idp.total = 5 }, "find-employee", "not a list"},
		"sessions that are not a list":     {func(w *world) { w.sessionsBody = `{}` }, "end-sessions", "not a list of sessions"},
		"a GitHub that can't answer":       {func(w *world) { w.githubStatus = 500 }, "remove-from-github", "500"},
		"a GitHub that refuses the read":   {func(w *world) { w.githubStatus = 403 }, "remove-from-github", "403"},
		"a GitHub that sends us elsewhere": {func(w *world) { w.githubStatus = 302 }, "remove-from-github", "302"},
		"a membership with no known state": {func(w *world) { w.githubBody = `{"state":"unknown"}` }, "remove-from-github", "active or pending"},
		"a membership that is not JSON":    {func(w *world) { w.githubBody = `ok` }, "remove-from-github", "active or pending"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			tc.edit(w)
			res := offboarding(t, w).Run(values)
			res.AssertFailed(tc.step, tc.want)
			if tc.step == "remove-from-github" && w.count("remove-member") != 0 {
				t.Errorf("a member was removed on an answer that said nothing: %v", w.log)
			}
		})
	}
}

// A dry run says what a step would do before anything is done, so two
// accounts in the SaaS app are refused by its check, not first by its apply.
func TestOffboardADryRunRefusesTwoSaaSAccounts(t *testing.T) {
	w := newWorld()
	w.saas.accounts = append(w.saas.accounts, &account{id: "s-9", userName: "jo.smith@example.invalid", active: true})
	offboarding(t, w).DryRun(values).AssertFailed("deactivate-saas-account", "2 accounts")
}

// A person invited and not yet a member could still accept the invitation
// after they have left, so the membership step cancels it.
func TestOffboardCancelsAnInvitationNotYetAccepted(t *testing.T) {
	w := newWorld()
	w.members["josmith"] = false
	w.invited["josmith"] = true
	res := offboarding(t, w).Run(values)
	res.AssertSteps("find-employee skipped", "confirm-offboarding confirmed", "suspend-account applied", "end-sessions applied", "deactivate-saas-account applied", "remove-from-github applied", "hand-over-equipment-and-files confirmed")
	if w.invited["josmith"] || w.count("remove-member") != 1 {
		t.Errorf("the invitation stands: %v, changes %v", w.invited, w.log)
	}
}

// A provider that answers "ok" and changes nothing must not be reported as
// applied: each change is read back, and the run stops at that step, so
// nothing later is built on it.
func TestOffboardAChangeThatDidNothingIsAFailureNotApplied(t *testing.T) {
	order := []string{"suspend-account", "end-sessions", "deactivate-saas-account", "remove-from-github"}
	for ignore, step := range map[string]string{"idp": order[0], "sessions": order[1], "saas": order[2], "github": order[3]} {
		t.Run(step, func(t *testing.T) {
			w := newWorld()
			w.ignore = ignore
			res := offboarding(t, w).Run(values)
			res.AssertFailed(step, "reading it back shows it did not happen")
			after := false
			for _, s := range order {
				if after && res.Result(s) != "" {
					t.Errorf("%s ran after %s, which did nothing", s, step)
				}
				after = after || s == step
			}
		})
	}
}

// A read-back that can't be made is not taken for "done": the sessions were
// deleted, and the list that would say so then fails.
func TestOffboardAReadBackThatFailsIsAFailureNotApplied(t *testing.T) {
	w := newWorld()
	w.breakAfterDelete = true
	offboarding(t, w).Run(values).AssertFailed("end-sessions", "reading it back failed")
}
