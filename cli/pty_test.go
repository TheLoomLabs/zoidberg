//go:build darwin || linux

package cli

import (
	"bufio"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// On a real terminal, a "yes" typed before the question is shown is
// discarded: only what is typed after it answers.
func TestTypeAheadDiscarded(t *testing.T) {
	controller, tty := openPTY(t)
	go bufio.NewReader(controller).WriteTo(discardWriter{}) // drain the echo

	in := terminal(tty)
	if in == nil {
		t.Fatal("a pseudo-terminal doesn't count as a terminal")
	}
	if _, err := controller.WriteString("yes\n"); err != nil { // typed ahead
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // let the line reach the terminal's input

	var prompt strings.Builder
	asked := make(chan struct{})
	r := &engine.Runner{Steps: []engine.Step{&engine.Gate{StepName: "destroy", Summary: "Deletes everything."}}}
	done := make(chan error)
	go func() {
		done <- r.Run(t.Context(), &engine.Env{Prompt: notify{&prompt, asked}, In: in})
	}()
	<-asked
	time.Sleep(100 * time.Millisecond) // the read has started and discarded "yes"
	if _, err := controller.WriteString("no\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not confirmed") {
			t.Errorf("err = %v: the gate took the typed-ahead yes", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run didn't take the answer")
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// notify closes asked once the question is written.
type notify struct {
	b     *strings.Builder
	asked chan struct{}
}

func (n notify) Write(p []byte) (int, error) {
	n.b.Write(p)
	if strings.Contains(string(p), "Proceed?") {
		close(n.asked)
	}
	return len(p), nil
}
