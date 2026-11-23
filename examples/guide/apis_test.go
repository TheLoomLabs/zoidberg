package main

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/httpexec"
	"github.com/TheLoomLabs/zoidberg/secret"
	"github.com/TheLoomLabs/zoidberg/shell"
)

// groupAPI answers the member list in pages of the given bodies, keyed by
// page URL, and accepts a POST.
func groupAPI(pages map[string]string) *httpexec.Fake {
	return &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost {
			return httpexec.Response(http.StatusCreated, ""), nil
		}
		body, ok := pages[req.URL.String()]
		if !ok {
			return httpexec.Response(http.StatusNotFound, ""), nil
		}
		return httpexec.Response(http.StatusOK, body), nil
	}}
}

const firstPage = "https://groups.example.com/v1/groups/ops/members?per_page=100"

func runMember(t *testing.T, api *httpexec.Fake) (string, error) {
	t.Helper()
	step, err := memberStep("ops", "ada")
	if err != nil {
		t.Fatal(err)
	}
	step.(*pagedStep).Exec = api
	step.(*pagedStep).Secrets = secret.Fake{"env:GROUPS_TOKEN": "tok-groups"}
	var out strings.Builder
	err = (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{Out: &out})
	return out.String(), err
}

func TestMemberStepFindsTheMemberOnALaterPage(t *testing.T) {
	api := groupAPI(map[string]string{
		firstPage: `{"items":[{"user":"bob"},{"user":"cy"}],"next":"https://groups.example.com/v1/groups/ops/members?page=2"}`,
		"https://groups.example.com/v1/groups/ops/members?page=2": `{"items":[{"user":"ada"}]}`,
	})
	out, err := runMember(t, api)
	if err != nil || out != "skipped     member-ada\n" {
		t.Fatalf("run = %q, %v", out, err)
	}
	reqs := api.Requests()
	if len(reqs) != 2 || reqs[1].Header.Get("Authorization") != "Bearer tok-groups" {
		t.Errorf("requests: %v", reqs)
	}
}

func TestMemberStepFollowsARelativeNext(t *testing.T) {
	api := groupAPI(map[string]string{
		firstPage: `{"items":[{"user":"bob"}],"next":"/v1/groups/ops/members?page=2"}`,
		"https://groups.example.com/v1/groups/ops/members?page=2": `{"items":[{"user":"ada"}]}`,
	})
	if out, err := runMember(t, api); err != nil || out != "skipped     member-ada\n" {
		t.Fatalf("run = %q, %v", out, err)
	}
	// Relative to another server is still another server.
	api = groupAPI(map[string]string{firstPage: `{"items":[],"next":"//elsewhere.example.net/steal"}`})
	if _, err := runMember(t, api); err == nil || !strings.Contains(err.Error(), "another server") {
		t.Fatalf("err = %v, want a refusal", err)
	}
}

func TestMemberStepNamesThePageThatFailed(t *testing.T) {
	api := groupAPI(map[string]string{ // page 2 is missing: 404
		firstPage: `{"items":[],"next":"/v1/groups/ops/members?page=2"}`,
	})
	_, err := runMember(t, api)
	want := "page 2: 404 Not Found"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q in it", err, want)
	}
	// The query, where an API's next link may carry a token, isn't shown.
	api = groupAPI(map[string]string{firstPage: `{"items":[],"next":"/v1/groups/ops/members?access_token=SECRET9"}`})
	if _, err := runMember(t, api); err == nil || strings.Contains(err.Error(), "SECRET9") {
		t.Errorf("err = %v; want an error without the query", err)
	}
}

// A next link that doesn't parse is reported without its text, which Go's
// parse error would quote with the token.
func TestMemberStepBadNextLinkShowsNoToken(t *testing.T) {
	api := groupAPI(map[string]string{
		firstPage: `{"items":[],"next":"https://groups.example.com:x/v1/groups/ops/members?access_token=SECRET9"}`,
	})
	_, err := runMember(t, api)
	if err == nil || strings.Contains(err.Error(), "SECRET9") || !strings.Contains(err.Error(), "page 1: the next link doesn't parse") {
		t.Errorf("err = %v, want the page and that the next link doesn't parse, without the token", err)
	}
}

