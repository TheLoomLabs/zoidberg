package httpexec

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/secret"
)

const ticketsAPI = "https://tickets.example.com"

// ticketAPI is a small ticket tracker: POST /tickets creates OPS-7, GET
// /tickets?title= searches, GET and PATCH /tickets/OPS-7 read and close
// it. failClose makes the next PATCH fail with 500.
type ticketAPI struct {
	created, closed bool
	failClose       bool
	posts, patches  int
	createBody      string // the POST response body
}

func (a *ticketAPI) fake() *Fake {
	return &Fake{Func: func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/tickets":
			a.posts++
			a.created = true
			body := a.createBody
			if body == "" {
				body = `{"data":{"id":12345678901234567890,"key":"OPS-7","urgent":true}}`
			}
			resp := Response(http.StatusCreated, body)
			resp.Header.Set("Location", "/tickets/OPS-7")
			return resp, nil
		case r.Method == "GET" && r.URL.Path == "/tickets":
			if a.created {
				return Response(200, `{"items":[{"key":"OPS-7"}]}`), nil
			}
			return Response(200, `{"items":[]}`), nil
		case r.URL.Path == "/tickets/OPS-7" && a.created:
			if r.Method == "PATCH" {
				a.patches++
				if a.failClose {
					a.failClose = false
					return Response(500, "try again"), nil
				}
				a.closed = true
			}
			state := "open"
			if a.closed {
				state = "closed"
			}
			return Response(200, `{"key":"OPS-7","state":"`+state+`"}`), nil
		}
		return Response(404, "no such thing"), nil
	}}
}

// ticketSteps creates a ticket, saving its key, and closes it at the URL
// built from the key when the step runs.
func ticketSteps(exec Executor) []engine.Step {
	ticketURL := func(env *engine.Env, r *Request) error {
		key, err := env.Output("create-ticket", "key")
		if err != nil {
			return err
		}
		r.URL = ticketsAPI + "/tickets/" + url.PathEscape(key)
		return nil
	}
	return []engine.Step{
		&Step{
			StepName:     "create-ticket",
			CheckRequest: Request{URL: ticketsAPI + "/tickets?title=disk"},
			Done:         func(_ int, body []byte) (bool, error) { return !bytes.Contains(body, []byte(`[]`)), nil },
			CheckOutputs: []Output{{Key: "key", JSON: "/items/0/key"}},
			ApplyRequest: Request{Method: "POST", URL: ticketsAPI + "/tickets", Body: []byte(`{"title":"disk"}`)},
			Outputs:      []Output{{Key: "key", JSON: "/data/key"}, {Key: "id", JSON: "/data/id"}, {Key: "urgent", JSON: "/data/urgent"}, {Key: "url", Header: "Location"}},
			Exec:         exec,
		},
		&Step{
			StepName:     "close-ticket",
			CheckRequest: Request{Prepare: ticketURL},
			Done:         func(_ int, body []byte) (bool, error) { return bytes.Contains(body, []byte(`"closed"`)), nil },
			ApplyRequest: Request{Method: "PATCH", Body: []byte(`{"state":"closed"}`), Prepare: ticketURL},
			Exec:         exec,
		},
	}
}

// A step saves outputs from the apply response's JSON and headers, and a
// later step builds its check and apply requests from them.
func TestOutputsRun(t *testing.T) {
	a := &ticketAPI{}
	env := &engine.Env{}
	if err := (&engine.Runner{Steps: ticketSteps(a.fake())}).Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	if a.posts != 1 || a.patches != 1 || !a.closed {
		t.Errorf("posts %d, patches %d, closed %v", a.posts, a.patches, a.closed)
	}
	want := map[string]string{"key": "OPS-7", "id": "12345678901234567890", "urgent": "true", "url": "/tickets/OPS-7"}
	got := env.Outputs()["create-ticket"]
	for k, v := range want {
		if got[k] != v {
			t.Errorf("output %s = %q, want %q", k, got[k], v)
		}
	}

	// Run again: the check finds the ticket and saves its key from the
	// check response, so the second step's check can find it closed.
	env = &engine.Env{}
	var out strings.Builder
	env.Out = &out
	if err := (&engine.Runner{Steps: ticketSteps(a.fake())}).Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	if a.posts != 1 || a.patches != 1 || out.String() != "skipped     create-ticket\nskipped     close-ticket\n" {
		t.Errorf("second run: posts %d, patches %d, output:\n%s", a.posts, a.patches, out.String())
	}
}

