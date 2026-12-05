//go:build unix

package shell

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/limit"
)

// A command that prints a lot, and the secret where the kept output ends, must not show the
// first part of it: the whole value is not there to be found.
func TestASecretCutAtTheOutputLimitShowsNoPartOfItself(t *testing.T) {
	st := &Step{
		StepName: "s", Secrets: map[string]string{"PW": "env:PW"}, Resolver: refs{"env:PW": hunter},
		ApplyArgv: []string{"sh", "-c", `head -c $(( ` + strconv.Itoa(limit.Max-5) + ` )) /dev/zero | tr '\0' a; printf %s "$PW"; head -c $(( ` + strconv.Itoa(limit.Max-5) + ` )) /dev/zero | tr '\0' a >&2; printf %s "$PW" >&2; exit 1`},
	}
	var out bytes.Buffer
	err := st.Apply(t.Context(), &engine.Env{Out: &out})
	if err == nil {
		t.Fatal("the step did not fail")
	}
	for name, text := range map[string]string{"error": err.Error()} {
		for n := 3; n < len(hunter); n++ {
			if strings.Contains(text, hunter[:n]) {
				t.Errorf("%s shows the start of the secret: ...%s", name, text[max(0, len(text)-40):])
			}
		}
	}
	// And the output of a step that succeeds.
	st.ApplyArgv = []string{"sh", "-c", `head -c $(( ` + strconv.Itoa(limit.Max-5) + ` )) /dev/zero | tr '\0' a; printf %s "$PW"`}
	out.Reset()
	if err := st.Apply(t.Context(), &engine.Env{Out: &out}); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); strings.Contains(text, "hunt") || !strings.Contains(text, "[output cut at 1 MiB]") {
		t.Errorf("output ends %q", text[max(0, len(text)-60):])
	}
}
