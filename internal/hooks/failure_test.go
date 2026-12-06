package hooks

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
)

// A non-zero exit that is not a decision leaves the call alone, but the
// policy did not run, so the failure has to travel with the result.
func TestRunnerNonDecisionExitReportsFailure(t *testing.T) {
	t.Parallel()

	r := NewRunner([]config.HookConfig{{
		Name:    "guard",
		Command: `echo "boom" >&2; exit 3`,
	}}, t.TempDir(), t.TempDir())

	agg, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionNone, agg.Decision)
	require.Len(t, agg.Hooks, 1)

	failure := agg.Hooks[0].Failure
	require.NotNil(t, failure, "a failing hook must be reported, not dropped")
	require.Equal(t, FailureExit, failure.Kind)
	require.Equal(t, "guard", failure.Hook)
	require.Equal(t, EventPreToolUse, failure.Event)
	require.Contains(t, failure.Reason, "exit 3")
	require.Contains(t, failure.Reason, "boom")
}

func TestRunnerTimeoutReportsFailure(t *testing.T) {
	t.Parallel()

	r := NewRunner([]config.HookConfig{{
		Name:    "slow",
		Command: `sleep 10`,
		Timeout: 1,
	}}, t.TempDir(), t.TempDir())

	agg, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionNone, agg.Decision)
	require.Len(t, agg.Hooks, 1)

	failure := agg.Hooks[0].Failure
	require.NotNil(t, failure)
	require.Equal(t, FailureTimeout, failure.Kind)
	require.Contains(t, failure.Reason, "timed out")
}

// The aggregation value names the count and the first reason, so a
// renderer never has to read the failures' prose to describe a turn.
func TestHookMetadataAggregatesFailures(t *testing.T) {
	t.Parallel()

	meta := HookMetadata{Hooks: []HookInfo{
		{Name: "first", Decision: DecisionNone, Failure: &Failure{
			Hook: "first", Kind: FailureTimeout, Reason: "timed out after 30s",
		}},
		{Name: "second", Decision: DecisionAllow},
		{Name: "third", Decision: DecisionNone, Failure: &Failure{
			Hook: "third", Kind: FailureExit, Reason: "exit 1",
		}},
	}}

	failures := meta.Failures()
	require.Equal(t, 2, failures.Len())
	first, ok := failures.First()
	require.True(t, ok)
	require.Equal(t, FailureTimeout, first.Kind)
	require.Equal(t, "timed out after 30s", first.Reason)
	require.Len(t, failures.All(), 2)
}

// Only a PreToolUse deny stops a call; a PostToolUse one is feedback on
// a call that already ran.
func TestHookMetadataBlockedIsAPreToolUseDenial(t *testing.T) {
	t.Parallel()

	post := HookMetadata{Hooks: []HookInfo{
		{Name: "after", Event: EventPostToolUse, Decision: DecisionDeny, Reason: "lint failed"},
	}}
	_, blocked := post.Blocked()
	require.False(t, blocked)

	pre := HookMetadata{Hooks: []HookInfo{
		{Name: "before", Event: EventPreToolUse, Decision: DecisionDeny, Reason: "no rm"},
	}}
	denial, blocked := pre.Blocked()
	require.True(t, blocked)
	require.Equal(t, "no rm", denial.Reason)
}

// The metadata blob decodes back into typed decisions and failures, so
// the UI compares values rather than names.
func TestHookMetadataRoundTripsTypedOutcomes(t *testing.T) {
	t.Parallel()

	original := HookMetadata{
		HookCount: 2,
		Decision:  DecisionDeny.String(),
		Hooks: []HookInfo{
			{Name: "guard", Event: EventPreToolUse, Decision: DecisionDeny, Reason: "no rm"},
			{Name: "fmt", Event: EventPreToolUse, Decision: DecisionNone, Failure: &Failure{
				Kind: FailureTimeout, Reason: "timed out after 30s",
			}},
		},
	}
	data, err := json.Marshal(original)
	require.NoError(t, err)
	require.Contains(t, string(data), `"decision":"deny"`)

	var decoded HookMetadata
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, DecisionDeny, decoded.Hooks[0].Decision)
	require.Equal(t, EventPreToolUse, decoded.Hooks[0].Event)

	denial, blocked := decoded.Blocked()
	require.True(t, blocked)
	require.Equal(t, DecisionDeny, denial.Decision)

	failures := decoded.Failures()
	require.Equal(t, 1, failures.Len())
	first, _ := failures.First()
	require.Equal(t, FailureTimeout, first.Kind)
}

// reportingDispatcher is a dispatcher with failures that belong to no
// event, like an extension that never loaded.
type reportingDispatcher struct {
	stubDispatcher
	failures []Failure
}

func (d *reportingDispatcher) TakeFailures() []Failure {
	failures := d.failures
	d.failures = nil
	return failures
}

// A failure outside an event rides along with the next one, once.
func TestRegistryCarriesDispatcherFailuresOnce(t *testing.T) {
	t.Parallel()

	dispatcher := &reportingDispatcher{
		stubDispatcher{event: EventPreToolUse, name: "guard"},
		[]Failure{{
			Hook:   "broken",
			Kind:   FailureLoad,
			Reason: "init.lua: syntax error",
		}},
	}
	cfg := &config.Config{}
	require.NoError(t, cfg.ValidateHooks())
	r := NewRegistry(config.NewTestStore(cfg), t.TempDir(), t.TempDir(), dispatcher)

	agg, err := r.Run(context.Background(), EventContext{Event: EventPreToolUse})
	require.NoError(t, err)
	require.Len(t, agg.Hooks, 2)
	failures := HookMetadata{Hooks: agg.Hooks}.Failures()
	require.Equal(t, 1, failures.Len())
	first, ok := failures.First()
	require.True(t, ok)
	require.Equal(t, FailureLoad, first.Kind)
	require.Equal(t, "broken", first.Hook)
	require.Equal(t, EventPreToolUse, first.Event)

	// Reported once: the next event has nothing left to say about it.
	agg, err = r.Run(context.Background(), EventContext{Event: EventPreToolUse})
	require.NoError(t, err)
	require.Equal(t, 0, HookMetadata{Hooks: agg.Hooks}.Failures().Len())
}

// A load failure reaches the transcript even when no hook handles the
// event, because the registry must not drop it on the early return.
func TestRegistryReportsFailuresWithoutHandlers(t *testing.T) {
	t.Parallel()

	dispatcher := &reportingDispatcher{
		stubDispatcher{event: EventStop, name: "guard"},
		[]Failure{{Hook: "broken", Kind: FailureLoad, Reason: "bad init.lua"}},
	}
	cfg := &config.Config{}
	require.NoError(t, cfg.ValidateHooks())
	r := NewRegistry(config.NewTestStore(cfg), t.TempDir(), t.TempDir(), dispatcher)

	agg, err := r.Run(context.Background(), EventContext{Event: EventPreToolUse})
	require.NoError(t, err)
	require.Equal(t, DecisionNone, agg.Decision)
	require.Len(t, agg.Hooks, 1)
	require.Equal(t, FailureLoad, agg.Hooks[0].Failure.Kind)
}
