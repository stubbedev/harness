package hooks

import "slices"

// FailureKind classifies why a hook or extension failed to deliver a
// verdict. The verdict itself is unchanged - a failing hook has no
// opinion - so the kind is what lets the transcript name the condition
// without reading the failure's prose.
type FailureKind string

const (
	// FailureExit is a non-zero exit that is not a decision.
	FailureExit FailureKind = "exit"
	// FailureTimeout is a hook that ran past its deadline.
	FailureTimeout FailureKind = "timeout"
	// FailureAbandoned is a hook that kept running after its deadline
	// and was left to finish on its own.
	FailureAbandoned FailureKind = "abandoned"
	// FailureHandler is an in-process handler that raised instead of
	// returning a verdict.
	FailureHandler FailureKind = "handler"
	// FailureLoad is an extension that never loaded, so none of its
	// tools, commands or handlers exist.
	FailureLoad FailureKind = "load"
)

// Failure is one hook or extension failure: a condition that left the
// event's verdict standing but which the user must see, because the
// policy did not actually run.
type Failure struct {
	// Hook names the hook command or extension that failed.
	Hook string `json:"hook,omitempty"`
	// Event is the event it was answering; empty for a failure outside
	// an event, such as an extension that failed to load.
	Event string `json:"event,omitempty"`
	// Kind is the condition, so a renderer can group without parsing.
	Kind FailureKind `json:"kind"`
	// Reason is the human-readable detail, ready to display.
	Reason string `json:"reason,omitempty"`
}

// Failures is one run's hook and extension failures, aggregated so a
// turn's failures render as a single line naming the count and the
// first reason. It is the typed value [HookMetadata.Failures] returns;
// nothing downstream parses the failures' prose to find out what
// happened.
type Failures struct {
	items []Failure
}

// Len is how many failures the run recorded.
func (f Failures) Len() int { return len(f.items) }

// First returns the first failure and whether there was one.
func (f Failures) First() (Failure, bool) {
	if len(f.items) == 0 {
		return Failure{}, false
	}
	return f.items[0], true
}

// All returns the failures in the order the hooks ran.
func (f Failures) All() []Failure { return slices.Clone(f.items) }

// collectFailures aggregates the failures of the hooks that ran, in
// config order. It is the one place a run's failures are gathered, so
// the aggregate result and the rendered metadata cannot disagree.
func collectFailures(infos []HookInfo) Failures {
	var f Failures
	for _, hi := range infos {
		if hi.Failure != nil {
			f.items = append(f.items, *hi.Failure)
		}
	}
	return f
}
