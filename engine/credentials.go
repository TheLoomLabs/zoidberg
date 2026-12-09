package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/TheLoomLabs/zoidberg/internal/cred"
	"github.com/TheLoomLabs/zoidberg/internal/printable"
	"github.com/TheLoomLabs/zoidberg/internal/redact"
	"github.com/TheLoomLabs/zoidberg/store"
)

// credNote is what the state says of a credential made for the run: its ID,
// where it was made and when it ends by itself. Not what it holds.
type credNote struct {
	ID      string    `json:"id"`
	Path    string    `json:"path"`
	Expires time.Time `json:"expires,omitzero"`
}

// credentialTimeout bounds each revoke, which a run does after it ends, when
// its own context may be cancelled by a signal.
const credentialTimeout = 30 * time.Second

// trackCredentials puts the run's credential set in the context the steps get,
// and ends what it made when the run ends: the returned function does that,
// and is to be deferred. A credential is noted in the state and the audit log
// before any step can use it. Credentials that an earlier run left (the state
// has their IDs) are revoked first. A dry run writes no history, except for the
// credentials it made: they were real, and who had access, and for how long,
// has an answer. A Runner that runs inside another one's context shares its
// set, and the outer run revokes.
func (r *Runner) trackCredentials(ctx context.Context, env *Env, scrub *scrubber, prompt io.Writer, emit func(Event), st *state, lease store.Lease, appendTo func(store.Appender, auditRecord) error, audit *store.Appender, dir store.Dir, keepsAudit bool) (context.Context, func()) {
	if cred.From(ctx) != nil {
		return ctx, func() {}
	}
	keepsState := lease != nil && !env.DryRun
	save := func() error {
		if !keepsState {
			return nil
		}
		return saveState(ctx, lease, *st)
	}
	// Where the lines go: the run's audit log, or for a dry run that made a
	// credential, one of its own, with a start and an end line.
	var dry store.Appender
	line := func(rec auditRecord) error {
		if *audit != nil {
			return appendTo(*audit, rec)
		}
		if !env.DryRun || !keepsAudit {
			return nil
		}
		if dry == nil {
			a, err := dir.Audit().Appender(ctx, st.RunID)
			if err != nil {
				return fmt.Errorf("open audit log: %w", err)
			}
			dry = a
			if err := appendTo(dry, auditRecord{Run: "start", User: Operator(), DryRun: true, Reason: r.Reason, Change: r.Change}); err != nil {
				return err
			}
		}
		return appendTo(dry, rec)
	}
	tell := func(result Result, n credNote, err error) {
		e := Event{Event: "credential", Result: result, Lease: n.ID, Path: n.Path, Expires: n.Expires}
		if err != nil {
			e.Error = err.Error()
		}
		emit(e)
	}
	rec := func(result Result, n credNote, err error) error {
		a := auditRecord{Result: result, Lease: n.ID, Path: n.Path, Expires: n.Expires}
		if err != nil {
			a.Error = err.Error()
		}
		return line(a)
	}
	revoke := func(rctx context.Context, n credNote, ending func(context.Context) error) error {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(rctx), credentialTimeout)
		defer cancel()
		return ending(rctx)
	}
	drop := func(id string) {
		kept := st.Credentials[:0]
		for _, n := range st.Credentials {
			if n.ID != id {
				kept = append(kept, n)
			}
		}
		st.Credentials = kept
	}
	failed := func(n credNote, err error) {
		fmt.Fprintf(prompt, "warning: the credential %s (lease %s) was not revoked: %s; it stays valid until %s, and the next run of this action on this target with the same values tries again\n",
			printable.Line(n.Path), printable.Line(n.ID), printable.Line(err.Error()), n.Expires.Local().Format("2006-01-02 15:04:05"))
	}

	// What an earlier run left.
	if keepsState && len(st.Credentials) > 0 {
		left := append([]credNote(nil), st.Credentials...)
		for _, n := range left {
			switch {
			case !n.Expires.IsZero() && !r.clock().Before(n.Expires):
				drop(n.ID)
				_ = rec(CredentialExpired, n, nil)
				tell(CredentialExpired, n, nil)
			case r.RevokeCredential == nil:
				fmt.Fprintf(prompt, "warning: the credential %s (lease %s) of an earlier run was left behind, and this tool can't revoke it; it ends by itself at %s\n", printable.Line(n.Path), printable.Line(n.ID), n.Expires.Local().Format("2006-01-02 15:04:05"))
			default:
				id := n.ID
				if err := revoke(ctx, n, func(c context.Context) error { return r.RevokeCredential(c, id) }); err != nil {
					_ = rec(CredentialNotRevoked, n, err)
					tell(CredentialNotRevoked, n, err)
					failed(n, err)
					continue
				}
				drop(n.ID)
				_ = rec(CredentialRevoked, n, nil)
				tell(CredentialRevoked, n, nil)
				fmt.Fprintf(prompt, "%-11s credential %s (lease %s), left by an earlier run\n", "revoked", printable.Line(n.Path), printable.Line(n.ID))
			}
		}
		if err := save(); err != nil {
			fmt.Fprintf(prompt, "warning: the state couldn't be written after revoking credentials of an earlier run: %v\n", err)
		}
	}

	set := cred.NewSet(cred.Hooks{Made: func(ctx context.Context, c *cred.Cred) error {
		scrub.add(c.Values()) // before anything can show it
		n := credNote{ID: c.ID, Path: c.Path, Expires: c.Expires}
		// Before a step can use it: if the state or the history can't say it exists, it is not used.
		if keepsState {
			st.Credentials = append(st.Credentials, n)
			if err := save(); err != nil {
				drop(c.ID)
				return fmt.Errorf("the credential %s was made and is being revoked, because the state couldn't record it: %w", c.Path, err)
			}
		}
		if err := rec(CredentialMade, n, nil); err != nil {
			drop(c.ID)
			return fmt.Errorf("the credential %s was made and is being revoked, because the history couldn't record it: %w", c.Path, err)
		}
		tell(CredentialMade, n, nil)
		fmt.Fprintf(prompt, "%-11s credential %s (lease %s, ends %s)\n", "made", printable.Line(c.Path), printable.Line(c.ID), c.Expires.Local().Format("15:04:05"))
		if c.Warning != "" {
			fmt.Fprintf(prompt, "warning: %s\n", printable.Line(c.Warning))
		}
		return nil
	}})
	end := func() {
		made := set.Made()
		for i := len(made) - 1; i >= 0; i-- {
			c := made[i]
			n := credNote{ID: c.ID, Path: c.Path, Expires: c.Expires}
			err := revoke(ctx, n, c.Revoke)
			if err != nil {
				// What the service says may quote the credential.
				err = errors.New(redact.Text(err.Error(), redact.Forms(c.Values())))
				_ = rec(CredentialNotRevoked, n, err)
				tell(CredentialNotRevoked, n, err)
				failed(n, err)
				continue
			}
			drop(c.ID)
			_ = rec(CredentialRevoked, n, nil)
			tell(CredentialRevoked, n, nil)
			fmt.Fprintf(prompt, "%-11s credential %s (lease %s)\n", "revoked", printable.Line(c.Path), printable.Line(c.ID))
		}
		if len(made) > 0 {
			if err := save(); err != nil {
				fmt.Fprintf(prompt, "warning: the state couldn't be written after revoking credentials: %v\n", err)
			}
		}
		if dry != nil {
			_ = appendTo(dry, auditRecord{Run: "end", Result: "dry-run"})
			dry.Close()
		}
	}
	// What the steps print and what they fail with doesn't carry the values.
	origOut, origPrompt := env.Out, env.Prompt
	if env.Out != nil {
		env.Out = scrub.writer(env.Out)
	}
	if env.Prompt != nil {
		env.Prompt = scrub.writer(env.Prompt)
	}
	restore := func() { env.Out, env.Prompt = origOut, origPrompt }
	return cred.With(ctx, set), func() { end(); restore() }
}

