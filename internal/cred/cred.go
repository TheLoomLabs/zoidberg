// Package cred holds the credentials that one run asks a secrets service for,
// such as a database login Vault makes for it, so that they are made when a
// step first needs one, shared by every use in the run, and revoked when the
// run ends, whatever the outcome.
//
// The run (engine.Runner) puts a Set in the context its steps get; the code that
// resolves a reference (package secret) makes the credential through the Set,
// which remembers it. The package has no dependencies, so that both can use it.
package cred

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// Cred is one credential made for a run.
type Cred struct {
	// ID names the credential to the service that made it, such as a Vault
	// lease ID. It lets whoever may revoke it do that, and nothing more: it is
	// noted in the run's history and state, never the values.
	ID string
	// Path says where it was made, such as database/creds/app-prod.
	Path string
	// Expires is when the service ends it on its own.
	Expires time.Time
	// Data is what the service returned for use: secret, kept in memory only.
	Data []byte
	// Revoke ends the credential now.
	Revoke func(ctx context.Context) error
	// Warning is something the person should know before the credential is
	// used, such as that the tool can't revoke it.
	Warning string
}

// identifiers are the names of fields that describe a credential or say who it
// is for, which a message may rightly show, as opposed to what proves it: a user
// name, the host and port an SSH one-time password is for, a certificate.
var identifiers = map[string]bool{
	"username": true, "user": true, "access_key": true, "ip": true, "port": true,
	"key_type": true, "serial_number": true, "certificate": true, "issuing_ca": true,
}

// MinSecret is the length below which the value of a field whose name doesn't
// say it is a secret is not taken for one: a shorter one, such as a key size,
// would be taken out of every text that happens to hold it.
const MinSecret = 8

// secretName reports whether a field's name says its value is a secret, which is
// then taken out whatever its length: a short password is still a password.
func secretName(name string) bool {
	n := strings.ToLower(name)
	if strings.HasSuffix(n, "_type") {
		return false // "private_key_type" is "rsa", not a key
	}
	for _, part := range []string{"password", "passwd", "secret", "token", "passphrase", "private"} {
		if strings.Contains(n, part) {
			return true
		}
	}
	return n == "key" || strings.HasSuffix(n, "_key") && !strings.HasPrefix(n, "public")
}

// Values returns the strings and numbers in Data that make the credential
// work, to be kept out of anything shown, such as an error that quotes them.
// The fields that only describe it or name the holder are not among them. A
// field named like a secret (password, secret_key, security_token, private_key,
// key) counts whatever its length; any other field only from MinSecret.
func (c *Cred) Values() []string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(c.Data, &fields) != nil {
		return nil
	}
	var out []string
	for name, raw := range fields {
		if identifiers[name] {
			continue
		}
		floor := MinSecret
		if secretName(name) {
			floor = 1
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if len(s) >= floor {
				out = append(out, s)
			}
		} else if n := string(raw); len(n) >= floor && (n[0] == '-' || n[0] >= '0' && n[0] <= '9') {
			out = append(out, n)
		}
	}
	return out
}

// Hooks are told what happens to the credentials of a Set. Any may be nil.
type Hooks struct {
	// Made is called when a credential is made, before its values are given to
	// any step. If it fails, the credential is revoked and the use fails.
	Made func(ctx context.Context, c *Cred) error
}

// Set is the credentials of one run.
type Set struct {
	hooks Hooks
	mu    sync.Mutex
	byKey map[string]*Cred
	order []*Cred
}

// NewSet returns an empty Set.
func NewSet(h Hooks) *Set { return &Set{hooks: h, byKey: map[string]*Cred{}} }

type ctxKey struct{}

// With returns ctx carrying set.
func With(ctx context.Context, set *Set) context.Context {
	return context.WithValue(ctx, ctxKey{}, set)
}

// From returns the Set of the run ctx belongs to, or nil outside a run.
func From(ctx context.Context) *Set {
	set, _ := ctx.Value(ctxKey{}).(*Set)
	return set
}

// Get returns the credential kept under key, making it with make the first
// time. Uses of one key share one credential, so the fields of it, such as a
// user name and its password, are of the same one. Concurrent uses wait for the
// first.
func (s *Set) Get(ctx context.Context, key string, make func(context.Context) (*Cred, error)) (*Cred, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.byKey[key]; ok {
		return c, nil
	}
	c, err := make(ctx)
	if err != nil {
		return nil, err
	}
	if s.hooks.Made != nil {
		if err := s.hooks.Made(ctx, c); err != nil {
			if c.Revoke != nil {
				_ = c.Revoke(context.WithoutCancel(ctx))
			}
			return nil, err
		}
	}
	s.byKey[key] = c
	s.order = append(s.order, c)
	return c, nil
}

// Made returns the credentials made so far, in the order they were made.
func (s *Set) Made() []*Cred {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*Cred(nil), s.order...)
}
