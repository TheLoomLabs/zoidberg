package engine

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
// The ready-made steps are Linters, and a step of your own can be one.
type Linter interface {
	Lint() []Finding
}

// LintOf returns what s says is wrong with how it is written, or nothing when
// it isn't a [Linter]. A step given limits or a purpose speaks for the step
// it wraps.
func LintOf(s Step) []Finding {
	if l, ok := s.(Linter); ok {
		return l.Lint()
	}
	return nil
}

// Lint forwards to the wrapped step, so Limit and Purpose don't hide it.
func (l *wrapped) Lint() []Finding { return LintOf(l.Step) }
