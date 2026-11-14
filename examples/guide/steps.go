package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// versionPattern is what a release version looks like.
var versionPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// checkInput fails the run when a parameter is wrong, before any step
// changes anything, dry runs included.
type checkInput struct{ version string }

func (s *checkInput) Name() string { return "check-input" }

func (s *checkInput) Check(context.Context, *engine.Env) (bool, error) {
	if !versionPattern.MatchString(s.version) {
		return false, fmt.Errorf("version %q: use digits and dots, such as 1.4.0", s.version)
	}
	return true, nil
}

// Apply is never reached: Check either says done or fails.
func (s *checkInput) Apply(context.Context, *engine.Env) error { return nil }

// buildStep writes the release into dir and outputs dir as "dir".
type buildStep struct{ dir, version string }

func (s *buildStep) Name() string { return "build" }

func (s *buildStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	_, err := os.Stat(filepath.Join(s.dir, "index.html"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err // can't tell, for example no permission: not "not done"
	}
	env.SetOutput("dir", s.dir) // later steps need it even when this one is skipped
	return true, nil
}

func (s *buildStep) Apply(_ context.Context, env *engine.Env) error {
	// Build next to the release and rename it into place last, so a build
	// that fails halfway never leaves a directory the check accepts.
	tmp := s.dir + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	page := "<h1>Release " + s.version + "</h1>\n"
	if err := os.WriteFile(filepath.Join(tmp, "index.html"), []byte(page), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.dir); err != nil {
		return err
	}
	env.SetOutput("dir", s.dir)
	return nil
}

// currentStep points the link at the directory that step from output as
// "dir".
type currentStep struct{ link, from string }

func (s *currentStep) Name() string { return "make-current" }

func (s *currentStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	dir, err := env.Output(s.from, "dir")
	if err != nil {
		return false, err
	}
	return pointsAt(s.link, dir)
}

// pointsAt reports whether link is a symbolic link to dir. A link that
// doesn't exist is false; any other error, such as link being a directory,
// is an error.
func pointsAt(link, dir string) (bool, error) {
	target, err := os.Readlink(link)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return target == dir, nil
}

func (s *currentStep) Apply(_ context.Context, env *engine.Env) error {
	dir, err := env.Output(s.from, "dir")
	if err != nil {
		return err
	}
	// Make the new link beside the old one and rename it over it: the site
	// always has a current release, never a missing one.
	tmp := s.link + ".tmp"
	os.Remove(tmp)
	if err := os.Symlink(dir, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, s.link)
}
