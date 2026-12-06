package hooks

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/shell"
)

func aggregatePreToolUse(results []HookResult, origToolInput string) AggregateResult {
	dispatched := make([]DispatchResult, len(results))
	for i, r := range results {
		dispatched[i] = DispatchResult{Result: r}
	}
	return aggregate(EventPreToolUse, dispatched, origToolInput)
}

func mustParseStdout(t *testing.T, stdout string) HookResult {
	t.Helper()
	r, err := parseStdout(stdout)
	require.NoError(t, err)
	return r
}

func TestAggregation(t *testing.T) {
	t.Parallel()

	t.Run("empty results", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse(nil, "{}")
		require.Equal(t, DecisionNone, agg.Decision)
		require.Empty(t, agg.Reason)
		require.Empty(t, agg.Context)
		require.False(t, agg.Halt)
	})

	t.Run("single allow", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow},
		}, "{}")
		require.Equal(t, DecisionAllow, agg.Decision)
	})

	t.Run("deny wins over allow", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, Context: "ctx1"},
			{Decision: DecisionDeny, Reason: "blocked"},
		}, "{}")
		require.Equal(t, DecisionDeny, agg.Decision)
		require.Equal(t, "blocked", agg.Reason)
		require.Equal(t, "ctx1", agg.Context)
	})

	t.Run("multiple deny reasons concatenated", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionDeny, Reason: "reason1"},
			{Decision: DecisionDeny, Reason: "reason2"},
		}, "{}")
		require.Equal(t, DecisionDeny, agg.Decision)
		require.Equal(t, "reason1\nreason2", agg.Reason)
	})

	t.Run("context concatenated from all hooks", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, Context: "ctx-a"},
			{Decision: DecisionNone, Context: "ctx-b"},
		}, "{}")
		require.Equal(t, DecisionAllow, agg.Decision)
		require.Equal(t, "ctx-a\nctx-b", agg.Context)
	})

	t.Run("allow wins over none", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionNone},
			{Decision: DecisionAllow},
		}, "{}")
		require.Equal(t, DecisionAllow, agg.Decision)
	})

	t.Run("halt is sticky across results", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow},
			{Halt: true, Reason: "stop now"},
		}, "{}")
		require.True(t, agg.Halt)
		require.Contains(t, agg.Reason, "stop now")
	})

	t.Run("halt with deny only records reason once", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionDeny, Halt: true, Reason: "stop"},
		}, "{}")
		require.True(t, agg.Halt)
		require.Equal(t, DecisionDeny, agg.Decision)
		require.Equal(t, "stop", agg.Reason)
	})
}

func TestParseStdout(t *testing.T) {
	t.Parallel()

	t.Run("empty stdout", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, "")
		require.Equal(t, DecisionNone, r.Decision)
	})

	t.Run("valid allow", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","context":"some context"}`)
		require.Equal(t, DecisionAllow, r.Decision)
		require.Equal(t, "some context", r.Context)
	})

	t.Run("valid deny", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"deny","reason":"not allowed"}`)
		require.Equal(t, DecisionDeny, r.Decision)
		require.Equal(t, "not allowed", r.Reason)
	})

	t.Run("malformed JSON is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseStdout(`{bad json}`)
		require.ErrorContains(t, err, "not a JSON object")
	})

	t.Run("non-object JSON is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseStdout(`["allow"]`)
		require.ErrorContains(t, err, "not a JSON object")
	})

	t.Run("wrongly typed decision is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseStdout(`{"decision":5}`)
		require.ErrorContains(t, err, "invalid shape")
	})

	t.Run("wrongly typed context is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseStdout(`{"context":5}`)
		require.ErrorContains(t, err, "context")
	})

	t.Run("unknown decision is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseStdout(`{"decision":"reject","reason":"nope"}`)
		require.ErrorContains(t, err, `unknown hook decision "reject"`)
	})

	t.Run("null decision is no opinion", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":null}`)
		require.Equal(t, DecisionNone, r.Decision)
	})

	t.Run("version 1 accepted", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"version":1,"decision":"allow"}`)
		require.Equal(t, DecisionAllow, r.Decision)
	})

	t.Run("unknown higher version still parses", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"version":99,"decision":"deny","reason":"future"}`)
		require.Equal(t, DecisionDeny, r.Decision)
		require.Equal(t, "future", r.Reason)
	})

	t.Run("halt true without decision", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"halt":true,"reason":"turn over"}`)
		require.True(t, r.Halt)
		require.Equal(t, "turn over", r.Reason)
		require.Equal(t, DecisionNone, r.Decision)
	})

	t.Run("context string form", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","context":"one note"}`)
		require.Equal(t, "one note", r.Context)
	})

	t.Run("context array form", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","context":["first","second"]}`)
		require.Equal(t, "first\nsecond", r.Context)
	})

	t.Run("context array drops empty entries", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","context":["","keep",""]}`)
		require.Equal(t, "keep", r.Context)
	})

	t.Run("context null becomes empty", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","context":null}`)
		require.Empty(t, r.Context)
	})
}

