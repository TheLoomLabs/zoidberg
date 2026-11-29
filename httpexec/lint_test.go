package httpexec

import (
	"context"
	"slices"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
)

func TestLint(t *testing.T) {
	prepare := func(*engine.Env, *Request) error { return nil }
	for _, tc := range []struct {
		name string
		step *Step
		want []string
	}{
		{"a GET check and a POST apply", &Step{CheckRequest: Request{URL: "https://x/a"}, ApplyRequest: Request{Method: "POST", URL: "https://x/a"}}, nil},
		{"a HEAD check", &Step{CheckRequest: Request{Method: "HEAD", URL: "https://x/a"}, ApplyRequest: Request{Method: "PUT", URL: "https://x/a"}}, nil},
		{"a POST check that is allowed", &Step{UnsafeCheck: true, CheckRequest: Request{Method: "POST", URL: "https://x/search"}, ApplyRequest: Request{Method: "POST", URL: "https://x/create"}}, nil},
		// The URL is set when the step runs: unknown, so nothing is said.
		{"a check built by Prepare", &Step{CheckRequest: Request{Prepare: prepare}, ApplyRequest: Request{Method: "POST", URL: "https://x/a"}}, nil},
		{"a POST check built by Prepare", &Step{CheckRequest: Request{Method: "POST", Prepare: prepare}, ApplyRequest: Request{Method: "POST", URL: "https://x/a"}}, nil},
		{"two requests built by Prepare", &Step{CheckRequest: Request{Prepare: prepare}, ApplyRequest: Request{Prepare: prepare}}, nil},
		{"no check", &Step{ApplyRequest: Request{Method: "POST", URL: "https://x/a"}}, []string{engine.RuleNoCheck}},
		{"a POST check", &Step{CheckRequest: Request{Method: "POST", URL: "https://x/a"}, ApplyRequest: Request{Method: "PUT", URL: "https://x/a"}}, []string{engine.RuleCheckMethod}},
		{"the check is the apply", &Step{CheckRequest: Request{URL: "https://x/a"}, ApplyRequest: Request{URL: "https://x/a"}}, []string{engine.RuleCheckIsApply}},
		{"a POST check that is the apply", &Step{CheckRequest: Request{Method: "POST", URL: "https://x/a", Body: []byte("{}")}, ApplyRequest: Request{Method: "POST", URL: "https://x/a", Body: []byte("{}")}}, []string{engine.RuleCheckMethod, engine.RuleCheckIsApply}},
		{"a PUT check", &Step{CheckRequest: Request{Method: "PUT", URL: "https://x/a"}, ApplyRequest: Request{URL: "https://x/b"}}, []string{engine.RuleCheckMethod}},
		{"a DELETE check", &Step{CheckRequest: Request{Method: "DELETE", URL: "https://x/a"}, ApplyRequest: Request{URL: "https://x/b"}}, []string{engine.RuleCheckMethod}},
		{"the same request, another header", &Step{CheckRequest: Request{URL: "https://x/a", Header: map[string]string{"Accept": "a"}}, ApplyRequest: Request{URL: "https://x/a", Header: map[string]string{"Accept": "b"}}}, nil},
		{"the same URL, another body", &Step{CheckRequest: Request{URL: "https://x/a", Body: []byte("a")}, ApplyRequest: Request{URL: "https://x/a", Body: []byte("b")}}, nil},
	} {
		tc.step.StepName = "s"
		var got []string
		for _, f := range engine.LintOf(tc.step) {
			got = append(got, f.Rule)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

type embeds struct{ *Step }

func (embeds) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (embeds) Apply(context.Context, *engine.Env) error         { return nil }

// A step of your own that embeds this one, with its own Check and Apply, isn't
// judged by the fields it no longer uses.
func TestLintLeavesAnEmbeddingStepAlone(t *testing.T) {
	if got := engine.LintOf(embeds{&Step{StepName: "mine"}}); len(got) != 0 {
		t.Errorf("an embedding step: %v", got)
	}
}