// A run that fails after the first step resumes with the outputs it saved,
// without creating a second ticket.
func TestOutputsResume(t *testing.T) {
	a := &ticketAPI{failClose: true}
	opts := engine.Options{StatePath: filepath.Join(t.TempDir(), "state.json")}
	err := (&engine.Runner{Steps: ticketSteps(a.fake()), Options: opts}).Run(t.Context(), &engine.Env{})
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("first run: err = %v, want the 500", err)
	}
	opts.Resume = true
	if err := (&engine.Runner{Steps: ticketSteps(a.fake()), Options: opts}).Run(t.Context(), &engine.Env{}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if a.posts != 1 || a.patches != 2 || !a.closed {
		t.Errorf("posts %d, patches %d, closed %v", a.posts, a.patches, a.closed)
	}
}

// A dry run before anything exists can't build the second step's request:
// it shows it as unknown, and sends nothing that changes.
func TestOutputsDryRun(t *testing.T) {
	a := &ticketAPI{}
	var out strings.Builder
	if err := (&engine.Runner{Steps: ticketSteps(a.fake())}).Run(t.Context(), &engine.Env{Out: &out, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	want := "would-apply create-ticket\n" +
		`unknown     close-ticket (prepare the check request: step "create-ticket" has not set output "key" yet)` + "\n"
	if out.String() != want || a.posts != 0 || a.patches != 0 {
		t.Errorf("dry run:\n%s\nwant:\n%s\nposts %d, patches %d", out.String(), want, a.posts, a.patches)
	}
}

// A part of the response that isn't there fails the step with a message
// naming it, and no output is saved.
func TestOutputMissing(t *testing.T) {
	for _, c := range []struct {
		body   string
		output Output
		want   string
	}{
		{`{"data":{"id":1}}`, Output{Key: "key", JSON: "/data/key"},
			`output "key": the apply response: no /data/key: the object at /data has no member "key"`},
		{`{"data":[{"id":1}]}`, Output{Key: "id", JSON: "/data/1/id"},
			`output "id": the apply response: no /data/1/id: the array at /data has 1 items, no item "1"`},
		{`{"data":null}`, Output{Key: "id", JSON: "/data/id"},
			`output "id": the apply response: no /data/id: the value at /data is null, not an object or array`},
		{`{"data":{"id":{"n":1}}}`, Output{Key: "id", JSON: "/data/id"},
			`output "id": the apply response: the value at /data/id is an object, not a string, number or boolean`},
		{`<html>busy</html>`, Output{Key: "id", JSON: "/data/id"},
			`output "id": the apply response: the body is not JSON`},
		{`{"data":{}}`, Output{Key: "id", JSON: "data/id"},
			`output "id": the apply response: "data/id" is not a JSON Pointer: it starts with /`},
		{`{}`, Output{Key: "next", Header: "Link"},
			`output "next": the apply response has no Link header`},
	} {
		a := &ticketAPI{createBody: c.body}
		s := ticketSteps(a.fake())[0].(*Step)
		s.Outputs = []Output{{Key: "url", Header: "Location"}, c.output}
		env := &engine.Env{}
		err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), env)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("body %s, output %+v: err = %v\nwant it to contain %s", c.body, c.output, err, c.want)
		}
		if got := env.Outputs()["create-ticket"]; len(got) != 0 {
			t.Errorf("body %s: outputs saved anyway: %v", c.body, got)
		}
	}
}

// An output that would hold a secret the request sent is refused, in any of
// its escaped forms.
func TestOutputSecretRefused(t *testing.T) {
	const token = "tok-9f8e7d6c5b4a"
	for _, body := range []string{
		`{"echo":"Bearer tok-9f8e7d6c5b4a"}`,
		`{"echo":"tok-9f8e7d6c5b4a"}`,
	} {
		s := &Step{
			StepName:     "x",
			ApplyRequest: Request{Method: "POST", URL: ticketsAPI + "/x", SecretHeaders: []SecretHeader{{Name: "Authorization", Prefix: "Bearer ", Ref: "env:TOKEN"}}},
			Outputs:      []Output{{Key: "echo", JSON: "/echo"}},
			Secrets:      secret.Fake{"env:TOKEN": token},
			Exec:         &Fake{Func: func(*http.Request) (*http.Response, error) { return Response(200, body), nil }},
		}
		env := &engine.Env{Out: io.Discard}
		err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), env)
		if err == nil || !strings.Contains(err.Error(), `output "echo": the value from JSON /echo holds a secret the request sent`) {
			t.Errorf("body %s: err = %v", body, err)
		}
		if err != nil && strings.Contains(err.Error(), token) {
			t.Errorf("the error shows the secret: %v", err)
		}
		if len(env.Outputs()["x"]) != 0 {
			t.Errorf("body %s: the output was saved", body)
		}
	}
}