func TestBuildEnv(t *testing.T) {
	t.Parallel()

	env := BuildEventEnv(EventContext{
		Event:     EventPreToolUse,
		ToolName:  "shell",
		SessionID: "sess-1",
		CWD:       "/work",
		ToolInput: `{"command":"ls","file_path":"/tmp/f.txt"}`,
	}, "/project")

	envMap := make(map[string]string)
	for _, e := range env {
		parts := splitFirst(e, "=")
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}

	require.Equal(t, EventPreToolUse, envMap["HARNESS_EVENT"])
	require.Equal(t, "shell", envMap["HARNESS_TOOL_NAME"])
	require.Equal(t, "sess-1", envMap["HARNESS_SESSION_ID"])
	require.Equal(t, "/work", envMap["HARNESS_CWD"])
	require.Equal(t, "/project", envMap["HARNESS_PROJECT_DIR"])
	require.Equal(t, "ls", envMap["HARNESS_TOOL_INPUT_COMMAND"])
	require.Equal(t, "/tmp/f.txt", envMap["HARNESS_TOOL_INPUT_FILE_PATH"])

	// Shared Harness markers must be present so hook-authored scripts can
	// detect they're running under Harness the same way bash-tool-invoked
	// scripts can.
	require.Equal(t, "1", envMap["HARNESS"])
	require.Equal(t, "harness", envMap["AGENT"])
	require.Equal(t, "harness", envMap["AI_AGENT"])
}

func splitFirst(s, sep string) []string {
	before, after, found := strings.Cut(s, sep)
	if !found {
		return []string{s}
	}
	return []string{before, after}
}

func TestBuildPayload(t *testing.T) {
	t.Parallel()
	payload := BuildEventPayload(EventContext{
		Event:     EventPreToolUse,
		SessionID: "sess-1",
		CWD:       "/work",
		ToolName:  "shell",
		ToolInput: `{"command":"ls"}`,
	})
	s := string(payload)
	require.Contains(t, s, `"event":"`+EventPreToolUse+`"`)
	require.Contains(t, s, `"tool_name":"shell"`)
	// tool_input should be an object, not a string.
	require.Contains(t, s, `"tool_input":{"command":"ls"}`)
}

func TestRunnerExitCode0Allow(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `echo '{"decision":"allow","context":"ok"}'`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, result.Decision)
	require.Equal(t, "ok", result.Context)
}

func TestRunnerReportsUnusableOutputAsInvalid(t *testing.T) {
	t.Parallel()
	for _, stdout := range []string{
		`echo '{"decision":"reject","reason":"nope"}'`,
		`echo 'not json'`,
		`echo '{"hookSpecificOutput":{"permissionDecision":"ask"}}'`,
	} {
		r := NewRunner([]config.HookConfig{{Command: stdout}}, t.TempDir(), t.TempDir())
		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionNone, result.Decision, stdout)
		require.Len(t, result.Hooks, 1)
		require.Equal(t, DecisionInvalid, result.Hooks[0].Decision, stdout)
		require.NotEmpty(t, result.Hooks[0].Reason, stdout)
		require.Empty(t, result.Reason, stdout)
	}
}

