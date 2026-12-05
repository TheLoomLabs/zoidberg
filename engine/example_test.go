package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
	"github.com/TheLoomLabs/zoidberg/shell"
)

func ExampleLimit() {
	upload := engine.Limit(&shell.Step{
		StepName:  "upload",
		ApplyArgv: []string{"rsync", "-a", "site/", "web1:/srv/site/"},
	}, engine.Limits{
		Timeout:  5 * time.Minute,  // for each check and each apply
		Attempts: 3,                // in all
		Wait:     10 * time.Second, // before the second attempt; 20s before the third
	})
	fmt.Println(engine.LimitsOf(upload))
	// Output: times out after 5m; tried up to 3 times, 10s apart, doubling
}

// flakyUpload fails its first Apply, like an upload cut off by a network
// blip.
type flakyUpload struct{ tries int }

func (f *flakyUpload) Name() string { return "upload" }

func (f *flakyUpload) Check(context.Context, *engine.Env) (bool, error) { return false, nil }

func (f *flakyUpload) Apply(context.Context, *engine.Env) error {
	if f.tries++; f.tries == 1 {
		return errors.New("connection reset by peer")
	}
	return nil
}

func ExampleLimits_retry() {
	r := &engine.Runner{Steps: []engine.Step{
		engine.Limit(&flakyUpload{}, engine.Limits{Attempts: 3, Wait: 10 * time.Millisecond}),
	}}
	if err := r.Run(context.Background(), &engine.Env{Out: os.Stdout}); err != nil {
		fmt.Println(err)
	}
	// Output:
	// retrying    upload (attempt 1 failed: connection reset by peer; next in 10ms)
	// applied     upload (attempt 2)
}

// A step has a Check, which says whether its work is already done, and an Apply, which does it:
// a run applies a step only when its check says not, so running the same steps again is safe.
func ExampleRunner() {
	root, err := os.MkdirTemp("", "runner-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(root)
	r := &engine.Runner{Steps: []engine.Step{files.Dir("site-dir", filepath.Join(root, "site"))}}
	for range 2 {
		if err := r.Run(context.Background(), &engine.Env{Out: os.Stdout}); err != nil {
			fmt.Println(err)
		}
	}
	// Output:
	// applied     site-dir
	// skipped     site-dir
}
