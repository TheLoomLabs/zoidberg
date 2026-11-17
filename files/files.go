// Package files makes steps for the most common file-system work: a
// directory that exists, a file with given content, and a path with nothing
// at it. They use Go's os package, not commands, so they work the same on
// every system and need no quoting.
//
//	files.Dir("releases-dir", "/srv/site/releases")
//	files.File("motd", "/etc/motd", "Maintenance on Sunday.\n")
//	files.File("app-env", "/etc/app/env", "DB_HOST=db1\n").WithMode(0o600)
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
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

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
// over the file, so the file never holds part of the content.
//
// A new file gets mode 0644, less the umask, as Dir's directories do. A
// replaced file keeps its mode and, on Unix, its owner and group; when they
// can't be kept, for example because the tool doesn't run as root and the
// file belongs to another user, Apply fails and leaves the file as it was.
// WithMode sets the mode instead: use 0600 for a file that holds
// credentials.
//
// When path is a symbolic link, the file it points to is replaced and the
// link kept; a link to nothing is an error. The directory must exist: put a
// Dir step before it.
func File(name, path, content string) *FileStep {
	return &FileStep{name: name, path: path, content: []byte(content)}
}

// FileStep is the step File returns.
type FileStep struct {
	name, path string
	content    []byte
	mode       fs.FileMode // 0: a new file's default, or the old file's
}

// WithMode makes the file's permissions exactly mode, such as 0600, for a
// new file and a replaced one: the check also says not done when the file
// has another mode. The umask doesn't apply. Only the permission bits
// (0777) are used, so setuid, setgid and sticky are dropped, and 0 means no
// mode, as without WithMode. On Windows, where a file is
// only read-only or not, that is all WithMode sets and the check compares:
// a mode without the owner's write bit, such as 0444, makes it read-only.
func (s *FileStep) WithMode(mode fs.FileMode) *FileStep {
	s.mode = mode.Perm()
	return s
}

func (s *FileStep) Name() string { return s.name }

func (s *FileStep) Check(context.Context, *engine.Env) (bool, error) {
	have, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !bytes.Equal(have, s.content) {
		return false, nil
	}
	if s.mode == 0 {
		return true, nil
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return false, err
	}
	return sameMode(runtime.GOOS, info.Mode().Perm(), s.mode), nil
}

// sameMode reports whether a file with permissions have meets want. Windows
// keeps only whether a file is read-only, which Go shows as the owner's
// write bit, so there only that bit is compared.
func sameMode(goos string, have, want fs.FileMode) bool {
	if goos == "windows" {
		return have&0o200 == want&0o200
	}
	return have == want
}

func (s *FileStep) Apply(context.Context, *engine.Env) error {
	path, err := resolve(s.path)
	if err != nil {
		return err
	}
	mode := s.mode
	old, err := statFile(path)
	switch {
	case err == nil:
		if mode == 0 {
			mode = old.Mode().Perm()
		}
	case errors.Is(err, fs.ErrNotExist):
		old = nil
	default:
		return err
	}
	// Content such as a credential must never be readable by more users
	// than the file will be. When the final mode is known, the temporary
	// file is the owner's alone until its owner and group are the final
	// ones, and only then gets that mode. A new file without WithMode is
	// created with its final mode, 0644 less the umask, and keeps it.
	perm := fs.FileMode(0o644)
	if mode != 0 {
		perm = mode & 0o700
	}
	tmp, err := createTemp(path, perm)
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
	written(tmp.Name())
	if old != nil {
		if err := keepOwner(tmp.Name(), old); err != nil {
			return fmt.Errorf("keep the owner and group of %s: %w", path, err)
		}
	}
	if mode != 0 {
		if err := os.Chmod(tmp.Name(), mode); err != nil {
			return err
		}
	}
	return os.Rename(tmp.Name(), path)
}

// createTemp creates a new file beside path with permissions perm less the
// umask, which os.CreateTemp can't do: it always uses 0600.
func createTemp(path string, perm fs.FileMode) (*os.File, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	for {
		name := filepath.Join(dir, "."+base+".tmp"+strconv.FormatUint(rand.Uint64(), 36))
		f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if !errors.Is(err, fs.ErrExist) {
			return f, err
		}
	}
}

// statFile is os.Stat; tests replace it to stand in for another user's file.
var statFile = os.Stat

// written is called with the temporary file's name once the content is in
// it; tests replace it to see the file as it was written.
var written = func(string) {}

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
