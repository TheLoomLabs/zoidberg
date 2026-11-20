package httpexec

import (
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestRetryAfterHeader(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"120":                            2 * time.Minute,
		"0":                              0,
		"Fri, 20 Nov 2026 12:01:30 GMT":  90 * time.Second,
		"Fri, 20 Nov 2026 11:00:00 GMT":  0, // past: at once
		"Friday, 20-Nov-26 12:00:10 GMT": 10 * time.Second,
	} {
		if got, ok := retryAfter(header, now); !ok || got != want {
			t.Errorf("retryAfter(%q) = %v, %v; want %v", header, got, ok, want)
		}
	}
	for _, huge := range []string{"9223372037", "9223372036854775807", "99999999999999999999"} {
		if got, ok := retryAfter(huge, now); !ok || got != math.MaxInt64 {
			t.Errorf("retryAfter(%q) = %v, %v; want the longest wait, for the cap", huge, got, ok)
		}
	}
	if got, ok := retryAfter("9223372036", now); !ok || got != 9223372036*time.Second {
		t.Errorf("the largest that fits = %v, %v", got, ok)
	}
	for _, header := range []string{"", "-5", "+5", "1.5", "soon"} {
		if got, ok := retryAfter(header, now); ok {
			t.Errorf("retryAfter(%q) = %v, want no value", header, got)
		}
	}
}

// A 429, or a 503 with Retry-After, fails the request even with a Done,
// marked to wait as Retry-After says; a 503 without it goes to Done.
func TestBusy(t *testing.T) {
	for _, c := range []struct {
		status     int
		retryAfter string
		wantErr    bool
		wantWait   string // the retrying event's Wait, if it retries
	}{
		{429, "1", true, "1s"},
		{429, "", true, "5ms"}, // the step's own Wait
		{429, "garbage", true, "5ms"},
		{503, "0", true, "0s"},
		{503, "", false, ""},
		{500, "30", false, ""},
	} {
		var calls int
		fake := &Fake{Func: func(*http.Request) (*http.Response, error) {
			calls++
			if calls > 1 {
				return Response(200, `{"state":"done"}`), nil
			}
			resp := Response(c.status, "slow down")
			if c.retryAfter != "" {
				resp.Header.Set("Retry-After", c.retryAfter)
			}
			return resp, nil
		}}
		s := &Step{
			StepName:     "job",
			CheckRequest: Request{URL: "https://api.example.com/jobs/7"},
			Done:         func(status int, body []byte) (bool, error) { return strings.Contains(string(body), "done"), nil },
			ApplyRequest: Request{Method: "POST", URL: "https://api.example.com/jobs"},
			Exec:         fake,
		}
		_, err := s.Check(t.Context(), &engine.Env{})
		if (err != nil) != c.wantErr {
			t.Errorf("%d %q: err = %v", c.status, c.retryAfter, err)
		}
		if _, ok := errors.AsType[*StatusError](err); c.wantErr && !ok {
			t.Errorf("%d: %T, want a *StatusError", c.status, err)
		}
		if !c.wantErr {
			continue
		}
		calls = 0
		var waits []string
		env := &engine.Env{Out: io.Discard, Events: func(e engine.Event) {
			if e.Result == engine.Retrying {
				waits = append(waits, e.Wait)
			}
		}}
		limited := engine.Limit(s, engine.Limits{Attempts: 2, Wait: 5 * time.Millisecond})
		start := time.Now()
		if err := (&engine.Runner{Steps: []engine.Step{limited}}).Run(t.Context(), env); err != nil || len(waits) != 1 || waits[0] != c.wantWait {
			t.Errorf("%d %q: err %v, waits %v, want %s", c.status, c.retryAfter, err, waits, c.wantWait)
		}
		if c.wantWait == "1s" && time.Since(start) < time.Second {
			t.Errorf("%d: retried after %v, not the second Retry-After asked for", c.status, time.Since(start))
		}
	}
}

// A step that only waits: the job another step started is checked until it
// is done, and nothing is applied.
func TestWaitForJob(t *testing.T) {
	var polls int
	fake := &Fake{Func: func(r *http.Request) (*http.Response, error) {
		polls++
		switch {
		case polls == 2:
			resp := Response(429, "")
			resp.Header.Set("Retry-After", "0")
			return resp, nil
		case polls < 4:
			return Response(200, `{"state":"running"}`), nil
		}
		return Response(200, `{"state":"done"}`), nil
	}}
	s := &Step{
		StepName:     "wait-export",
		CheckRequest: Request{URL: "https://api.example.com/exports/7"},
		Done:         func(_ int, body []byte) (bool, error) { return strings.Contains(string(body), `"done"`), nil },
		Exec:         fake,
	}
	limited := engine.Limit(s, engine.Limits{Poll: 5 * time.Millisecond, Within: time.Minute, Attempts: 3, Wait: time.Hour})
	var out strings.Builder
	if err := (&engine.Runner{Steps: []engine.Step{limited}}).Run(t.Context(), &engine.Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	want := "waiting     wait-export (not done; checking every 5ms for up to 1m)\n" +
		"retrying    wait-export (attempt 1 failed: GET https://api.example.com/exports/7: 429 Too Many Requests; next in 0s)\n" +
		"waited      wait-export (done after 0s, 4 checks)\n"
	if out.String() != want || polls != 4 {
		t.Errorf("%d polls, output:\n%s\nwant:\n%s", polls, out.String(), want)
	}
	for _, r := range fake.Requests() {
		if r.Method != http.MethodGet {
			t.Errorf("sent %s %s", r.Method, r.URL)
		}
	}
	if got, want := s.Doc(), "check: GET https://api.example.com/exports/7\napply: none"; got != want {
		t.Errorf("Doc() = %q, want %q", got, want)
	}
}

// Attempts bounds a waiting step's failed checks in a row, not over the
// whole wait: a 429 on every third check doesn't end a wait that is
// getting answers.
func TestWaitAttemptsInARow(t *testing.T) {
	var n int
	fake := &Fake{Func: func(*http.Request) (*http.Response, error) {
		n++
		switch {
		case n >= 20:
			return Response(200, `{"state":"done"}`), nil
		case n%3 == 0:
			resp := Response(429, "")
			resp.Header.Set("Retry-After", "0")
			return resp, nil
		}
		return Response(200, `{"state":"running"}`), nil
	}}
	s := &Step{
		StepName:     "wait-job",
		CheckRequest: Request{URL: "https://api.example.com/jobs/7"},
		Done:         func(_ int, body []byte) (bool, error) { return strings.Contains(string(body), `"done"`), nil },
		Exec:         fake,
	}
	limited := engine.Limit(s, engine.Limits{Poll: 5 * time.Millisecond, Within: 10 * time.Second, Attempts: 5, Wait: 5 * time.Millisecond})
	if err := (&engine.Runner{Steps: []engine.Step{limited}}).Run(t.Context(), &engine.Env{Out: io.Discard}); err != nil || n != 20 {
		t.Errorf("err %v after %d requests", err, n)
	}
	// Five in a row still end it.
	n = 0
	fake.Func = func(*http.Request) (*http.Response, error) {
		n++
		if n == 1 {
			return Response(200, `{"state":"running"}`), nil
		}
		resp := Response(429, "")
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	}
	err := (&engine.Runner{Steps: []engine.Step{limited}}).Run(t.Context(), &engine.Env{Out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "429") || n != 6 {
		t.Errorf("err %v after %d requests, want the 429 after 1 + 5", err, n)
	}
}
