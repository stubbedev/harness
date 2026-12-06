package hooks

import (
	"context"

	"github.com/stubbedev/harness/internal/config"
)

// Registry fires hook events from anywhere in the agent pipeline. It reads
// the live config on every fire, so config reloads (including hook changes)
// take effect on the next event without rebuilding agents.
//
// Alongside the shell commands in the config it can carry in-process
// dispatchers (Lua extensions), whose handlers answer the same events.
// Both sources are aggregated together: a deny from either denies.
//
// A nil *Registry is valid and inert: every method treats it as "no hooks
// configured", so callers can hold an optional Registry without nil checks.
type Registry struct {
	cfg         *config.ConfigStore
	cwd         string
	projectDir  string
	dispatchers []Dispatcher
}

// NewRegistry builds a Registry over the config store. cwd is the working
// directory hook commands run in; projectDir is exposed to them as
// HARNESS_PROJECT_DIR. dispatchers are the in-process handlers answering
// the same events; they are fixed at construction so Run never races a
// late attachment. Nil interface values are dropped; a typed nil (such as
// an absent *extensions.Host) is kept and must be nil-safe itself.
func NewRegistry(cfg *config.ConfigStore, cwd, projectDir string, dispatchers ...Dispatcher) *Registry {
	r := &Registry{cfg: cfg, cwd: cwd, projectDir: projectDir}
	for _, d := range dispatchers {
		if d != nil {
			r.dispatchers = append(r.dispatchers, d)
		}
	}
	return r
}

// Has reports whether any hooks are configured for the event, in the
// config or in an attached dispatcher. Nil-safe.
func (r *Registry) Has(event string) bool {
	if r == nil {
		return false
	}
	if r.cfg != nil && len(r.cfg.Config().Hooks[event]) > 0 {
		return true
	}
	for _, d := range r.dispatchers {
		if d.Has(event) {
			return true
		}
	}
	return false
}

// Run fires the event through every configured hook and every attached
// dispatcher. The context's Event field must be set; CWD defaults to the
// registry's working directory. Nil-safe: a nil registry reports "no
// hooks ran".
func (r *Registry) Run(ctx context.Context, ec EventContext) (AggregateResult, error) {
	if r == nil {
		return AggregateResult{Decision: DecisionNone}, nil
	}
	// Failures that happened outside an event (an extension that never
	// loaded) ride along with the next event, so they reach the turn's
	// tool result instead of only the log.
	pending := r.takePendingFailures()
	if !r.Has(ec.Event) && len(pending) == 0 {
		return AggregateResult{Decision: DecisionNone}, nil
	}
	if ec.CWD == "" {
		ec.CWD = r.cwd
	}

	dispatched := pending
	// One payload per event: the shell hooks pipe it to their commands
	// and the dispatchers hand it to their handlers, so it is marshalled
	// here once rather than once per source.
	payload := BuildEventPayload(ec)
	if r.cfg != nil && len(r.cfg.Config().Hooks[ec.Event]) > 0 {
		runner := NewRunner(r.cfg.Config().Hooks[ec.Event], r.cwd, r.projectDir)
		dispatched = append(dispatched, runner.resultsWithPayload(ctx, ec, payload)...)
	}
	for _, d := range r.dispatchers {
		if !d.Has(ec.Event) {
			continue
		}
		dispatched = append(dispatched, d.Dispatch(ctx, ec, payload)...)
	}

	return finalizeAggregation(ec, dispatched)
}

// takePendingFailures drains the failures every attached dispatcher
// reports outside an event. Draining rather than copying keeps a broken
// extension one warning, not one per tool call.
func (r *Registry) takePendingFailures() []DispatchResult {
	var pending []DispatchResult
	for _, d := range r.dispatchers {
		reporter, ok := d.(FailureReporter)
		if !ok {
			continue
		}
		for _, failure := range reporter.TakeFailures() {
			pending = append(pending, DispatchResult{
				Name:   failure.Hook,
				Result: HookResult{Decision: DecisionNone, Failure: &failure},
			})
		}
	}
	return pending
}
