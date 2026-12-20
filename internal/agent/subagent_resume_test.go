package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/subagents"
)

// resumeEnv is a coordinator with a parent session and one child session, the
// state a dispatch that died leaves behind.
type resumeEnv struct {
	fakeEnv
	coord  *coordinator
	parent session.Session
	child  session.Session
	// call is the parent's dispatch message, whose ID and tool call ID
	// name the child session.
	call message.Message
}

func newResumeEnv(t *testing.T) resumeEnv {
	t.Helper()
	env := testEnv(t)
	coord := newTestCoordinator(t, env, "test-provider", config.ProviderConfig{ID: "test-provider"})
	coord.runtime = subagents.NewRuntime()
	parent, err := env.sessions.Create(t.Context(), "Parent")
	require.NoError(t, err)
	// A dispatch's child session ID is derived from the message and call
	// that made it, so the dispatching message comes first.
	call, err := env.messages.Create(t.Context(), parent.ID, message.CreateMessageParams{
		Role: message.Assistant,
		Parts: []message.ContentPart{message.ToolCall{
			ID:       "call-1",
			Name:     AgentToolName,
			Input:    `{"prompt":"do the thing","subagent_type":"fast"}`,
			Finished: true,
		}},
	})
	require.NoError(t, err)
	child, err := env.sessions.CreateTaskSession(t.Context(),
		session.AgentToolSessionID(call.ID, "call-1"), parent.ID, "Child")
	require.NoError(t, err)
	return resumeEnv{fakeEnv: env, coord: coord, parent: parent, child: child, call: call}
}

// seedChild writes one prompt and one failed answer to the child session: the
// transcript a run interrupted by a provider failure leaves.
func (e resumeEnv) seedChild(t *testing.T, finish message.FinishReason) {
	t.Helper()
	_, err := e.messages.Create(t.Context(), e.child.ID, message.CreateMessageParams{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: "do the thing"}},
	})
	require.NoError(t, err)
	reply, err := e.messages.Create(t.Context(), e.child.ID, message.CreateMessageParams{
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "half done"}},
	})
	require.NoError(t, err)
	reply.AddFinish(finish, "Provider Error", "insufficient credits")
	require.NoError(t, e.messages.Update(t.Context(), reply))
}

func TestChildRunState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		finish    message.FinishReason
		resumable bool
	}{
		{"provider failure", message.FinishReasonError, true},
		{"cancelled", message.FinishReasonCanceled, true},
		{"process died", message.FinishReasonInterrupted, true},
		{"finished", message.FinishReasonEndTurn, false},
		{"cut short", message.FinishReasonMaxTokens, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := newResumeEnv(t)
			env.seedChild(t, tt.finish)

			_, resumable := env.coord.childRunState(t.Context(), env.child.ID)
			assert.Equal(t, tt.resumable, resumable)
		})
	}

	t.Run("no messages", func(t *testing.T) {
		t.Parallel()
		env := newResumeEnv(t)
		_, resumable := env.coord.childRunState(t.Context(), env.child.ID)
		assert.False(t, resumable, "a child session nothing ran in has nothing to continue")
	})
}

func TestHydrateSubagentRunsRegistersAnInterruptedDispatch(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	env.seedChild(t, message.FinishReasonError)
	require.Equal(t, session.AgentToolSessionID(env.call.ID, "call-1"), env.child.ID,
		"the child session a dispatch runs is derived from the call that made it")
	env.seedDispatchResult(t, "bg-0123456789abcdef")

	env.coord.hydrateSubagentRuns(t.Context(), env.parent.ID)

	run, ok := env.coord.subagentRuns.lookupByHandle(env.parent.ID, "bg-0123456789abcdef")
	require.True(t, ok, "the handle the transcript recorded is the one the run keeps")
	assert.Equal(t, env.child.ID, run.childSession)
	assert.True(t, run.resumable())
	require.NotNil(t, env.coord.runtime)
	entries := env.coord.runtime.List(env.parent.ID)
	require.Len(t, entries, 1)
	assert.Equal(t, subagents.StatusInterrupted, entries[0].Status)
}

