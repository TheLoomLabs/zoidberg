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
// content. Apply writes a temporary file beside it, syncs it and renames it
// over the file, so the file never holds part of the content. A new file
// gets mode 0644. A replaced file keeps its mode and, on Unix, its owner and
// group; when they can't be kept, for example because the tool doesn't run
// as root and the file belongs to another user, Apply fails and leaves the
// file as it was. When path is a symbolic link, the file it points to is
// replaced and the link kept; a link to nothing is an error. The directory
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
	path, err := resolve(s.path)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	old, err := statFile(path)
	switch {
	case err == nil:
		mode = old.Mode().Perm()
	case errors.Is(err, fs.ErrNotExist):
		old = nil
	default:
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after a failure; a rename leaves nothing to remove
	if _, err := tmp.Write(s.content); err != nil {
		tmp.Close()
		return err
	}
	// Synced before the rename, so a power loss can't leave the file empty.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	if old != nil {
		if err := keepOwner(tmp.Name(), old); err != nil {
			return fmt.Errorf("keep the owner and group of %s: %w", path, err)
		}
	}
	return os.Rename(tmp.Name(), path)
}

// statFile is os.Stat; tests replace it to stand in for another user's file.
var statFile = os.Stat

// resolve returns the file that path names, following symbolic links, so
// replacing it keeps a link and changes what the link points to. A path
// where nothing is yet is returned as it is.
func resolve(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		return real, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("%s is a symbolic link to a file that doesn't exist", path)
	}
	return path, nil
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
