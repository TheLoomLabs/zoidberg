package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// buildStep writes the release into dir and outputs dir as "dir".
type buildStep struct{ dir, version string }

func (s *buildStep) Name() string { return "build" }

func (s *buildStep) Check(_ context.Context, env *engine.Env) (bool, error) {
	if _, err := os.Stat(filepath.Join(s.dir, "index.html")); err != nil {
		return false, nil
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
	target, err := os.Readlink(s.link)
	return err == nil && target == dir, nil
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
