package engine

import (
	"slices"
	"sync"
)

// The rules a step can break by how it is written, which a [Linter] reports
// and a tool's lint command shows. Each has a section of its own, with this
// name, in the linting guide.
const (
	// RuleNoCheck: the step has no check, so its apply runs on every run and a
	// dry run can't say whether it would change anything.
	RuleNoCheck = "no-check"
	// RuleCheckIsApply: the check is the same command, statement or request as
	// the apply, so the check makes the change.
	RuleCheckIsApply = "check-is-apply"
	// RuleCheckMethod: an HTTP check that doesn't use GET or HEAD, which the
	// run refuses.
	RuleCheckMethod = "check-method"
)

// A Finding is one thing a [Linter] says is wrong with how a step is written.
type Finding struct {
	// Rule is the rule's name, such as RuleNoCheck.
	Rule string
	// Message says what is wrong and what to do, in one line, without the
	// step's name, which the lint command adds.
	Message string
}

// A Linter is a step that can say, from its own fields alone, what is wrong
// with how it is written: a mistake the code already shows, before any run.
// A step that can't be sure, because part of it is only known when it runs,
// reports nothing: a finding must be right every time. Lint must not run
// anything or read anything outside the step, as Check must only read.
//
// A step of your own can be a Linter. Take care when it embeds another
// step: its methods, Lint among them, are the outer type's too, and judge the
// embedded step's fields, not what your Check and Apply use. Define Lint on the
// outer type to say what is true of it, even if it says nothing.
// The ready-made steps are not Linters: their packages register what they
// say about each type with [RegisterLinter], so a type of your own that
// embeds one is never taken for it.
type Linter interface {
	Lint() []Finding
}

var (
	lintMu  sync.Mutex
	linters []func(Step) ([]Finding, bool)
)

// RegisterLinter adds a function that says what is wrong with the steps of a
// package: it returns the findings, and true, for a step of a type it knows
// (by a type assertion on the exact type), and false for any other. A package
// that has ready-made steps calls it from init, so that a tool that uses the
// steps has their rules, and one that doesn't has nothing.
func RegisterLinter(f func(Step) ([]Finding, bool)) {
	lintMu.Lock()
	defer lintMu.Unlock()
	linters = append(linters, f)
}

// LintOf returns what s says is wrong with how it is written: its own Lint,
// when it is a [Linter], else what a registered function says of its type, or
// nothing. A step given limits or a purpose speaks for the step it wraps.
func LintOf(s Step) []Finding {
	if l, ok := s.(Linter); ok {
		return l.Lint()
	}
	lintMu.Lock()
	fs := slices.Clone(linters)
	lintMu.Unlock()
	for _, f := range fs {
		if found, ok := f(s); ok {
			return found
		}
	}
	return nil
}

// Lint forwards to the wrapped step, so Limit and Purpose don't hide it.
func (l *wrapped) Lint() []Finding { return LintOf(l.Step) }
