//go:build darwin || linux

package cli

import (
	"bufio"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/internal/ptytest"
)

// On a real terminal, a "yes" typed before the question is shown is
// discarded, and an answer written the moment the question appears is kept,
// however fast it comes.
func TestTypeAheadDiscarded(t *testing.T) {
	for i := range 30 {
		controller, tty := ptytest.Open(t)
		go bufio.NewReader(controller).WriteTo(discardWriter{}) // drain the echo

		in := terminal(tty)
		if in == nil {
			t.Fatal("a pseudo-terminal doesn't count as a terminal")
		}
		if _, err := controller.WriteString("yes\n"); err != nil { // typed ahead
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond) // let it reach the terminal's input

		// The answer is written as soon as the question is, before the
		// engine starts reading.
		answer := func() { controller.WriteString("no\n") }
		r := &engine.Runner{Steps: []engine.Step{&engine.Gate{StepName: "destroy", Summary: "Deletes everything."}}}
		done := make(chan error)
		go func() {
			done <- r.Run(t.Context(), &engine.Env{Prompt: onQuestion{answer}, In: in})
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "not confirmed") {
				t.Fatalf("run %d: err = %v: the gate took the typed-ahead yes", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: the answer was lost; the run is still waiting", i)
		}
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// onQuestion calls answer as soon as a question is written.
type onQuestion struct{ answer func() }

func (q onQuestion) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "stops the run: ") {
		q.answer()
	}
	return len(p), nil
}