// A token in a next link's query reaches no error, also from httpexec or
// the HTTP client, which hide a password in the URL they quote, and a
// 429's wait still reaches the run.
func TestMemberStepKeepsTheQueryOutOfEveryError(t *testing.T) {
	answers := map[string]func(req *http.Request) (*http.Response, error){
		"429": func(*http.Request) (*http.Response, error) {
			r := httpexec.Response(http.StatusTooManyRequests, "{}")
			r.Header.Set("Retry-After", "7")
			return r, nil
		},
		"dropped connection": func(req *http.Request) (*http.Response, error) {
			// As the HTTP client reports it: the URL with the password hidden.
			return nil, &url.Error{Op: "Get", URL: req.URL.Redacted(), Err: io.EOF}
		},
	}
	for _, base := range []string{firstPage, "https://svc:PASS7@groups.example.com/v1/groups/ops/members?per_page=100"} {
		for name, answer := range answers {
			api := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
				if req.URL.Query().Has("per_page") {
					return httpexec.Response(http.StatusOK, `{"items":[],"next":"/v1/groups/ops/members?page=2&access_token=SECRET9"}`), nil
				}
				return answer(req)
			}}
			step, err := memberStep("ops", "ada")
			if err != nil {
				t.Fatal(err)
			}
			step.(*pagedStep).CheckRequest.URL = base
			step.(*pagedStep).Exec = api
			step.(*pagedStep).Secrets = secret.Fake{"env:GROUPS_TOKEN": "tok-groups"}
			_, err = step.Check(t.Context(), &engine.Env{})
			if err == nil || strings.Contains(err.Error(), "SECRET9") || strings.Contains(err.Error(), "PASS7") ||
				!strings.HasPrefix(err.Error(), "page 2: ") {
				t.Errorf("%s, %s: err = %v; want page 2 named, without the query", base, name, err)
			}
			// The error still unwraps to httpexec's own, which carries the wait.
			if se, ok := errors.AsType[*httpexec.StatusError](err); name == "429" && (!ok || se.StatusCode != http.StatusTooManyRequests) {
				t.Errorf("429: the error no longer unwraps to httpexec's: %#v", err)
			}
		}
	}
}

func TestMemberStepAddsAMemberOnNoPage(t *testing.T) {
	api := groupAPI(map[string]string{
		firstPage: `{"items":[{"user":"bob"}],"next":"https://groups.example.com/v1/groups/ops/members?page=2"}`,
		"https://groups.example.com/v1/groups/ops/members?page=2": `{"items":[{"user":"cy"}]}`,
	})
	out, err := runMember(t, api)
	if err != nil || out != "applied     member-ada\n" {
		t.Fatalf("run = %q, %v", out, err)
	}
	reqs := api.Requests()
	if len(reqs) != 3 || reqs[2].Method != http.MethodPost {
		t.Errorf("requests: %v", reqs)
	}
}

func TestMemberStepFollowsNextOnlyOnTheSameServer(t *testing.T) {
	api := groupAPI(map[string]string{
		firstPage: `{"items":[],"next":"https://elsewhere.example.net/steal"}`,
	})
	_, err := runMember(t, api)
	if err == nil || !strings.Contains(err.Error(), "another server") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if reqs := api.Requests(); len(reqs) != 1 {
		t.Errorf("sent %d requests, want only the first page", len(reqs))
	}
}

func TestMemberStepStopsAtAnEndlessList(t *testing.T) {
	api := groupAPI(map[string]string{firstPage: `{"items":[],"next":"` + firstPage + `"}`})
	if _, err := runMember(t, api); err == nil || !strings.Contains(err.Error(), "more than 1000 pages") {
		t.Fatalf("err = %v", err)
	}
}

func TestIndexStep(t *testing.T) {
	api := &httpexec.Fake{Func: func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			return httpexec.Response(http.StatusNotFound, `{"error":"index_not_found_exception"}`), nil
		}
		return httpexec.Response(http.StatusOK, `{"acknowledged":true}`), nil
	}}
	step := indexStep("logs-2026", []byte(`{"settings":{"number_of_shards":1}}`))
	step.Exec = api
	step.Secrets = secret.Fake{"env:SEARCH_API_KEY": "key-1"}
	if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	reqs := api.Requests()
	if len(reqs) != 2 || reqs[1].Method != http.MethodPut || reqs[1].URL.String() != "https://search.example.com:9200/logs-2026" ||
		reqs[1].Header.Get("Authorization") != "ApiKey key-1" {
		t.Errorf("requests: %v", reqs)
	}
}

func TestTableStep(t *testing.T) {
	fake := &shell.Fake{Func: func(argv []string) ([]byte, []byte, error) {
		if slices.Contains(argv, "describe-table") {
			return nil, nil, &shell.ExitError{Argv: argv, Code: 254}
		}
		return nil, nil, nil
	}}
	step := tableStep("orders; rm -rf /")
	step.Exec = fake
	if err := (&engine.Runner{Steps: []engine.Step{step}}).Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatal(err)
	}
	calls := fake.Calls()
	if len(calls) != 2 || calls[1][0] != "sh" || calls[1][len(calls[1])-1] != "orders; rm -rf /" {
		t.Errorf("calls: %q", calls)
	}
}
