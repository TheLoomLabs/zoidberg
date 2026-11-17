// Package files makes steps for the most common file-system work: a
// directory that exists, a file with given content, and a path with nothing
// at it. They use Go's os package, not commands, so they work the same on
// every system and need no quoting.
//
//	files.Dir("releases-dir", "/srv/site/releases")
//	files.File("motd", "/etc/motd", "Maintenance on Sunday.\n")
//	files.Absent("old-cache", "/var/cache/site")
//
// Their checks only read. A check that can't tell, for example because of a
// missing permission, fails the step rather than reporting it not done.
package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/TheLoomLabs/zoidberg/engine"
)

// Dir returns a step that makes sure path is a directory, creating it and
// any missing parents (mode 0755, less the umask). It fails if something
// other than a directory is at path.
func Dir(name, path string) engine.Step { return &dirStep{name: name, path: path} }

type dirStep struct{ name, path string }

func (s *dirStep) Name() string { return s.name }

func (s *dirStep) Check(context.Context, *engine.Env) (bool, error) {
	info, err := os.Stat(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !info.IsDir():
		return false, fmt.Errorf("%s exists and is not a directory", s.path)
	}
	return true, nil
}

func (s *dirStep) Apply(context.Context, *engine.Env) error {
	return os.MkdirAll(s.path, 0o755)
}

// File returns a step that makes sure the file at path holds exactly
// content. Apply writes a temporary file beside it and renames it over
// path, so the file never holds part of the content; a new file gets mode
// 0644, and a replaced one keeps its mode. The directory
// must exist: put a Dir step before it.
func File(name, path, content string) engine.Step {
	return &fileStep{name: name, path: path, content: []byte(content)}
}

type fileStep struct {
	name, path string
	content    []byte
}

func (s *fileStep) Name() string { return s.name }

func (s *fileStep) Check(context.Context, *engine.Env) (bool, error) {
	have, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return bytes.Equal(have, s.content), nil
}

func (s *fileStep) Apply(context.Context, *engine.Env) error {
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(s.path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), "."+filepath.Base(s.path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after a failure; a rename leaves nothing to remove
	if _, err := tmp.Write(s.content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// Absent returns a step that makes sure nothing is at path, removing a file,
// a link, or a directory with everything in it.
func Absent(name, path string) engine.Step { return &absentStep{name: name, path: path} }

type absentStep struct{ name, path string }

func (s *absentStep) Name() string { return s.name }

func (s *absentStep) Check(context.Context, *engine.Env) (bool, error) {
	_, err := os.Lstat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}

func (s *absentStep) Apply(context.Context, *engine.Env) error {
	return os.RemoveAll(s.path)
}
