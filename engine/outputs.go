package engine

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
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
// Outputs carry IDs, names, paths and secret references, never secret
// values: the state file is plain text. Save a reference (such as
// keychain:service/account) and let the step that needs the secret resolve
// it. A run that finishes drops the outputs from the state file, since only
// a resume needs them. Keep outputs small: the state is rewritten after
// every step. Any string round-trips exactly, including bytes that aren't
// valid UTF-8.
//
// A Check that finds the step done should set the step's outputs too, from
// what is already there: a fresh run skips the step after its Check, and
// later steps still need the outputs. In a dry run, only outputs that
// Checks set exist. A gate's plan may run a Check before its step's turn,
// so a Check should only set outputs from what already exists.
//
// On a nil Env, SetOutput does nothing.
func (e *Env) SetOutput(key, value string) {
	if e == nil {
		return
	}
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
// ErrNoOutput that names the step and the key. A nil Env has no outputs.
func (e *Env) Output(step, key string) (string, error) {
	if e == nil {
		return "", noOutputError{step: step, key: key}
	}
	step = e.scope + step // inside a scope, the names the process knows
	v, ok := e.outputs[step][key]
	if !ok {
		return "", noOutputError{step, key, e.ran[step]}
	}
	return v, nil
}

// Outputs returns a copy of every output set so far, by step name and then
// key, for a step that passes them all on, such as to a script. Inside a scope
// (see Scope) they are those of the process the step is of, under the names it
// knows: another process's outputs aren't its to see.
func (e *Env) Outputs() map[string]map[string]string {
	all := map[string]map[string]string{}
	if e == nil {
		return all
	}
	for step, kv := range e.outputs {
		if name, ok := strings.CutPrefix(step, e.scope); ok {
			all[name] = maps.Clone(kv)
		}
	}
	return all
}

// Params returns a copy of the parameter values the run was started with
// (Options.Params).
func (e *Env) Params() map[string]string {
	if e == nil || e.params == nil {
		return map[string]string{}
	}
	return maps.Clone(e.params)
}

// Target returns the name of the environment the run acts on
// (Options.Target), or "" when there is none.
func (e *Env) Target() string {
	if e == nil {
		return ""
	}
	return e.target
}

// noOutputError is ErrNoOutput for one step and key. ran says the step
// completed in this run (or the one it resumes) without setting it.
type noOutputError struct {
	step, key string
	ran       bool
}

func (e noOutputError) Error() string {
	msg := fmt.Sprintf("step %q has not set output %q", e.step, e.key)
	if e.ran {
		msg += "; it ran, so it doesn't set that output, or its Check reports done without setting it"
	}
	return msg
}

func (e noOutputError) Is(target error) bool { return target == ErrNoOutput }

// fingerprint identifies a process by its Version and its step names in
// order, so a resume can tell that the steps changed since the run started.
func fingerprint(version string, steps []Step) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s", len(version), version) // length-prefixed: unambiguous
	for _, s := range steps {
		fmt.Fprintf(h, "%d:%s", len(s.Name()), s.Name())
		fingerprintScope(h, s)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Fingerprint is the fingerprint of a process with this Version and these
// steps, which the state and every audit line of a run record as its process:
// a program that wants to know whether a process is still the one a run
// recorded builds the steps with that run's values and compares.
func Fingerprint(version string, steps []Step) string { return fingerprint(version, steps) }

// savedOutput is one output as the state file stores it. JSON strings must
// be valid UTF-8, so an output whose key or value isn't is stored in base64.
type savedOutput struct {
	Step   string `json:"step"`
	Key    string `json:"key"`
	Value  string `json:"value"`
	Base64 bool   `json:"base64,omitzero"`
}

// saveOutputs lists outputs in a stable order for the state file.
func saveOutputs(outputs map[string]map[string]string) []savedOutput {
	var saved []savedOutput
	for step, kv := range outputs {
		for key, value := range kv {
			o := savedOutput{Step: step, Key: key, Value: value}
			if !utf8.ValidString(key) || !utf8.ValidString(value) {
				o.Key = base64.StdEncoding.EncodeToString([]byte(key))
				o.Value = base64.StdEncoding.EncodeToString([]byte(value))
				o.Base64 = true
			}
			saved = append(saved, o)
		}
	}
	slices.SortFunc(saved, func(a, b savedOutput) int {
		return cmp.Or(cmp.Compare(a.Step, b.Step), cmp.Compare(a.Key, b.Key))
	})
	return saved
}

// loadOutputs turns saved outputs back into the map steps use.
func loadOutputs(saved []savedOutput) (map[string]map[string]string, error) {
	outputs := map[string]map[string]string{}
	for _, o := range saved {
		if o.Base64 {
			key, err := base64.StdEncoding.DecodeString(o.Key)
			if err != nil {
				return nil, fmt.Errorf("output of step %q: %w", o.Step, err)
			}
			value, err := base64.StdEncoding.DecodeString(o.Value)
			if err != nil {
				return nil, fmt.Errorf("output of step %q: %w", o.Step, err)
			}
			o.Key, o.Value = string(key), string(value)
		}
		if outputs[o.Step] == nil {
			outputs[o.Step] = map[string]string{}
		}
		outputs[o.Step][o.Key] = o.Value
	}
	return outputs, nil
}
