package httpexec

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

const (
	queryToken = "tok-SECRET-123"
	urlPass    = "p4ssw0rd-x"
	fragSecret = "frag-SECRET"
)

var urlLeaks = []string{queryToken, urlPass, fragSecret, "admin"}

// withCredentials is a URL with a user and password, a token in the query
// and a fragment.
func withCredentials(base string) string {
	u, _ := url.Parse(base)
	u.User = url.UserPassword("admin", urlPass)
	u.RawQuery = "access_token=" + queryToken + "&page=2"
	u.Fragment = fragSecret
	return u.String()
}

// noLeaks fails the test when text shows anything a URL can carry.
func noLeaks(t *testing.T, what, text string) {
	t.Helper()
	for _, leak := range urlLeaks {
		if strings.Contains(text, leak) {
			t.Errorf("%s shows %q:\n%s", what, leak, text)
		}
	}
}

// Every error httpexec returns shows the URL without user information,
// query values or fragment, whatever makes its text: a status, the client's
// own error for a dropped connection, a refused redirect, a timeout or a
// relative URL, and an Executor's own message. The run's audit log and state
// don't have a value either.
func TestErrorsHideURLValues(t *testing.T) {
	status := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer status.Close()
	dropped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}))
	defer dropped.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer other.Close()
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/next?access_token="+queryToken, http.StatusFound)
	}))
	defer redirecting.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()

	for _, c := range []struct {
		name string
		step func() *Step
		// want is shown in the error: the URL as it is shown.
		want string
		// as checks what errors.As and errors.Is still reach.
		as func(t *testing.T, err error)
	}{
		{
			name: "status error",
			step: func() *Step {
				return &Step{CheckRequest: Request{URL: withCredentials(status.URL + "/members")}}
			},
			want: "/members?access_token=...&page=...",
			as: func(t *testing.T, err error) {
				se, ok := errors.AsType[*StatusError](err)
				if !ok || se.StatusCode != 500 || se.Method != "GET" {
					t.Fatalf("no StatusError in %v", err)
				}
				if !strings.HasSuffix(se.URL, "/members?access_token=...&page=...") {
					t.Errorf("StatusError.URL = %q", se.URL)
				}
				noLeaks(t, "StatusError.URL", se.URL)
			},
		},
		{
			name: "dropped connection",
			step: func() *Step { return &Step{CheckRequest: Request{URL: withCredentials(dropped.URL + "/members")}} },
			want: "/members?access_token=...&page=...",
			as: func(t *testing.T, err error) {
				ue, ok := errors.AsType[*url.Error](err)
				if !ok || !errors.Is(err, io.EOF) {
					t.Fatalf("err = %v: want a *url.Error wrapping io.EOF", err)
				}
				noLeaks(t, "url.Error.URL", ue.URL)
				noLeaks(t, "url.Error", ue.Error())
			},
		},
		{
			name: "refused redirect",
			step: func() *Step { return &Step{CheckRequest: Request{URL: withCredentials(redirecting.URL + "/members")}} },
			want: "not following a redirect",
			as: func(t *testing.T, err error) {
				if _, ok := errors.AsType[*url.Error](err); !ok {
					t.Fatalf("no *url.Error in %v", err)
				}
			},
		},
		{
			name: "timeout",
			step: func() *Step {
				return &Step{
					CheckRequest: Request{URL: withCredentials(slow.URL + "/members")},
					Exec:         &http.Client{Timeout: 50 * time.Millisecond},
				}
			},
			want: "/members?access_token=...&page=...",
			as: func(t *testing.T, err error) {
				if ne, ok := errors.AsType[net.Error](err); !ok || !ne.Timeout() {
					t.Fatalf("err = %v: want a timeout net.Error", err)
				}
			},
		},
		{
			name: "relative next link",
			step: func() *Step {
				return &Step{CheckRequest: Request{URL: "/members?page=2&access_token=" + queryToken + "#" + fragSecret}}
			},
			want: "/members?page=...&access_token=...",
		},
		{
			name: "executor's own text",
			step: func() *Step {
				return &Step{
					CheckRequest: Request{URL: withCredentials("https://api.example/members")},
					Exec: &Fake{Func: func(r *http.Request) (*http.Response, error) {
						return nil, errors.New("broker: cannot reach " + r.URL.String() + " (" + r.URL.Redacted() + ")")
					}},
				}
			},
			want: "broker: cannot reach https://api.example/members?access_token=...&page=...",
		},
		{
			name: "an error that wraps the client's",
			step: func() *Step {
				return &Step{
					CheckRequest: Request{URL: withCredentials("https://api.example/members")},
					Exec: &Fake{Func: func(r *http.Request) (*http.Response, error) {
						return nil, errors.Join(errors.New("retries used up"), &url.Error{Op: "Get", URL: r.URL.Redacted(), Err: io.ErrUnexpectedEOF})
					}},
				}
			},
			want: "retries used up",
			as: func(t *testing.T, err error) {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("lost the underlying error: %v", err)
				}
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := c.step()
			s.StepName = "members"
			dir := t.TempDir()
			r := &engine.Runner{Steps: []engine.Step{s}, Options: engine.Options{
				StatePath: filepath.Join(dir, "state.json"), AuditPath: filepath.Join(dir, "audit.jsonl"),
			}}
			_, err := s.Check(t.Context(), &engine.Env{})
			if err == nil {
				t.Fatal("no error")
			}
			noLeaks(t, "Error()", err.Error())
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("Error() = %s\nwant it to contain %s", err, c.want)
			}
			if c.as != nil {
				c.as(t, err)
			}

			// The run keeps the error in its audit log and state.
			if runErr := r.Run(t.Context(), &engine.Env{}); runErr == nil {
				t.Fatal("the run passed")
			}
			for _, name := range []string{"state.json", "audit.jsonl"} {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				noLeaks(t, name, string(b))
			}
		})
	}
}