func replaceForms(s string, forms []string) string {
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, "[redacted]")
	}
	return s
}

// scrubbed is an error whose message has the values of the run's credentials
// taken out; the error it wraps is still what errors.Is and As look at, which
// also means errors.Unwrap reaches the original message.
type scrubbed struct {
	msg string
	err error
}

func (e *scrubbed) Error() string { return e.msg }
func (e *scrubbed) Unwrap() error { return e.err }

// A scrubber takes the values of the credentials made for a run out of what the
// run shows or keeps: every outlet of the run goes through one, so that no path
// (a step's error, the plan a gate prints, an event, a history line, the error
// the run ends with) has to remember to. Before the run has made a credential it
// changes nothing.
type scrubber struct {
	mu     sync.Mutex
	values []string
	f      []string
}

// add makes the values of a credential that was made ones to take out. The
// scrubber has its own list because it is asked from inside the code that makes
// a credential, which holds the set.
func (s *scrubber) add(values []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values = append(s.values, values...)
	s.f = redact.Forms(s.values)
}

func (s *scrubber) forms() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f
}

func (s *scrubber) text(t string) string {
	if t == "" {
		return t
	}
	if forms := s.forms(); len(forms) > 0 {
		return replaceForms(t, forms)
	}
	return t
}

// err is err with the values taken out of its message; an error that holds none
// is returned as it is, so are errors.Is and As.
func (s *scrubber) err(err error) error {
	if err == nil {
		return nil
	}
	if msg := err.Error(); s.text(msg) != msg {
		return &scrubbed{msg: s.text(msg), err: err}
	}
	return err
}

func (s *scrubber) event(e Event) Event {
	e.Text, e.Error, e.Changes = s.text(e.Text), s.text(e.Error), s.text(e.Changes)
	return e
}

func (s *scrubber) audit(rec auditRecord) auditRecord {
	rec.Error = s.text(rec.Error)
	return rec
}

// writer is w with the values taken out of what is written. A value split
// between two writes isn't found.
func (s *scrubber) writer(w io.Writer) io.Writer { return scrubWriter{w: w, s: s} }

type scrubWriter struct {
	w io.Writer
	s *scrubber
}

func (w scrubWriter) Write(p []byte) (int, error) {
	forms := w.s.forms()
	if len(forms) == 0 {
		return w.w.Write(p)
	}
	if out := replaceForms(string(p), forms); out != string(p) {
		_, err := io.WriteString(w.w, out)
		return len(p), err
	}
	return w.w.Write(p)
}
