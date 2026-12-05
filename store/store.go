// Package store is where a tool keeps what a run leaves behind.
//
// That is the state that --resume continues, the lock that keeps two runs of an
// action apart, and the audit log, the history that runs, plans and reverts
// read. The engine and the cli reach all three only through a Store; they never
// open a file of their own.
//
// A Store keeps one Dir for each action and target, named by a key: a slash
// path such as "pg/user/create/target-prod". Local keeps the Dirs as
// directories of files under a base directory, and is what a tool uses unless
// it is given another.
//
// A store is shared by whoever uses it, so the cli and engine rely on only
// these promises, which a store must keep:
//
//   - Lock is exclusive: while one run holds a Dir's lock, Lock on that Dir
//     fails with ErrLocked, whoever asks.
//   - A Lease's SaveState replaces the state whole: a reader sees the old or
//     the new state, never a mixture, and when it returns nil the new state is
//     durable.
//   - A lost lock is fenced: once a Lease is lost, its SaveState, RemoveState,
//     RewriteAudit and Tidy fail with ErrLost and change nothing, so the run
//     that was too slow can't write over the one that took the lock. (A store
//     that can't lose a lock, as a file lock can't, needs no more than the lock.)
//     Appending audit lines needs no lock and overwrites nothing, so a run that
//     lost its lock may still say what it did.
//   - The audit lines of one Appender stay in the order they were appended.
//     Appenders of one Dir may be open at once, a run's and the one that
//     records a refusal, which takes no lock because it starts no run, and
//     none of their lines may be lost or torn. Rewriting the log, which runs
//     clean does, and Tidy need the lease.
//   - A lock may be lost while it is held (a store with leases): the Lease
//     says so through Lost, and the run stops.
package store

import (
	"context"
	"errors"
	"io"
	"io/fs"
)

// ErrLocked means another run holds the Dir's lock.
var ErrLocked = errors.New("another run is in progress")

// ErrLost means a Lease was lost: it lapsed or another run took the lock
// over, and what the holder tried to write through it was refused.
var ErrLost = errors.New("the lock was lost: another run may have taken it")

// ErrNotAnswering means a store did not answer its first request in time: it
// is out of reach, so whatever else uses it will fail the same way. Opening a
// store reports it, wrapped with where; use errors.Is(err, store.ErrNotAnswering).
var ErrNotAnswering = errors.New("the store didn't answer")

// ErrNotExist is what a read of something never written reports; use
// errors.Is(err, store.ErrNotExist).
var ErrNotExist = fs.ErrNotExist

// A Store holds the Dirs of a tool.
type Store interface {
	// Dir is the Dir for key, which needn't exist yet.
	Dir(key string) Dir
	// Keys lists the keys of the Dirs that have an audit log. A Dir that can't
	// be listed is reported to warn, and the rest are listed.
	Keys(ctx context.Context, warn func(error)) ([]string, error)
}

// A Dir is the state, lock and audit log of one action against one target.
type Dir interface {
	// String says where it is, for a message.
	String() string
	// Lock takes the Dir's lock, which a run holds for its whole duration, so
	// two runs of an action never overlap. It fails with ErrLocked when another
	// holds it, after waiting for a lock that is only taken for an instant.
	// Closing the Lease lets the lock go. A leftover of a run that crashed
	// while writing is cleaned up once the lock is held.
	Lock(ctx context.Context) (Lease, error)
	// Held fails with ErrLocked when a run holds the lock, and takes nothing
	// that a run can collide with for more than an instant. A Dir never locked
	// isn't held, and looking makes nothing.
	Held(ctx context.Context) error
	// LoadState returns the state a Lease's SaveState stored, or ErrNotExist.
	LoadState(ctx context.Context) ([]byte, error)
	Audit() Audit
}

// An Audit is a Dir's audit log: JSON lines, never changed once written, but
// by a Lease's RewriteAudit, which runs clean uses.
type Audit interface {
	// Appender opens the log for the lines of one invocation of the run
	// runID, or for one line, such as a refusal's, that starts no run. It
	// takes no lock: others may be appending at the same time, and a
	// RewriteAudit that runs meanwhile must not lose a line that isn't of a run it
	// removes.
	Appender(ctx context.Context, runID string) (Appender, error)
	// Read calls fn with each line, oldest first, until fn returns false. It
	// returns ErrNotExist for a log never written. A line has no limit on its
	// size, which a start line needs: it holds the run's values.
	Read(ctx context.Context, fn func(Line) bool) error
	// ReadBackward calls fn with each line, newest first, and reads no more
	// than it must: the runs command lists the newest runs of a long history.
	ReadBackward(ctx context.Context, fn func(Line) bool) error
}

// A Lease is a lock that is held, and what changes under it. A lock that ends
// with the process that holds it, as a file lock does, can't be lost; one in a
// shared store, that a crashed holder can't give back, is a lease with an
// expiry that its holder renews, and that another run may take over once it
// has lapsed. What a Lease writes it writes only while it is still the lock's
// holder: after it is lost every change fails with ErrLost.
type Lease interface {
	io.Closer
	// Lost is closed when the lock is lost while held: the lease couldn't be
	// renewed, or another run took it over. The run stops starting steps and
	// cancels the one in progress. It may be nil, for a lock that can't be
	// lost.
	Lost() <-chan struct{}
	// SaveState replaces the state whole and durably.
	SaveState(ctx context.Context, data []byte) error
	// RemoveState removes the state; none is not an error.
	RemoveState(ctx context.Context) error
	// RewriteAudit replaces the audit log with its lines for which keep is
	// true, or removes it when none is left, and reports whether any is. A line
	// that is appended meanwhile, which takes no lock, must not be lost by a
	// shared store, which rewrites only the objects of what it drops. The local
	// file is read and replaced whole, so it can lose a line appended in that
	// instant, as it always could.
	RewriteAudit(ctx context.Context, keep func(line []byte) bool) (left bool, err error)
	// Tidy removes what is left of the Dir, and of its parents up to the
	// action's, when it holds no state and no audit log.
	Tidy(ctx context.Context)
}

// An Appender adds lines to an audit log.
type Appender interface {
	// Append adds a line, which has no newline in it, and has it kept when it
	// returns nil.
	Append(line []byte) error
	Close() error
}

// A Line is one line of an audit log.
type Line struct {
	// Data is the line without its newline. It is valid only during the call
	// that got it.
	Data []byte
	// Where says which line it is, such as "/path/audit.jsonl:12", for a
	// warning. It is valid only during the call.
	Where func() string
}
