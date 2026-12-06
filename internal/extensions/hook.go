package extensions

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/stubbedev/harness/internal/hooks"
	lua "github.com/yuin/gopher-lua"
)

// Has reports whether any loaded extension handles the event. It is half
// of hooks.Dispatcher: a registry asks before building a payload.
func (h *Host) Has(event string) bool {
	if h == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, in := range h.instances {
		if len(in.hooks[event]) > 0 {
			return true
		}
	}
	return false
}

// Dispatch runs every handler registered for the event and returns one
// result per handler, in load order. Handlers run sequentially rather
// than in parallel: each VM is single-threaded anyway, and sequential
// execution makes the order of their decisions predictable.
//
// A context already inside the extension system dispatches nothing. A
// handler reached from a host function of the same extension would
// re-enter a VM that is mid-call and deadlock.
func (h *Host) Dispatch(ctx context.Context, ec hooks.EventContext, payload []byte) []hooks.DispatchResult {
	if h == nil || guarded(ctx) {
		return nil
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	subject := ec.Subject()

	var results []hooks.DispatchResult
	for _, in := range h.instances {
		for _, handler := range in.hooks[ec.Event] {
			if handler.matcher != nil && !handler.matcher.MatchString(subject) {
				continue
			}
			results = append(results, hooks.DispatchResult{
				Name:    in.ext.Name + ":" + ec.Event,
				Matcher: handlerMatcher(handler),
				Result:  in.runHook(ctx, handler, payload),
			})
		}
	}
	return results
}

func handlerMatcher(handler *hookHandler) string {
	if handler.matcher == nil {
		return ""
	}
	return handler.matcher.String()
}

// runHook calls one handler with the event payload and reads its verdict.
func (in *instance) runHook(ctx context.Context, handler *hookHandler, payload []byte) hooks.HookResult {
	event, err := jsonToLua(in.L, payload)
	if err != nil {
		slog.Warn("Failed to build hook payload for extension", "extension", in.ext.Name, "error", err)
		return handlerFailure(err)
	}

	value, err := in.call(withDispatchGuard(ctx), handler.fn, event)
	if err != nil {
		slog.Warn(
			"Extension hook handler failed",
			"extension", in.ext.Name,
			"event", handler.event,
			"error", err,
		)
		return handlerFailure(err)
	}
	result, err := hookResult(value)
	if err != nil {
		slog.Warn(
			"Extension hook handler returned an unusable verdict",
			"extension", in.ext.Name,
			"event", handler.event,
			"error", err,
		)
		return hooks.InvalidResult(err)
	}
	return result
}

// handlerFailure is a handler that raised: it has no opinion, but the
// user has to know the policy did not actually run.
func handlerFailure(err error) hooks.HookResult {
	return hooks.HookResult{
		Decision: hooks.DecisionNone,
		Failure:  &hooks.Failure{Kind: hooks.FailureHandler, Reason: err.Error()},
	}
}

// hookResult renders a handler's return value as a hook decision. A
// handler that returns nothing expresses no opinion; a string is added
// to the model's context; a table is the full verdict.
func hookResult(value lua.LValue) (hooks.HookResult, error) {
	switch typed := value.(type) {
	case *lua.LNilType:
		return hooks.HookResult{Decision: hooks.DecisionNone}, nil
	case lua.LString:
		return hooks.HookResult{Decision: hooks.DecisionNone, Context: string(typed)}, nil
	case *lua.LTable:
		decision, err := hooks.ParseDecision(tableString(typed, "decision", ""))
		if err != nil {
			return hooks.HookResult{}, err
		}
		result := hooks.HookResult{
			Decision:      decision,
			Halt:          tableBool(typed, "halt"),
			Reason:        tableString(typed, "reason", ""),
			Context:       tableString(typed, "context", ""),
			UpdatedPrompt: tableString(typed, "updated_prompt", ""),
		}
		if patch, ok := typed.RawGetString("updated_input").(*lua.LTable); ok {
			data, err := marshalLuaValue(patch)
			if err != nil {
				return hooks.HookResult{}, fmt.Errorf("hook updated_input: %w", err)
			}
			result.UpdatedInput = string(data)
		}
		return result, nil
	default:
		return hooks.HookResult{}, fmt.Errorf("hook handler returned unsupported %s", value.Type())
	}
}