func TestPointer(t *testing.T) {
	body := `{"a":{"b/c":1,"d~e":"x","":"empty"},"list":[10,"twenty",false],"big":12345678901234567890,"f":-1.5e3,"s":"line\nnext é"}`
	for ptr, want := range map[string]string{
		"/a/b~1c": "1",
		"/a/d~0e": "x",
		"/a/":     "empty",
		"/list/0": "10",
		"/list/1": "twenty",
		"/list/2": "false",
		"/big":    "12345678901234567890",
		"/f":      "-1.5e3",
		"/s":      "line\nnext é",
	} {
		if got, err := pointer([]byte(body), ptr); err != nil || got != want {
			t.Errorf("pointer(%s) = %q, %v; want %q", ptr, got, err, want)
		}
	}
	// pointer follows RFC 6901 for "", the whole body, though an Output
	// can't ask for it: validate refuses an empty JSON.
	if got, err := pointer([]byte(`"whole"`), ""); err != nil || got != "whole" {
		t.Errorf(`pointer("") of a string body = %q, %v`, got, err)
	}
	for ptr, want := range map[string]string{
		"/list/01": `no /list/01: the array at /list has 3 items, no item "01"`,
		"/list/-1": `no /list/-1: the array at /list has 3 items, no item "-1"`,
		"/list/3":  `no /list/3: the array at /list has 3 items, no item "3"`,
		"/big/x":   `no /big/x: the value at /big is a value, not an object or array`,
		"":         `the value at / is an object, not a string, number or boolean`,
		"/a":       `the value at /a is an object, not a string, number or boolean`,
		"/list":    `the value at /list is an array, not a string, number or boolean`,
	} {
		if _, err := pointer([]byte(body), ptr); err == nil || err.Error() != want {
			t.Errorf("pointer(%q): err = %v, want %s", ptr, err, want)
		}
	}
	if _, err := pointer([]byte(`{"a":1,"a":2}`), "/a"); err == nil {
		t.Error("duplicate names accepted")
	}
}