func TestHydrateSubagentRunsSkipsFinishedWork(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	env.seedChild(t, message.FinishReasonEndTurn)

	env.coord.hydrateSubagentRuns(t.Context(), env.parent.ID)

	assert.Empty(t, env.coord.subagentRuns.handles(env.parent.ID),
		"an agent that answered is not something to resume")
}

func TestResumeRunContinuesTheSameChildSession(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	env.seedChild(t, message.FinishReasonError)

	run, unregister := env.coord.subagentRuns.registerBackground(env.parent.ID, env.child.ID, "fast", func() {})
	run.setSpec(dispatchSpec{agentType: "fast", resumable: true})
	run.finish(subagents.StatusFailed, fantasy.NewTextErrorResponse("Failed to generate response: insufficient credits"))
	unregister()
	require.True(t, run.resumable(), "a failed run can be continued")

	var got SessionAgentCall
	env.coord.buildSubagent = func(context.Context, string) (SessionAgent, subagentModel, error) {
		return newMockAgent("test-provider", 4096, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
			got = call
			return agentResultWithText("finished this time"), nil
		}), subagentModel{}, nil
	}

	require.NoError(t, env.coord.resumeRun(t.Context(), run, "the request failed", true))

	require.Eventually(t, run.finished, 5*time.Second, 10*time.Millisecond)
	_, status, result, resultErr, delivered := run.take()
	assert.Equal(t, subagents.StatusCompleted, status)
	assert.False(t, resultErr)
	assert.True(t, delivered)
	assert.Equal(t, "finished this time", result)

	assert.Equal(t, env.child.ID, got.SessionID, "the resume runs in the child's own session")
	assert.Equal(t, message.ContextNoteResume, got.noteKind, "the resume prompt is harness context")
	assert.Contains(t, got.Prompt, "the request failed", "the note says why it is running again")
	assert.Equal(t, 1, sessionCount(t, env), "no second child session was created for the resume")
}

func TestResumeRunRefusesALiveRun(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	env.seedChild(t, message.FinishReasonError)
	run, unregister := env.coord.subagentRuns.registerBackground(env.parent.ID, env.child.ID, "fast", func() {})
	run.setSpec(dispatchSpec{agentType: "fast", resumable: true})
	run.finish(subagents.StatusFailed, fantasy.NewTextErrorResponse("failed"))
	unregister()

	release := make(chan struct{})
	env.coord.buildSubagent = func(context.Context, string) (SessionAgent, subagentModel, error) {
		return newMockAgent("test-provider", 4096, func(_ context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
			<-release
			return agentResultWithText("done"), nil
		}), subagentModel{}, nil
	}
	require.NoError(t, env.coord.resumeRun(t.Context(), run, "interrupted", false))
	require.Error(t, env.coord.resumeRun(t.Context(), run, "interrupted", false),
		"a run that is already going takes no second start")
	close(release)
	require.Eventually(t, run.finished, 5*time.Second, 10*time.Millisecond)
}

func TestResumeRunRefusesAnIsolatedDispatch(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	env.seedChild(t, message.FinishReasonError)
	run, unregister := env.coord.subagentRuns.registerBackground(env.parent.ID, env.child.ID, "fast", func() {})
	run.setSpec(dispatchSpec{agentType: "fast", resumable: false})
	run.finish(subagents.StatusFailed, fantasy.NewTextErrorResponse("failed"))
	unregister()

	require.ErrorIs(t, env.coord.resumeRun(t.Context(), run, "interrupted", false), errNotResumable)
}

func TestResumeSubagentsWithoutInterruptedWork(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	resp := env.coord.resumeSubagents(t.Context(), env.parent.ID, nil)
	assert.True(t, resp.IsError)
	assert.Contains(t, resp.Content, "nothing to resume")
}

func TestResumeSubagentsNamesUnknownHandles(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	resp := env.coord.resumeSubagents(t.Context(), env.parent.ID, []string{"bg-ffffffffffffffff"})
	assert.True(t, resp.IsError)
	assert.Contains(t, resp.Content, "unknown agent handle")
}

