package files_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/TheLoomLabs/zoidberg/engine"
	"github.com/TheLoomLabs/zoidberg/files"
)

func Example() {
	root, err := os.MkdirTemp("", "files-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(root)
	site := filepath.Join(root, "site")

	steps := []engine.Step{
		files.Dir("site-dir", site),
		files.File("maintenance-page", filepath.Join(site, "maintenance.html"), "<h1>Back soon</h1>\n"),
		files.Absent("old-cache", filepath.Join(root, "cache")),
	}
	r := &engine.Runner{Steps: steps}
	if err := r.Run(context.Background(), &engine.Env{Out: os.Stdout}); err != nil {
		fmt.Println(err)
	}
	// Output:
	// applied     site-dir
	// applied     maintenance-page
	// skipped     old-cache
}