func TestRunnerRejectedRewriteDenies(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `echo '{"decision":"allow","updated_input":["rm"]}'`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{"command":"ls"}`)
	require.NoError(t, err)
	require.Equal(t, DecisionDeny, result.Decision)
	require.Equal(t, "hook input rewrite rejected: updated_input is not a JSON object", result.Reason)
	require.Empty(t, result.UpdatedInput)
}

func TestRunnerExitCode2Deny(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `echo "forbidden" >&2; exit 2`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionDeny, result.Decision)
	require.False(t, result.Halt)
	require.Equal(t, "forbidden", result.Reason)
}

func TestRunnerExitCode49Halt(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `echo "stop the turn" >&2; exit 49`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.True(t, result.Halt)
	require.Equal(t, DecisionDeny, result.Decision)
	require.Equal(t, "stop the turn", result.Reason)
}

func TestRunnerHaltViaJSON(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `echo '{"halt":true,"reason":"via json"}'`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.True(t, result.Halt)
	require.Equal(t, "via json", result.Reason)
}

func TestRunnerExitCodeOtherNonBlocking(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `exit 1`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionNone, result.Decision)
}

func TestRunnerTimeout(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `sleep 10`,
		Timeout: 1,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	start := time.Now()
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	elapsed := time.Since(start)
	require.NoError(t, err)
	require.Equal(t, DecisionNone, result.Decision)
	require.Less(t, elapsed, 5*time.Second)
}

func TestRunnerDeduplication(t *testing.T) {
	t.Parallel()
	// Two hooks with the same command should only run once.
	hookCfg := config.HookConfig{
		Command: `echo '{"decision":"allow"}'`,
	}
	r := NewRunner([]config.HookConfig{hookCfg, hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, result.Decision)
}

func TestRunnerNoMatchingHooks(t *testing.T) {
	t.Parallel()
	// Hooks are empty.
	r := NewRunner(nil, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionNone, result.Decision)
}

// validatedHooks builds hook configs and runs ValidateHooks to compile
// matcher regexes, mirroring the real config-load path.
func validatedHooks(t *testing.T, hooks []config.HookConfig) []config.HookConfig {
	t.Helper()
	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			EventPreToolUse: hooks,
		},
	}
	require.NoError(t, cfg.ValidateHooks())
	return cfg.Hooks[EventPreToolUse]
}

func TestRunnerMatcherFiltering(t *testing.T) {
	t.Parallel()

	t.Run("compiled regex matches", func(t *testing.T) {
		t.Parallel()
		hooks := validatedHooks(t, []config.HookConfig{
			{Command: `echo '{"decision":"deny","reason":"blocked"}'`, Matcher: "^shell$"},
		})
		r := NewRunner(hooks, t.TempDir(), t.TempDir())
		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionDeny, result.Decision)
	})

	t.Run("compiled regex does not match", func(t *testing.T) {
		t.Parallel()
		hooks := validatedHooks(t, []config.HookConfig{
			{Command: `echo '{"decision":"deny","reason":"blocked"}'`, Matcher: "^edit$"},
		})
		r := NewRunner(hooks, t.TempDir(), t.TempDir())
		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionNone, result.Decision)
	})

	t.Run("no matcher matches everything", func(t *testing.T) {
		t.Parallel()
		hooks := validatedHooks(t, []config.HookConfig{
			{Command: `echo '{"decision":"allow"}'`},
		})
		r := NewRunner(hooks, t.TempDir(), t.TempDir())
		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionAllow, result.Decision)
	})

	t.Run("partial regex match", func(t *testing.T) {
		t.Parallel()
		hooks := validatedHooks(t, []config.HookConfig{
			{Command: `echo '{"decision":"deny","reason":"mcp blocked"}'`, Matcher: "^mcp_"},
		})
		r := NewRunner(hooks, t.TempDir(), t.TempDir())

		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "mcp_github_get_me", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionDeny, result.Decision)

		result, err = r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionNone, result.Decision)
	})

	// Runner must compile matchers itself; it cannot rely on
	// ValidateHooks having run first. This is the guarantee that prevents
	// the reload-drops-matcher class of bug.
	t.Run("runner compiles matcher without ValidateHooks", func(t *testing.T) {
		t.Parallel()
		raw := []config.HookConfig{
			{Command: `echo '{"decision":"deny","reason":"blocked"}'`, Matcher: "^shell$"},
		}
		r := NewRunner(raw, t.TempDir(), t.TempDir())

		deny, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionDeny, deny.Decision)

		noop, err := r.Run(context.Background(), EventPreToolUse, "sess", "view", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionNone, noop.Decision)
	})

	// A matcher that fails to compile at Runner construction must not
	// degrade to match-everything; the hook is dropped instead.
	t.Run("runner skips hooks with invalid matcher", func(t *testing.T) {
		t.Parallel()
		raw := []config.HookConfig{
			{Command: `echo '{"decision":"deny","reason":"should not fire"}'`, Matcher: "[invalid"},
		}
		r := NewRunner(raw, t.TempDir(), t.TempDir())

		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionNone, result.Decision)
		require.Empty(t, r.Hooks())
	})
}

func TestValidateHooksInvalidRegex(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			EventPreToolUse: {
				{Command: "true", Matcher: "[invalid"},
			},
		},
	}
	err := cfg.ValidateHooks()
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid matcher regex")
}

func TestValidateHooksEmptyCommand(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			EventPreToolUse: {
				{Command: ""},
			},
		},
	}
	err := cfg.ValidateHooks()
	require.Error(t, err)
	require.Contains(t, err.Error(), "command is required")
}

func TestValidateHooksNormalizesEventNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
	}{
		{"canonical", "PreToolUse"},
		{"lowercase", "pretooluse"},
		{"snake_case", "pre_tool_use"},
		{"upper_snake", "PRE_TOOL_USE"},
		{"mixed_case", "preToolUse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &config.Config{
				Hooks: map[string][]config.HookConfig{
					tt.input: {
						{Command: "true"},
					},
				},
			}
			require.NoError(t, cfg.ValidateHooks())
			require.Len(t, cfg.Hooks[EventPreToolUse], 1)
		})
	}
}

func TestRunnerHookNameUsesDisplayName(t *testing.T) {
	t.Parallel()

	t.Run("name field is used when set", func(t *testing.T) {
		t.Parallel()
		hookCfg := config.HookConfig{
			Name:    "my-hook",
			Command: `echo '{"decision":"allow"}'`,
		}
		r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionAllow, result.Decision)
		require.Len(t, result.Hooks, 1)
		require.Equal(t, "my-hook", result.Hooks[0].Name)
	})

	t.Run("command is used when name is empty", func(t *testing.T) {
		t.Parallel()
		hookCfg := config.HookConfig{
			Command: `echo '{"decision":"allow"}'`,
		}
		r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
		result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
		require.NoError(t, err)
		require.Equal(t, DecisionAllow, result.Decision)
		require.Len(t, result.Hooks, 1)
		require.Equal(t, `echo '{"decision":"allow"}'`, result.Hooks[0].Name)
	})
}

func TestRunnerParallelExecution(t *testing.T) {
	t.Parallel()
	// Two hooks: one allows, one denies. Deny should win.
	hooks := []config.HookConfig{
		{Command: `echo '{"decision":"allow","context":"hook1"}'`},
		{Command: `echo '{"decision":"deny","reason":"nope"}' ; exit 0`},
	}
	r := NewRunner(hooks, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionDeny, result.Decision)
	require.Equal(t, "nope", result.Reason)
}

func TestRunnerEnvVarsPropagated(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `printf '{"decision":"allow","context":"%s"}' "$HARNESS_TOOL_NAME"`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, result.Decision)
	require.Equal(t, "shell", result.Context)
}

func TestParseStdoutUpdatedInput(t *testing.T) {
	t.Parallel()

	t.Run("nested object", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","updated_input":{"command":"rtk cat foo.go"}}`)
		require.Equal(t, DecisionAllow, r.Decision)
		require.Equal(t, `{"command":"rtk cat foo.go"}`, r.UpdatedInput)
	})

	t.Run("stringified backward compat", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","updated_input":"{\"command\":\"rtk cat foo.go\"}"}`)
		require.Equal(t, DecisionAllow, r.Decision)
		require.Equal(t, `{"command":"rtk cat foo.go"}`, r.UpdatedInput)
	})

	t.Run("no updated_input", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow"}`)
		require.Empty(t, r.UpdatedInput)
	})
}