// The request that fails is sent with all of the URL: only what the error
// says is shortened.
func TestErrorsStillSendTheURL(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RawQuery
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	s := &Step{CheckRequest: Request{URL: srv.URL + "/x?access_token=" + queryToken}}
	if _, err := s.Check(t.Context(), &engine.Env{}); err == nil {
		t.Fatal("no error")
	}
	if got != "access_token="+queryToken {
		t.Errorf("the server saw ?%s", got)
	}
}

func TestPlainURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.example/x":                          "https://api.example/x",
		"https://u:p@api.example/x?a=1&b=2#f":            "https://api.example/x?a=...&b=...",
		"/members?page=2&access_token=t":                 "/members?page=...&access_token=...",
		"https://api.example/x?token":                    "https://api.example/x?...",
		"https://api.example/x?=v&a=b":                   "https://api.example/x?...&a=...",
		"https://api.example/x?":                         "https://api.example/x",
		"?cursor=abc":                                    "?cursor=...",
		"https://api.example/a%20b?k=%00%7Bvalue%7D&k=2": "https://api.example/a%20b?k=...&k=...",
	} {
		if got, ok := plainURL(in); !ok || got != want {
			t.Errorf("plainURL(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"http:user:pw@host", "http://[::1", "%zz"} {
		if got, ok := plainURL(in); ok {
			t.Errorf("plainURL(%q) = %q, want it refused", in, got)
		}
		if got := shownURL(in); got != unshownURL {
			t.Errorf("shownURL(%q) = %q", in, got)
		}
	}
}

// A server that echoes the request's URL in its error, as "Cannot GET
// /items?access_token=..." does, doesn't put a query value, the password or
// the fragment into the error; the short page=2 is left alone, since hiding
// every short value would mangle text.
func TestEchoedURLHidden(t *testing.T) {
	const escaped = "tok SECRET+/=1" // a value that is percent-encoded in the URL
	echo := func(w http.ResponseWriter, r *http.Request, status int) {
		// Raw as sent, and decoded: servers print either.
		w.WriteHeader(status)
		io.WriteString(w, `Cannot `+r.Method+` `+r.RequestURI+` {"token":"`+r.URL.Query().Get("access_token")+`","other":"`+r.URL.Query().Get("other")+`"}`)
	}
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { echo(w, r, http.StatusNotFound) }))
	defer notFound.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { echo(w, r, http.StatusInternalServerError) }))
	defer broken.Close()
	badLocation := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://[::1/?access_token="+queryToken)
		w.WriteHeader(http.StatusFound)
	}))
	defer badLocation.Close()
	u := func(base string) string {
		w, _ := url.Parse(withCredentials(base + "/items"))
		w.RawQuery += "&other=" + url.QueryEscape(escaped)
		return w.String()
	}

	for _, c := range []struct {
		name string
		do   func() error
	}{
		{"check 500", func() error {
			_, err := (&Step{CheckRequest: Request{URL: u(broken.URL)}}).Check(t.Context(), &engine.Env{})
			return err
		}},
		{"apply 404", func() error {
			return (&Step{ApplyRequest: Request{Method: http.MethodPost, URL: u(notFound.URL)}}).Apply(t.Context(), &engine.Env{})
		}},
		{"apply 500", func() error {
			return (&Step{ApplyRequest: Request{Method: http.MethodPut, URL: u(broken.URL)}}).Apply(t.Context(), &engine.Env{})
		}},
		{"a Location header that doesn't parse", func() error {
			_, err := (&Step{CheckRequest: Request{URL: u(badLocation.URL)}}).Check(t.Context(), &engine.Env{})
			return err
		}},
		{"OAuth token URL", func() error {
			tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"error":"no_route","error_description":"cannot `+r.Method+` `+r.RequestURI+` for `+r.URL.Query().Get("client_ref")+`"}`)
			}))
			defer tokens.Close()
			tu, _ := url.Parse(withCredentials(tokens.URL + "/token"))
			tu.RawQuery += "&client_ref=" + queryToken + "x"
			c := &ClientCredentials{TokenURL: tu.String(), ClientIDRef: "env:CLIENT_ID", ClientSecretRef: "env:CLIENT_SECRET"}
			s := &Step{ApplyRequest: Request{Method: http.MethodPost, URL: "https://api.example/x"}, OAuth2: c,
				Secrets: creds()}
			return s.Apply(t.Context(), &engine.Env{})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := c.do()
			if err == nil {
				t.Fatal("no error")
			}
			noLeaks(t, "Error()", err.Error())
			for _, leak := range []string{escaped, url.QueryEscape(escaped), "tok%20SECRET", clientSecret} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("Error() shows %q:\n%s", leak, err)
				}
			}
			if strings.Contains(c.name, "apply") || strings.Contains(c.name, "check 500") {
				// What the server said is still there, with the value gone.
				if !strings.Contains(err.Error(), "Cannot ") || !strings.Contains(err.Error(), "page=2") || !strings.Contains(err.Error(), "[redacted]") {
					t.Errorf("Error() = %s\nwant the echoed body, page=2 kept and the token [redacted]", err)
				}
			}
		})
	}
}

// A server that normalises what it echoes (lower case, upper case, percent escapes in lower case)
// does not make an error show the query's values.
func TestEchoedURLInOtherCaseHidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("access_token")
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "lower "+strings.ToLower(token)+" upper "+strings.ToUpper(token))
	}))
	defer srv.Close()
	_, err := (&Step{CheckRequest: Request{URL: withCredentials(srv.URL + "/items")}}).Check(t.Context(), &engine.Env{})
	if err == nil {
		t.Fatal("no error")
	}
	for _, leak := range []string{queryToken, strings.ToLower(queryToken), strings.ToUpper(queryToken)} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the error shows %q:\n%v", leak, err)
		}
	}
}
