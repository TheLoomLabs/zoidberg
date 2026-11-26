package store

import (
	"context"
	"fmt"
	"sync"
)

// An Opener opens a store from the settings a tool's targets file gives it, a
// JSON object, for who, the name that others see as the holder of a lock.
type Opener func(ctx context.Context, settings []byte, who string) (Store, error)

var (
	mu      sync.Mutex
	openers = map[string]Opener{}
)

// Register makes a kind of store available to tools that build it in: a
// package for one, such as s3store, registers itself when it is imported, so
// a tool that doesn't import it carries none of its dependencies.
func Register(kind string, open Opener) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := openers[kind]; dup {
		panic("store: " + kind + " registered twice")
	}
	openers[kind] = open
}

// Open opens a store of a registered kind.
func Open(ctx context.Context, kind string, settings []byte, who string) (Store, error) {
	mu.Lock()
	open := openers[kind]
	mu.Unlock()
	if open == nil {
		return nil, fmt.Errorf("the targets file keeps state in %q, which this tool wasn't built with: its main package must import github.com/TheLoomLabs/zoidberg/%sstore (as _ \"...\"), then it is built in", kind, kind)
	}
	return open(ctx, settings, who)
}

// An Unlocker is a Dir whose lock can be broken by someone other than its
// holder, which a lock that ends with its process, as a file lock does, can't
// be, and needs no breaking.
type Unlocker interface {
	// Unlock takes the lock away from whoever holds it, saying who that was
	// ("" when nothing was locked), and fences the holder: what it writes
	// after this is refused, as when its lease is lost.
	Unlock(ctx context.Context) (held string, err error)
}