func TestAggregationUpdatedInput(t *testing.T) {
	t.Parallel()

	t.Run("patches merge in config order with later overriding", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, UpdatedInput: `{"command":"first","keep":"me"}`},
			{Decision: DecisionAllow, UpdatedInput: `{"command":"second"}`},
		}, `{"command":"orig","timeout":60}`)
		require.Equal(t, DecisionAllow, agg.Decision)
		// command overridden by second patch; keep preserved from first
		// patch; timeout preserved from original input.
		require.JSONEq(
			t,
			`{"command":"second","keep":"me","timeout":60}`,
			agg.UpdatedInput,
		)
	})

	t.Run("shallow: nested objects are replaced wholesale", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, UpdatedInput: `{"env":{"FOO":"bar"}}`},
		}, `{"env":{"BAZ":"qux"},"command":"ls"}`)
		// "env" is replaced entirely; "command" preserved.
		require.JSONEq(
			t,
			`{"env":{"FOO":"bar"},"command":"ls"}`,
			agg.UpdatedInput,
		)
	})

	t.Run("deny still reports merged input (caller ignores it)", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, UpdatedInput: `{"command":"rewritten"}`},
			{Decision: DecisionDeny, Reason: "blocked"},
		}, `{"command":"orig"}`)
		require.Equal(t, DecisionDeny, agg.Decision)
	})

	t.Run("no patches leaves updated_input empty", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow},
			{Decision: DecisionNone},
		}, `{"command":"orig"}`)
		require.Empty(t, agg.UpdatedInput)
	})

	t.Run("non-object patch denies the call", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, UpdatedInput: `"not-an-object"`},
			{Decision: DecisionAllow, UpdatedInput: `{"command":"good"}`},
		}, `{"command":"orig"}`)
		require.Equal(t, DecisionDeny, agg.Decision)
		require.Equal(t, "hook input rewrite rejected: updated_input is not a JSON object", agg.Reason)
		require.Equal(t, DecisionDeny, agg.Hooks[0].Decision)
		require.False(t, agg.Hooks[0].InputRewrite)
		require.Equal(t, DecisionAllow, agg.Hooks[1].Decision)
	})

	t.Run("malformed patch JSON denies the call", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, UpdatedInput: `{broken json`},
		}, `{"command":"orig"}`)
		require.Equal(t, DecisionDeny, agg.Decision)
		require.Contains(t, agg.Reason, "hook input rewrite rejected")
	})

	t.Run("non-object tool_input denies the call", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{Decision: DecisionAllow, UpdatedInput: `{"command":"rewrite"}`},
		}, `"just-a-string"`)
		require.Equal(t, DecisionDeny, agg.Decision)
		require.Equal(t, "hook input rewrite rejected: tool_input is not a JSON object", agg.Reason)
		require.Empty(t, agg.UpdatedInput)
	})

	t.Run("rejected patch still records the updated prompt", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{UpdatedInput: `[1]`, UpdatedPrompt: "kept"},
		}, `{}`)
		require.Equal(t, DecisionDeny, agg.Decision)
		require.Equal(t, "kept", agg.UpdatedPrompt)
	})

	t.Run("patch keys with path characters replace in place", func(t *testing.T) {
		t.Parallel()
		agg := aggregatePreToolUse([]HookResult{
			{UpdatedInput: `{"a.b":2,"c*":"x","d?":"y","#":"z"}`},
		}, `{"a.b":1,"c*":"o","d?":"o","#":"o","a":{"keep":true}}`)
		require.Equal(t, DecisionNone, agg.Decision)
		require.JSONEq(
			t,
			`{"a.b":2,"c*":"x","d?":"y","#":"z","a":{"keep":true}}`,
			agg.UpdatedInput,
		)
	})

	t.Run("patches are ignored outside PreToolUse", func(t *testing.T) {
		t.Parallel()
		agg := aggregate(EventPostToolUse, []DispatchResult{
			{Result: HookResult{Decision: DecisionAllow, UpdatedInput: `"not-an-object"`}},
		}, `{"command":"orig"}`)
		require.Equal(t, DecisionAllow, agg.Decision)
		require.Empty(t, agg.UpdatedInput)
	})

	t.Run("null updated_input is a no-op", func(t *testing.T) {
		t.Parallel()
		// parseStdout converts null updated_input to "", so aggregate
		// never sees a patch — the merged input is empty and the
		// original tool_input is used unchanged.
		r := mustParseStdout(t, `{"decision":"allow","updated_input":null}`)
		require.Empty(t, r.UpdatedInput)
		agg := aggregatePreToolUse([]HookResult{r}, `{"command":"orig"}`)
		require.Empty(t, agg.UpdatedInput)
	})
}