// Prepare gets a copy: the step's own requests stay as built, and an error
// from it names the request.
func TestPrepare(t *testing.T) {
	fake := &Fake{}
	s := &Step{
		StepName: "x",
		ApplyRequest: Request{Method: "PUT", URL: ticketsAPI + "/static", Header: map[string]string{"X-A": "1"}, Body: []byte("b"),
			Prepare: func(_ *engine.Env, r *Request) error {
				r.URL += "/more"
				r.Header["X-A"] = "2"
				r.Body[0] = 'c'
				return nil
			}},
		Exec: fake,
	}
	for range 2 {
		if err := s.Apply(t.Context(), &engine.Env{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range fake.Requests() {
		body, _ := io.ReadAll(r.Body)
		if r.URL.String() != ticketsAPI+"/static/more" || r.Header.Get("X-A") != "2" || string(body) != "c" {
			t.Errorf("sent %s %s X-A=%s body %q", r.Method, r.URL, r.Header.Get("X-A"), body)
		}
	}
	if s.ApplyRequest.URL != ticketsAPI+"/static" || s.ApplyRequest.Header["X-A"] != "1" || string(s.ApplyRequest.Body) != "b" {
		t.Errorf("Prepare changed the step's request: %+v", s.ApplyRequest)
	}

	s.ApplyRequest.Prepare = func(*engine.Env, *Request) error { return errors.New("no ticket yet") }
	if err := s.Apply(t.Context(), &engine.Env{}); err == nil || err.Error() != "prepare the apply request: no ticket yet" {
		t.Errorf("err = %v", err)
	}
}

func TestDocOutputs(t *testing.T) {
	s := ticketSteps(nil)
	want := "check: GET https://tickets.example.com/tickets?title=...\n" +
		"apply: POST https://tickets.example.com/tickets\n" +
		"output: key, from the apply response's JSON /data/key\n" +
		"output: id, from the apply response's JSON /data/id\n" +
		"output: urgent, from the apply response's JSON /data/urgent\n" +
		"output: url, from the apply response's Location header\n" +
		"output: key, from the check response's JSON /items/0/key when it finds the step done"
	if got := s[0].(*Step).Doc(); got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
	want = "check: GET, its URL filled in when the step runs\napply: PATCH, its URL filled in when the step runs"
	if got := s[1].(*Step).Doc(); got != want {
		t.Errorf("Doc() =\n%s\nwant\n%s", got, want)
	}
}

// A step whose outputs would save a credential header, or are unclear,
// fails at its check, in a dry run too, before it sends anything; and its
// Apply refuses as well.
func TestOutputsRefusedBeforeSending(t *testing.T) {
	for _, c := range []struct {
		outputs, checkOutputs []Output
		want                  string
	}{
		{[]Output{{Key: "session", Header: "set-cookie"}}, nil,
			`output "session": the set-cookie header carries credentials, and outputs are kept as plain text`},
		{[]Output{{Key: "auth", Header: "Authorization"}}, nil, `output "auth": the Authorization header carries credentials`},
		{nil, []Output{{Key: "auth", Header: "proxy-authorization"}}, `output "auth": the proxy-authorization header carries credentials`},
		{[]Output{{Key: "c", Header: "Cookie"}}, nil, `the Cookie header carries credentials`},
		{[]Output{{Key: "c", Header: "Set-Cookie2"}}, nil, `the Set-Cookie2 header carries credentials`},
		{[]Output{{Key: "i", Header: "Authentication-Info"}}, nil, `the Authentication-Info header carries credentials`},
		{[]Output{{Key: "i", Header: "Proxy-Authentication-Info"}}, nil, `the Proxy-Authentication-Info header carries credentials`},
		{[]Output{{Key: "id", JSON: "/id", Header: "Location"}}, nil, `output "id": set JSON or Header, not both or neither`},
		{[]Output{{Key: "id"}}, nil, `output "id": set JSON or Header, not both or neither`},
		{[]Output{{JSON: "/id"}}, nil, `an output of JSON /id has no Key`},
	} {
		fake := &Fake{}
		s := &Step{
			StepName:     "x",
			CheckRequest: Request{URL: ticketsAPI + "/x"},
			ApplyRequest: Request{Method: "POST", URL: ticketsAPI + "/x"},
			Outputs:      c.outputs, CheckOutputs: c.checkOutputs,
			Exec: fake,
		}
		for _, dry := range []bool{true, false} {
			err := (&engine.Runner{Steps: []engine.Step{s}}).Run(t.Context(), &engine.Env{DryRun: dry, Out: io.Discard})
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "check") {
				t.Errorf("dry run %v, outputs %+v %+v: err = %v\nwant it at the check, with %s", dry, c.outputs, c.checkOutputs, err, c.want)
			}
		}
		if err := s.Apply(t.Context(), &engine.Env{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Apply: err = %v, want %s", err, c.want)
		}
		if n := len(fake.Requests()); n != 0 {
			t.Errorf("outputs %+v: %d requests sent", c.outputs, n)
		}
	}
}

// A missing output after the apply's request succeeded isn't retried, even
// with Attempts: another POST would open a second ticket.
func TestOutputMissingNotRetried(t *testing.T) {
	a := &ticketAPI{createBody: `{}`}
	s := &Step{
		StepName:     "create-ticket",
		ApplyRequest: Request{Method: "POST", URL: ticketsAPI + "/tickets?token=s3cret"},
		Outputs:      []Output{{Key: "key", JSON: "/key"}},
		Exec:         a.fake(),
	}
	var out strings.Builder
	err := (&engine.Runner{Steps: []engine.Step{engine.Limit(s, engine.Limits{Attempts: 3, Wait: time.Millisecond})}}).Run(t.Context(), &engine.Env{Out: &out})
	want := `POST https://tickets.example.com/tickets?token=... succeeded, so it isn't sent again, but output "key": the apply response: no /key: the object at / has no member "key"`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v\nwant it to contain %s", err, want)
	}
	if a.posts != 1 || strings.Contains(out.String(), "retrying") {
		t.Errorf("%d POSTs, output:\n%s", a.posts, out.String())
	}
}
