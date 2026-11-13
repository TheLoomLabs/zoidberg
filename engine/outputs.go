package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrNoOutput means a step asked for an output that isn't set: the step
// that would set it hasn't run in this run, or doesn't set that key.
var ErrNoOutput = errors.New("output not set")

// ErrChanged means Resume found that the action's steps or Version changed
// since the run started. Options.AllowChanged resumes anyway. The error
// Run returns is a *ChangedError.
var ErrChanged = errors.New("the process changed since the run started")

// ChangedError is ErrChanged with the fingerprint that started the run and
// the current one.
type ChangedError struct{ Started, Now string }

func (e *ChangedError) Error() string {
	return fmt.Sprintf("%v (fingerprint %s, now %s)", ErrChanged, e.Started, e.Now)
}

func (e *ChangedError) Is(target error) bool { return target == ErrChanged }

// SetOutput saves value as the running step's output key, for later steps
// to read with Output. Outputs are kept in the state file with the step's
// progress, so a resumed run still has the outputs of the steps it skips.
//
// The state file is plain text: never put a secret in an output. Save a
// secret reference (such as keychain:service/account) instead and resolve
// it where it's used.
//
// A Check that finds the step done should set the step's outputs too, from
// what is already there: a fresh run skips the step after its Check, and
// later steps still need the outputs. In a dry run, only outputs that
// Checks set exist. A gate's plan may run a Check before its step's turn,
// so a Check should only set outputs from what already exists.
func (e *Env) SetOutput(key, value string) {
	if e.outputs == nil {
		e.outputs = map[string]map[string]string{}
	}
	if e.outputs[e.step] == nil {
		e.outputs[e.step] = map[string]string{}
	}
	e.outputs[e.step][key] = value
}

// Output returns the output key that step set earlier in this run, or in
// the run it resumes. An output that isn't set is an error wrapping
// ErrNoOutput that names the step and the key.
func (e *Env) Output(step, key string) (string, error) {
	v, ok := e.outputs[step][key]
	if !ok {
		return "", noOutputError{step, key}
	}
	return v, nil
}

// noOutputError is ErrNoOutput for one step and key.
type noOutputError struct{ step, key string }

func (e noOutputError) Error() string {
	return fmt.Sprintf("step %q has not set output %q", e.step, e.key)
}

func (e noOutputError) Is(target error) bool { return target == ErrNoOutput }

// fingerprint identifies a process by its Version and its step names in
// order, so a resume can tell that the steps changed since the run started.
func fingerprint(version string, steps []Step) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s", len(version), version) // length-prefixed: unambiguous
	for _, s := range steps {
		fmt.Fprintf(h, "%d:%s", len(s.Name()), s.Name())
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