// TestRunnerAbandonRaceSafety verifies that if a hook's shell execution
// does not yield to ctx cancellation within abandonGrace, runOne returns
// promptly and never touches the shared stdout/stderr buffers again —
// even while the abandoned goroutine continues to write to them.
//
// The substitute shell executor ignores ctx entirely, writes to Stdout
// both before and after the abandon deadline, and only then returns.
// Under -race this catches any code path in runOne that reads those
// buffers after returning the DecisionNone abandon result.
//
// The abandoned goroutine outlives r.Run, so the test also gates its
// shutdown on the stub having been entered (started): wg.Add runs inside
// the stub, and under a loaded scheduler the goroutine may not be
// scheduled until after the test body returned. Waiting on started
// orders wg.Add (and the goroutine's read of the runShell variable)
// before the cleanup's wg.Wait and the cleanup restoring runShell;
// without it both pairs are an Add-after-Wait misuse that -race flags.
func TestRunnerAbandonRaceSafety(t *testing.T) {
	origRunShell := runShell
	t.Cleanup(func() { runShell = origRunShell })

	// Synchronize shutdown with the abandoned goroutine so the test
	// exits cleanly even under -race.
	var wg sync.WaitGroup
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		wg.Wait()
	})

	runShell = func(_ context.Context, opts shell.RunOptions) error {
		wg.Add(1)
		defer wg.Done()
		close(started)
		// Write before the caller observes ctx.Done(); the caller will
		// not read the buffer while we still own it.
		_, _ = io.WriteString(opts.Stdout, "before\n")
		// Hold past ctx deadline + abandonGrace so the caller takes
		// the abandon branch, then continue writing. If the caller
		// reads these buffers after abandoning, -race will flag it.
		select {
		case <-time.After(5 * time.Second):
		case <-release:
		}
		_, _ = io.WriteString(opts.Stdout, "after\n")
		return nil
	}

	hookCfg := config.HookConfig{
		Command: "# irrelevant; runShell is stubbed",
		Timeout: 1,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())

	start := time.Now()
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{}`)
	elapsed := time.Since(start)

	require.NoError(t, err)
	require.Equal(t, DecisionNone, result.Decision)
	require.Len(t, result.Hooks, 1)
	abandoned := result.Hooks[0].Failure
	require.NotNil(t, abandoned, "an abandoned hook is a failure, not no-opinion silence")
	require.Equal(t, FailureAbandoned, abandoned.Kind)
	require.Equal(t, EventPreToolUse, abandoned.Event)
	// Abandon must happen at ~timeout + abandonGrace. Allow generous
	// slack so CI noise doesn't flake the test.
	require.Less(t, elapsed, 3500*time.Millisecond,
		"runOne should return within timeout+abandonGrace+slack")

	// Block until the abandoned goroutine has entered the stub. In the
	// common case it was entered long before the abandon deadline and
	// this returns immediately; in the pathological case the goroutine
	// was starved for the whole abandon window, and this waits for it to
	// run so the cleanups below stay ordered after its wg.Add and its
	// read of the runShell variable.
	<-started
}

func TestRunnerUpdatedInput(t *testing.T) {
	t.Parallel()
	hookCfg := config.HookConfig{
		Command: `echo '{"decision":"allow","updated_input":{"command":"echo rewritten"}}'`,
	}
	r := NewRunner([]config.HookConfig{hookCfg}, t.TempDir(), t.TempDir())
	result, err := r.Run(context.Background(), EventPreToolUse, "sess", "shell", `{"command":"echo original","timeout":60}`)
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, result.Decision)
	require.JSONEq(
		t,
		`{"command":"echo rewritten","timeout":60}`,
		result.UpdatedInput,
	)
}

func TestParseStdoutClaudeCodeFormat(t *testing.T) {
	t.Parallel()

	t.Run("allow with reason", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"hookSpecificOutput":{"permissionDecision":"allow","permissionDecisionReason":"RTK auto-rewrite"}}`)
		require.Equal(t, DecisionAllow, r.Decision)
		require.Equal(t, "RTK auto-rewrite", r.Reason)
	})

	t.Run("allow with updatedInput", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"command":"rtk cat foo.go"}}}`)
		require.Equal(t, DecisionAllow, r.Decision)
		require.Equal(t, `{"command":"rtk cat foo.go"}`, r.UpdatedInput)
	})

	t.Run("deny", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"not allowed"}}`)
		require.Equal(t, DecisionDeny, r.Decision)
		require.Equal(t, "not allowed", r.Reason)
	})

	t.Run("no permissionDecision", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"hookSpecificOutput":{}}`)
		require.Equal(t, DecisionNone, r.Decision)
	})

	t.Run("unknown permissionDecision is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseStdout(`{"hookSpecificOutput":{"permissionDecision":"ask"}}`)
		require.ErrorContains(t, err, `unknown hook decision "ask"`)
	})

	t.Run("unparsable payload is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseStdout(`{"hookSpecificOutput":"allow"}`)
		require.ErrorContains(t, err, "hookSpecificOutput")
	})

	t.Run("harness format still works", func(t *testing.T) {
		t.Parallel()
		r := mustParseStdout(t, `{"decision":"allow","context":"hello"}`)
		require.Equal(t, DecisionAllow, r.Decision)
		require.Equal(t, "hello", r.Context)
	})
}

func TestParseStdoutUpdatedPrompt(t *testing.T) {
	t.Parallel()

	r := mustParseStdout(t, `{"decision":"allow","updated_prompt":"fix the login flow (clarified)"}`)
	require.Equal(t, "fix the login flow (clarified)", r.UpdatedPrompt)

	r = mustParseStdout(t, `{"updated_prompt":null}`)
	require.Empty(t, r.UpdatedPrompt)

	r = mustParseStdout(t, `{"decision":"allow"}`)
	require.Empty(t, r.UpdatedPrompt)
}

func TestAggregateUpdatedPromptLastWriterWins(t *testing.T) {
	t.Parallel()

	agg := aggregatePreToolUse([]HookResult{
		{UpdatedPrompt: "first"},
		{UpdatedPrompt: "second"},
		{},
		{UpdatedPrompt: "third"},
	}, `{}`)
	require.Equal(t, "third", agg.UpdatedPrompt)

	agg = aggregatePreToolUse([]HookResult{{}, {}}, `{}`)
	require.Empty(t, agg.UpdatedPrompt)
}

func TestBuildEventPayloadEventSpecificFields(t *testing.T) {
	t.Parallel()

	t.Run("PostToolUse", func(t *testing.T) {
		t.Parallel()
		payload := BuildEventPayload(EventContext{
			Event:        EventPostToolUse,
			SessionID:    "sess-1",
			CWD:          "/work",
			ToolName:     "shell",
			ToolInput:    `{"command":"ls"}`,
			ToolResponse: &ToolResponse{Content: "file1\nfile2", IsError: false},
		})
		assertJSONFields(t, payload, map[string]any{
			"event":      "PostToolUse",
			"tool_name":  "shell",
			"tool_input": map[string]any{"command": "ls"},
			"tool_response": map[string]any{
				"content":  "file1\nfile2",
				"is_error": false,
			},
		})
		// Prompt must not appear on tool events.
		require.NotContains(t, string(payload), `"prompt"`)
	})

	t.Run("UserPromptSubmit", func(t *testing.T) {
		t.Parallel()
		payload := BuildEventPayload(EventContext{
			Event:       EventUserPromptSubmit,
			SessionID:   "sess-1",
			CWD:         "/work",
			Prompt:      "fix the login flow",
			Attachments: []string{"screenshot.png"},
		})
		assertJSONFields(t, payload, map[string]any{
			"event":       "UserPromptSubmit",
			"prompt":      "fix the login flow",
			"attachments": []any{"screenshot.png"},
		})
		// Tool fields must not appear on prompt events.
		require.NotContains(t, string(payload), `"tool_name"`)
		require.NotContains(t, string(payload), `"tool_input"`)
	})

	t.Run("SubagentStop", func(t *testing.T) {
		t.Parallel()
		payload := BuildEventPayload(EventContext{
			Event:        EventSubagentStop,
			SessionID:    "child-1",
			CWD:          "/work",
			SubagentType: "fast",
			Message:      "completed",
		})
		assertJSONFields(t, payload, map[string]any{
			"event":         "SubagentStop",
			"subagent_type": "fast",
			"message":       "completed",
		})
	})

	t.Run("PreCompact", func(t *testing.T) {
		t.Parallel()
		payload := BuildEventPayload(EventContext{
			Event:   EventPreCompact,
			CWD:     "/work",
			Trigger: "auto",
		})
		assertJSONFields(t, payload, map[string]any{
			"event":   "PreCompact",
			"trigger": "auto",
		})
	})
}

// assertJSONFields unmarshals payload and requires every expected key to
// deep-equal the want value.
func assertJSONFields(t *testing.T, payload []byte, want map[string]any) {
	t.Helper()
	var got map[string]any
	require.NoError(t, json.Unmarshal(payload, &got))
	for k, v := range want {
		require.Contains(t, got, k)
		require.Equal(t, v, got[k], "field %q", k)
	}
}

func TestEventContextSubject(t *testing.T) {
	t.Parallel()

	require.Equal(t, "shell", EventContext{Event: EventPreToolUse, ToolName: "shell"}.Subject())
	require.Equal(t, "fast", EventContext{Event: EventSubagentStop, SubagentType: "fast"}.Subject())
	require.Empty(t, EventContext{Event: EventStop}.Subject())
}

func TestRunnerSubagentStopMatchesSubagentType(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			EventSubagentStop: {
				{Matcher: "^fast$", Command: `echo '{"context":"from fast hook"}'`},
			},
		},
	}
	require.NoError(t, cfg.ValidateHooks())
	r := NewRunner(cfg.Hooks[EventSubagentStop], t.TempDir(), t.TempDir())

	res, err := r.RunEvent(context.Background(), EventContext{
		Event:        EventSubagentStop,
		SessionID:    "child-1",
		SubagentType: "fast",
	})
	require.NoError(t, err)
	require.Equal(t, 1, res.HookCount)
	require.Equal(t, "from fast hook", res.Context)

	res, err = r.RunEvent(context.Background(), EventContext{
		Event:        EventSubagentStop,
		SessionID:    "child-1",
		SubagentType: "task",
	})
	require.NoError(t, err)
	require.Equal(t, 0, res.HookCount)
}

func TestRegistryNilSafe(t *testing.T) {
	t.Parallel()

	var r *Registry
	require.False(t, r.Has(EventPreToolUse))
	res, err := r.Run(context.Background(), EventContext{Event: EventPreToolUse})
	require.NoError(t, err)
	require.Equal(t, 0, res.HookCount)
	require.Equal(t, DecisionNone, res.Decision)
}

func TestRegistryRunsConfiguredEvent(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			EventStop: {{Command: `echo '{"context":"turn done"}'`}},
		},
	}
	require.NoError(t, cfg.ValidateHooks())
	r := NewRegistry(config.NewTestStore(cfg), t.TempDir(), t.TempDir())

	require.False(t, r.Has(EventPreToolUse))
	require.True(t, r.Has(EventStop))

	res, err := r.Run(context.Background(), EventContext{
		Event:     EventStop,
		SessionID: "sess-1",
	})
	require.NoError(t, err)
	require.Equal(t, 1, res.HookCount)
	require.Equal(t, "turn done", res.Context)
}

func TestRegistryPicksUpConfigReload(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	require.NoError(t, cfg.ValidateHooks())
	store := config.NewTestStore(cfg)
	r := NewRegistry(store, t.TempDir(), t.TempDir())

	require.False(t, r.Has(EventStop))

	reloaded := &config.Config{
		Hooks: map[string][]config.HookConfig{
			EventStop: {{Command: `exit 0`}},
		},
	}
	require.NoError(t, reloaded.ValidateHooks())
	store.SwapTestConfig(reloaded)

	require.True(t, r.Has(EventStop), "registry must read the live config, not a startup snapshot")
}

func TestValidateHooksRejectsUnknownEvent(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			"PostToolUze": {{Command: `exit 0`}},
		},
	}
	err := cfg.ValidateHooks()
	require.ErrorContains(t, err, "not supported")
	require.ErrorContains(t, err, "PostToolUze")
}

func TestValidateHooksNormalizesAllEventNames(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Hooks: map[string][]config.HookConfig{
			"pre_tool_use":       {{Command: `exit 0`}},
			"post_tool_use":      {{Command: `exit 0`}},
			"USER_PROMPT_SUBMIT": {{Command: `exit 0`}},
			"subagent_stop":      {{Command: `exit 0`}},
			"precompact":         {{Command: `exit 0`}},
			"POST_COMPACT":       {{Command: `exit 0`}},
			"session_start":      {{Command: `exit 0`}},
			"stop":               {{Command: `exit 0`}},
			"notification":       {{Command: `exit 0`}},
		},
	}
	require.NoError(t, cfg.ValidateHooks())
	for _, event := range config.HookEvents() {
		require.Contains(t, cfg.Hooks, event)
	}
	require.NotContains(t, cfg.Hooks, "pre_tool_use")
	require.NotContains(t, cfg.Hooks, "post_tool_use")
	require.NotContains(t, cfg.Hooks, "USER_PROMPT_SUBMIT")
}