// seedDispatchResult writes the tool result the dispatch call carried, so the
// transcript holds the handle the run was started with.
func (e resumeEnv) seedDispatchResult(t *testing.T, handle string) {
	t.Helper()
	metadata, err := json.Marshal(map[string]any{"jobs": []BackgroundJob{{
		Handle: handle, SessionID: e.child.ID, Agent: "fast",
	}}})
	require.NoError(t, err)
	_, err = e.messages.Create(t.Context(), e.parent.ID, message.CreateMessageParams{
		Role: message.Tool,
		Parts: []message.ContentPart{message.ToolResult{
			ToolCallID: "call-1",
			Name:       AgentToolName,
			Content:    "started",
			Metadata:   string(metadata),
		}},
	})
	require.NoError(t, err)
}

func sessionCount(t *testing.T, env resumeEnv) int {
	t.Helper()
	children, err := env.sessions.ListChildSessions(t.Context(), env.parent.ID)
	require.NoError(t, err)
	return len(children)
}

// TestResumeInterruptedContinuesAndAnnounces pins automatic resumption: a
// session's next turn picks up what died, continues each child in its own
// session, and tells the model the handle to wait on.
func TestResumeInterruptedContinuesAndAnnounces(t *testing.T) {
	t.Parallel()

	env := newResumeEnv(t)
	env.seedChild(t, message.FinishReasonError)
	env.seedDispatchResult(t, "bg-0123456789abcdef")

	var got SessionAgentCall
	env.coord.buildSubagent = func(context.Context, string) (SessionAgent, subagentModel, error) {
		return newMockAgent("test-provider", 4096, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
			got = call
			return agentResultWithText("picked up again"), nil
		}), subagentModel{}, nil
	}

	env.coord.resumeInterrupted(t.Context(), env.parent.ID)

	run, ok := env.coord.subagentRuns.lookupByHandle(env.parent.ID, "bg-0123456789abcdef")
	require.True(t, ok)
	require.Eventually(t, run.finished, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, env.child.ID, got.SessionID)

	announcements := env.coord.subagentRuns.inbox.drain(env.parent.ID)
	require.Len(t, announcements, 1)
	assert.Contains(t, announcements[0].Text, "resumed automatically")
	assert.Equal(t, "bg-0123456789abcdef", announcements[0].Handle)

	// A second sweep leaves the run it already resumed alone.
	env.coord.subagentRuns.setScan(env.parent.ID, "")
	env.coord.resumeInterrupted(t.Context(), env.parent.ID)
	assert.Empty(t, env.coord.subagentRuns.inbox.drain(env.parent.ID),
		"an agent this process already resumed is not resumed again")
}

func TestRecoverSubagentsReportsRunsThatCanBeContinued(t *testing.T) {
	t.Parallel()
	coord := newCoordinatorForTest(&coordinator{})
	spec := dispatchSpec{agentType: "task", color: "blue", model: "m", resumable: true}
	for _, tc := range []struct {
		child     string
		status    subagents.RunStatus
		resumable bool
	}{
		{"cancelled", subagents.StatusCancelled, true},
		{"failed", subagents.StatusFailed, true},
		{"completed", subagents.StatusCompleted, true},
		{"running", subagents.StatusRunning, true},
		{"isolated", subagents.StatusCancelled, false},
	} {
		run, _ := coord.subagentRuns.registerBackground("parent", tc.child, "task", func() {})
		s := spec
		s.resumable = tc.resumable
		run.setSpec(s)
		if tc.status.IsTerminal() {
			run.finish(tc.status, fantasy.NewTextResponse(""))
		}
	}
	coord.subagentRuns.registerBackground("other", "foreign", "task", func() {})

	got := coord.RecoverSubagents(t.Context(), "parent")

	require.Equal(t, []ResumableRun{
		{ChildSessionID: "cancelled", Name: "task", Color: "blue", Model: "m", Status: subagents.StatusCancelled},
		{ChildSessionID: "failed", Name: "task", Color: "blue", Model: "m", Status: subagents.StatusFailed},
	}, got)
}
