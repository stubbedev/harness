package agent

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/session"
	memory "github.com/stubbedev/memory-go"
)

// compactionAgent is a session agent over a window of the given size,
// answering with a scripted large model and summarizing with a small
// model that says summaryText.
func compactionAgent(t *testing.T, env fakeEnv, window int64, summaryText string) (*sessionAgent, *scriptedModel) {
	t.Helper()
	small := textModel(summaryText)
	sa := NewSessionAgent(SessionAgentOptions{
		LargeModel: Model{
			Model:      newScriptedModel(scriptedTurn{text: "ok"}),
			CatalogCfg: catalog.Model{ID: "large", ContextWindow: window, DefaultMaxTokens: 1000},
			ModelCfg:   config.SelectedModel{Model: "large", Provider: "scripted"},
		},
		SmallModel:   Model{Model: small, CatalogCfg: catalog.Model{ID: "small", ContextWindow: 1_000_000, DefaultMaxTokens: 1000}},
		SystemPrompt: "system",
		Sessions:     env.sessions,
		Messages:     env.messages,
	}).(*sessionAgent)
	return sa, small
}

func createMessage(t *testing.T, env fakeEnv, sessionID string, role message.MessageRole, parts ...message.ContentPart) message.Message {
	t.Helper()
	m, err := env.messages.Create(t.Context(), sessionID, message.CreateMessageParams{Role: role, Parts: parts})
	require.NoError(t, err)
	return m
}

// seedToolTurn writes one user question, the assistant's tool call and a
// tool result of the given size, so a history can be padded with the
// kind of bulk aging is for. It returns the tool result message.
func seedToolTurn(t *testing.T, env fakeEnv, sessionID string, n int, resultChars int) message.Message {
	t.Helper()
	createMessage(t, env, sessionID, message.User, message.TextContent{Text: fmt.Sprintf("question %d", n)})
	callID := fmt.Sprintf("call-%d", n)
	createMessage(t, env, sessionID, message.Assistant, message.ToolCall{ID: callID, Name: "view", Input: `{"file_path":"x"}`, Finished: true})
	return createMessage(t, env, sessionID, message.Tool, message.ToolResult{
		ToolCallID: callID, Name: "view", Content: strings.Repeat("line of file content\n", resultChars/22),
	})
}

// Past half the window, tool results from earlier turns are sent as
// stubs; the rows in the database keep their full content, and nothing
// is summarized yet.
func TestCompactionAgesOldToolResults(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "aging")
	require.NoError(t, err)

	// Usable window 8000 tokens; a 20000-character result is ~5000, over
	// the aging line at 4000 and under the fold line at 6000.
	sa, small := compactionAgent(t, env, 9000, "unused")
	old := seedToolTurn(t, env, sess.ID, 1, 20000)
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "question 2"})

	changed, err := sa.maintainContext(t.Context(), sess.ID, nil, nil, compactAuto, "", false, newHistoryTokenEstimator())
	require.NoError(t, err)
	require.True(t, changed)

	updated, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	assert.Equal(t, old.ID, updated.CompactionAgedID, "the watermark sits on the last message before the current turn")
	assert.Empty(t, updated.CompactionSummary, "aging alone was enough; nothing was summarized")
	assert.Empty(t, updated.CompactionBoundaryID)
	assert.Empty(t, small.sentCalls(), "the small model was not asked for anything")

	// What the model is sent has the stub; what is stored does not.
	sent, _, err := sa.sessionHistory(t.Context(), updated)
	require.NoError(t, err)
	var stubbed bool
	for _, m := range sent {
		for _, part := range m.Parts {
			if tr, ok := part.(message.ToolResult); ok {
				assert.Contains(t, tr.Content, "elided to save context")
				assert.Less(t, len(tr.Content), 300)
				stubbed = true
			}
		}
	}
	require.True(t, stubbed, "the old tool result must be sent as a stub")
	stored, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	for _, m := range stored {
		assert.False(t, m.IsSummaryMessage)
		for _, part := range m.Parts {
			if tr, ok := part.(message.ToolResult); ok {
				assert.Greater(t, len(tr.Content), 10000, "the stored row keeps the full result")
			}
		}
	}

	// A second pass with nothing new is a no-op: the watermark does not
	// creep, so the request prefix stays cacheable.
	changed, err = sa.maintainContext(t.Context(), sess.ID, nil, nil, compactAuto, "", false, newHistoryTokenEstimator())
	require.NoError(t, err)
	assert.False(t, changed)
}

// Past three quarters of the window, the oldest history is folded into
// the hidden summary and the request restarts from a user turn. The
// transcript gains no message; the summary rides in as session memory.
func TestCompactionFoldsOldestHistoryIntoHiddenSummary(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "folding")
	require.NoError(t, err)

	// Usable window 8000; eight turns of ~1600 tokens of plain text each
	// blow well past the fold line. The answers stay under the length at
	// which aging would cut them, so folding is the only layer that can
	// bring the request down.
	sa, small := compactionAgent(t, env, 9000, "the gist of what happened")
	for i := 1; i <= 8; i++ {
		createMessage(t, env, sess.ID, message.User, message.TextContent{Text: fmt.Sprintf("question %d", i)})
		createMessage(t, env, sess.ID, message.Assistant, message.TextContent{Text: strings.Repeat(fmt.Sprintf("answer %d ", i), 550)})
	}

	changed, err := sa.maintainContext(t.Context(), sess.ID, nil, nil, compactAuto, "", false, newHistoryTokenEstimator())
	require.NoError(t, err)
	require.True(t, changed)

	updated, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "the gist of what happened", updated.CompactionSummary)
	require.NotEmpty(t, updated.CompactionBoundaryID)
	assert.Empty(t, updated.CompactionAgedID, "a fold resets the aging watermark")
	require.Len(t, small.sentCalls(), 1, "one summary request, to the small model")

	stored, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	require.Len(t, stored, 16, "no message was added or removed")
	for _, m := range stored {
		assert.False(t, m.IsSummaryMessage)
	}

	kept, summary, err := sa.sessionHistory(t.Context(), updated)
	require.NoError(t, err)
	require.NotEmpty(t, kept, "the most recent history stays verbatim")
	assert.Less(t, len(kept), 16)
	assert.Equal(t, message.User, kept[0].Role, "the verbatim tail opens on a user turn")
	assert.Contains(t, kept[len(kept)-1].Content().Text, "answer 8", "the latest turn is kept")

	history, _ := sa.preparePrompt(kept, true)
	history = withSummary(summary, history)
	require.NotEmpty(t, history)
	assert.Equal(t, fantasy.MessageRoleUser, history[0].Role)
	first := history[0].Content[0].(fantasy.TextPart).Text
	assert.Contains(t, first, "<session_memory>")
	assert.Contains(t, first, "the gist of what happened")
}

// A manual compaction folds everything typed so far, and the next fold
// carries the previous summary forward rather than starting over.
func TestManualCompactionFoldsEverythingAndRolls(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "manual")
	require.NoError(t, err)
	sa, small := compactionAgent(t, env, 1_000_000, "first summary")
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "first question"})
	last := createMessage(t, env, sess.ID, message.Assistant, message.TextContent{Text: "first answer"})

	require.NoError(t, sa.Summarize(t.Context(), sess.ID, nil, nil, "keep the numbers"))

	updated, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "first summary", updated.CompactionSummary)
	assert.Equal(t, last.ID, updated.CompactionBoundaryID, "everything so far is behind the boundary")
	kept, _, err := sa.sessionHistory(t.Context(), updated)
	require.NoError(t, err)
	assert.Empty(t, kept)
	require.Len(t, small.sentCalls(), 1)
	assert.Contains(t, lastUserText(t, small.sentCalls()[0]), "keep the numbers")

	// More conversation, then another manual compaction: the previous
	// summary is part of what the small model is shown.
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "second question"})
	createMessage(t, env, sess.ID, message.Assistant, message.TextContent{Text: "second answer"})
	sa.smallModel.Set(Model{Model: textModel("second summary")})
	require.NoError(t, sa.Summarize(t.Context(), sess.ID, nil, nil, ""))

	updated, err = env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "second summary", updated.CompactionSummary)
	calls := sa.smallModel.Get().Model.(*scriptedModel).sentCalls()
	require.Len(t, calls, 1)
	var sawPrevious, sawNew bool
	for _, msg := range calls[0].Prompt {
		for _, part := range msg.Content {
			if text, ok := fantasy.AsMessagePart[fantasy.TextPart](part); ok {
				sawPrevious = sawPrevious || strings.Contains(text.Text, "first summary")
				sawNew = sawNew || strings.Contains(text.Text, "second question")
			}
		}
	}
	assert.True(t, sawPrevious, "the rolling summary carries the previous one forward")
	assert.True(t, sawNew, "and folds the new messages")
}

// The fold boundary never lands on a tool result or an assistant turn:
// it is walked back to the user message that started the kept stretch.
func TestFoldCutStartsTailOnUserTurn(t *testing.T) {
	t.Parallel()
	a := &sessionAgent{}
	msgs := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q1"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: strings.Repeat("a", 4000)}}},
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "q2"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "c", Name: "view", Input: "{}", Finished: true}}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "c", Content: strings.Repeat("b", 400)}}},
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "done"}}},
	}
	// A budget that fits the last three messages but not q2's turn whole:
	// the cut still walks back to q2 so the tail starts on a user turn.
	assert.Equal(t, 2, a.foldCut(msgs, 200, true))
	// A budget with room for everything folds nothing.
	assert.Equal(t, 0, a.foldCut(msgs, 100_000, true))
	// A budget too small for even the last message keeps the last user
	// turn anyway.
	assert.Equal(t, 2, a.foldCut(msgs, 1, true))
}

// Stubbing leaves alone what a stub would not shorten; media becomes a
// line saying an image was there.
func TestStubAgedResultsLeavesShortAlone(t *testing.T) {
	t.Parallel()
	msgs := []message.Message{
		{Role: message.Tool, Parts: []message.ContentPart{
			message.ToolResult{ToolCallID: "a", Name: "view", Content: strings.Repeat("x", 5000)},
			message.ToolResult{ToolCallID: "b", Name: "view", Content: "short"},
			message.ToolResult{ToolCallID: "c", Name: "view", Content: strings.Repeat("y", 5000), Data: "base64", MIMEType: "image/png"},
		}},
		{Role: message.Tool, Parts: []message.ContentPart{
			message.ToolResult{ToolCallID: "d", Name: "shell", Content: strings.Repeat("z", 5000)},
		}},
	}
	out := ageMessages(msgs, 0)
	parts := out[0].Parts
	assert.Contains(t, parts[0].(message.ToolResult).Content, "view output")
	assert.Equal(t, "short", parts[1].(message.ToolResult).Content)
	assert.Empty(t, parts[2].(message.ToolResult).Data, "media results lose their bytes")
	assert.Contains(t, parts[2].(message.ToolResult).Content, "image output from earlier")
	assert.Equal(t, strings.Repeat("z", 5000), out[1].Parts[0].(message.ToolResult).Content, "past the watermark nothing changes")
	assert.Equal(t, strings.Repeat("x", 5000), msgs[0].Parts[0].(message.ToolResult).Content, "the input is not mutated")
}

// A history nothing ages in is returned as-is: aging runs on every
// request, so a turn with nothing to stub must not pay for a copy.
func TestAgeMessagesWithoutRewritesSharesTheInput(t *testing.T) {
	t.Parallel()
	msgs := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "question"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "answer"}}},
	}
	out := ageMessages(msgs, len(msgs)-1)
	assert.Same(t, &msgs[0], &out[0], "nothing changed, so the input's backing array is shared")
}

// benchAgedHistory builds a session-shaped history: turns of a question,
// a tool call and a bulky result, with the last turn still current so
// everything before it is what aging and deduplication see.
func benchAgedHistory(turns int) []message.Message {
	msg := func(role message.MessageRole, parts ...message.ContentPart) message.Message {
		return message.Message{Role: role, Parts: parts}
	}
	msgs := make([]message.Message, 0, turns*3)
	for i := range turns {
		result := strings.Repeat(fmt.Sprintf("line %d of the output\n", i%10), 300)
		if i == turns-1 {
			result = "current turn, not aged"
		}
		msgs = append(msgs,
			msg(message.User, message.TextContent{Text: fmt.Sprintf("question %d", i)}),
			msg(message.Assistant, message.ToolCall{ID: fmt.Sprintf("call-%d", i), Name: "view", Input: `{"file_path":"x"}`, Finished: true}),
			msg(message.Tool, message.ToolResult{ToolCallID: fmt.Sprintf("call-%d", i), Name: "view", Content: result}),
		)
	}
	return msgs
}

func BenchmarkAgeMessages(b *testing.B) {
	msgs := benchAgedHistory(200)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		ageMessages(msgs, len(msgs)-4)
	}
}

func BenchmarkDedupToolResults(b *testing.B) {
	msgs := benchAgedHistory(200)
	// Half the results repeat, the way a file re-read does.
	for i := 1; i < len(msgs); i += 6 {
		msgs[i+1].Parts[0] = msgs[0].Parts[0]
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		dedupToolResults(msgs)
	}
}

// uncomparableModel has the shape of the fantasy providers' language
// models: a struct value, not a pointer, with function fields. Two of
// them cannot be compared with ==, and summarizeMessages once compared
// the fantasy.LanguageModel interface values directly, which panicked
// at runtime whenever the small and the large model were two instances
// of such a type.
type uncomparableModel struct {
	*scriptedModel
	// unusedHook is never called; it makes this struct uncomparable.
	unusedHook func()
}

func uncomparableAgent(t *testing.T, env fakeEnv, smallWindow int64) *sessionAgent {
	t.Helper()
	return NewSessionAgent(SessionAgentOptions{
		LargeModel: Model{
			Model:      uncomparableModel{scriptedModel: newScriptedModel(scriptedTurn{text: "ok"}), unusedHook: func() {}},
			CatalogCfg: catalog.Model{ID: "large", ContextWindow: 1_000_000, DefaultMaxTokens: 1000},
			ModelCfg:   config.SelectedModel{Model: "large", Provider: "scripted"},
		},
		SmallModel: Model{
			Model:      uncomparableModel{scriptedModel: textModel("summary from the small model"), unusedHook: func() {}},
			CatalogCfg: catalog.Model{ID: "small", ContextWindow: smallWindow, DefaultMaxTokens: 100},
			ModelCfg:   config.SelectedModel{Model: "small", Provider: "scripted"},
		},
		SystemPrompt: "system",
		Sessions:     env.sessions,
		Messages:     env.messages,
	}).(*sessionAgent)
}

// Compaction must not compare the language models themselves: for
// providers whose model type is an uncomparable struct, the comparison
// panicked even though the models differed by every other measure.
func TestSummarizeWithUncomparableModels(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "uncomparable")
	require.NoError(t, err)
	sa := uncomparableAgent(t, env, 1_000_000)
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "question"})
	createMessage(t, env, sess.ID, message.Assistant, message.TextContent{Text: "answer"})

	require.NoError(t, sa.Summarize(t.Context(), sess.ID, nil, nil, ""))

	updated, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "summary from the small model", updated.CompactionSummary)
}

// The escalation to the large model, whose branch holds the same
// comparison, has to survive the same models too.
func TestSummarizeEscalatesWithUncomparableModels(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "uncomparable-escalation")
	require.NoError(t, err)
	sa := uncomparableAgent(t, env, 500)
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "question"})
	createMessage(t, env, sess.ID, message.Assistant, message.TextContent{Text: strings.Repeat("answer ", 400)})

	require.NoError(t, sa.Summarize(t.Context(), sess.ID, nil, nil, ""))

	updated, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	assert.Equal(t, "ok", updated.CompactionSummary, "the small window forced the fold onto the large model")
}

// A session compacted before the boundary existed still resumes from its
// summary message, re-rooted as the user's turn.
func TestLegacySummaryMessageStillRootsTheHistory(t *testing.T) {
	t.Parallel()
	all := []message.Message{
		{ID: "old", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "old"}}},
		{ID: "sum", Role: message.Assistant, IsSummaryMessage: true, Parts: []message.ContentPart{message.TextContent{Text: "summary"}}},
		{ID: "new", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "new"}}},
	}
	tail, aged := compactedTail(session.Session{SummaryMessageID: "sum"}, all)
	require.Len(t, tail, 2)
	assert.Equal(t, "sum", tail[0].ID)
	assert.Equal(t, message.User, tail[0].Role)
	assert.Equal(t, -1, aged)
	assert.Equal(t, message.Assistant, all[1].Role, "the stored message is not re-rooted")
}

// Reasoning from finished turns is not sent again: only the current
// turn's thinking rides along, so a reasoning model's history does not
// carry every earlier deliberation forever.
func TestPreparePromptDropsEarlierTurnsReasoning(t *testing.T) {
	t.Parallel()
	a := &sessionAgent{}
	msgs := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "first"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{
			message.ReasoningContent{Thinking: "old thinking", FinishedAt: 1},
			message.TextContent{Text: "first answer"},
		}},
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "second"}}},
		{Role: message.Assistant, Parts: []message.ContentPart{
			message.ReasoningContent{Thinking: "current thinking", FinishedAt: 1},
			message.ToolCall{ID: "c", Name: "view", Input: "{}", Finished: true},
		}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "c", Content: "x"}}},
	}
	history, _ := a.preparePrompt(msgs, true)
	var text strings.Builder
	for _, msg := range history {
		for _, part := range msg.Content {
			if r, ok := fantasy.AsMessagePart[fantasy.ReasoningPart](part); ok {
				text.WriteString(r.Text)
				text.WriteString("|")
			}
		}
	}
	assert.Equal(t, "current thinking|", text.String(), "only the current turn's reasoning is sent")
	assert.Equal(t, fantasy.MessageRoleAssistant, history[1].Role)
	assert.Len(t, history[1].Content, 1, "the earlier answer keeps its text and loses its thinking")
}

// Identical tool results are sent once: the earliest copy stays, later
// ones become a pointer to it, so the cached prefix is never rewritten.
// Different outputs are left alone.
func TestDedupToolResultsKeepsTheEarliestCopy(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("the same file\n", 100)
	msgs := []message.Message{
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "a", Name: "view", Content: body}}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "b", Name: "view", Content: "different"}}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "c", Name: "view", Content: body}}},
	}
	out := dedupToolResults(msgs)
	assert.Equal(t, body, out[0].Parts[0].(message.ToolResult).Content, "the earliest copy is the one kept")
	assert.Equal(t, "different", out[1].Parts[0].(message.ToolResult).Content)
	assert.Contains(t, out[2].Parts[0].(message.ToolResult).Content, "identical to an earlier result")
	assert.Equal(t, body, msgs[2].Parts[0].(message.ToolResult).Content, "the input is not mutated")

	unique := []message.Message{msgs[1], msgs[2]}
	assert.Equal(t, unique, dedupToolResults(unique), "nothing to dedup returns the input")
}

// Aging also takes images out of finished turns - attachments and media
// tool results - and cuts long answers to their opening.
func TestAgeMessagesDropsImagesAndCutsLongAnswers(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a line of a long answer\n", 400)
	msgs := []message.Message{
		{Role: message.User, Parts: []message.ContentPart{
			message.TextContent{Text: "look at this"},
			message.BinaryContent{Path: "/tmp/shot.png", MIMEType: "image/png", Data: []byte("png-bytes")},
			message.BinaryContent{Path: "/tmp/notes.txt", MIMEType: "text/plain", Data: []byte("notes")},
		}},
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: long}}},
		{Role: message.Tool, Parts: []message.ContentPart{
			message.ToolResult{ToolCallID: "v", Name: "view", Content: "rendered", Data: "base64", MIMEType: "image/png"},
		}},
		{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "current turn"}}},
	}
	out := ageMessages(msgs, 2)

	user := out[0].Parts
	require.Len(t, user, 3)
	assert.Contains(t, user[1].(message.TextContent).Text, "attached image shot.png")
	assert.Equal(t, "text/plain", user[2].(message.BinaryContent).MIMEType, "text attachments are text, they stay")

	answer := out[1].Parts[0].(message.TextContent).Text
	assert.Less(t, len(answer), 2200)
	assert.Contains(t, answer, "more characters of this earlier answer elided")

	media := out[2].Parts[0].(message.ToolResult)
	assert.Empty(t, media.Data)
	assert.Contains(t, media.Content, "image output from earlier")

	assert.Equal(t, "current turn", out[3].Parts[0].(message.TextContent).Text, "past the watermark nothing changes")
	assert.Len(t, msgs[0].Parts[1].(message.BinaryContent).Data, 9, "the input is not mutated")
}

// Once a boundary exists, only the messages from it on are read from the
// database; the folded history stays for the transcript but is not
// loaded on every turn.
func TestLoadForCompactionReadsFromTheBoundary(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "load")
	require.NoError(t, err)
	sa, _ := compactionAgent(t, env, 1_000_000, "s")
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "old"})
	boundary := createMessage(t, env, sess.ID, message.Assistant, message.TextContent{Text: "old answer"})
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "new"})

	sess.CompactionBoundaryID = boundary.ID
	loaded, err := sa.loadForCompaction(t.Context(), sess)
	require.NoError(t, err)
	require.NotEmpty(t, loaded)
	assert.Equal(t, boundary.ID, loaded[0].ID, "the anchor row comes first")
	for _, m := range loaded {
		assert.NotEqual(t, "old", m.Content().Text, "rows before the boundary are not read")
	}
	tail, _ := compactedTail(sess, loaded)
	require.Len(t, tail, 1)
	assert.Equal(t, "new", tail[0].Content().Text)

	sess.CompactionBoundaryID = "gone"
	_, err = sa.loadForCompaction(t.Context(), sess)
	require.ErrorIs(t, err, sql.ErrNoRows, "a lost anchor is a broken invariant, not a reason to send the whole history")
}

func TestCompactionExecutionStatePersistsIndependentOfNarrative(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "execution")
	require.NoError(t, err)
	sa, _ := compactionAgent(t, env, 1_000_000, "all facts omitted")
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "do work"})
	for _, msg := range executionMessages("write", "write", `{"file_path":"/project/a.go"}`, `{"file_mutations":[{"path":"/project/a.go","version":"sha256:first"}]}`, false) {
		createMessage(t, env, sess.ID, msg.Role, msg.Parts...)
	}
	for _, msg := range executionMessages("test", "shell", `{"command":"go test ./..."}`, `{"outcome":"exited","exit_code":3}`, false) {
		createMessage(t, env, sess.ID, msg.Role, msg.Parts...)
	}
	require.NoError(t, sa.Summarize(t.Context(), sess.ID, nil, nil, ""))
	updated, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	narrative, state := splitExecutionSummary(updated.CompactionSummary)
	require.Equal(t, "all facts omitted", narrative)
	require.Len(t, state.Files, 1)
	require.Len(t, state.Failures, 1)
	snapshot := state.Render()
	sa, _ = compactionAgent(t, env, 1_000_000, "still no facts")
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "continue"})
	createMessage(t, env, sess.ID, message.Assistant, message.TextContent{Text: "nothing"})
	require.NoError(t, sa.Summarize(t.Context(), sess.ID, nil, nil, ""))
	updated, err = env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	narrative, state = splitExecutionSummary(updated.CompactionSummary)
	require.Equal(t, "still no facts", narrative)
	require.Equal(t, snapshot, state.Render())
	rendered := summaryMessage(updated.CompactionSummary).Content[0].(fantasy.TextPart).Text
	require.Contains(t, rendered, "still no facts")
	require.Contains(t, rendered, "<execution_state>")
	require.Contains(t, rendered, "sha256:first")
	require.NotContains(t, rendered, "harness_execution_version")
}

// The compaction ratios apply to the usable window up to a ceiling: a
// million-token model still compacts once its history passes a quarter
// million tokens.
func TestCompactionBudgetIsCapped(t *testing.T) {
	t.Parallel()
	assert.Equal(t, int64(8000), compactionBudget(8000))
	assert.Equal(t, int64(compactionWindowCeiling), compactionBudget(1_000_000))
}

func TestMaintainContextCountsWithTheTurnEstimator(t *testing.T) {
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "estimator")
	require.NoError(t, err)
	sa, _ := compactionAgent(t, env, 1_000_000, "unused")
	result := seedToolTurn(t, env, sess.ID, 1, 20000)
	createMessage(t, env, sess.ID, message.User, message.TextContent{Text: "question 2"})

	stored, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	var content string
	for _, m := range stored {
		if m.ID == result.ID {
			content = m.ToolResults()[0].Content
		}
	}
	require.NotEmpty(t, content)

	estimator := newHistoryTokenEstimator()
	changed, err := sa.maintainContext(t.Context(), sess.ID, nil, nil, compactAuto, "", false, estimator)
	require.NoError(t, err)
	require.False(t, changed)

	estimator.mu.Lock()
	defer estimator.mu.Unlock()
	_, counted := estimator.prev[memory.IdentityOf(content)]
	require.True(t, counted,
		"the pass reads the rows already decoded and counts them with the estimator it was handed")
}

func TestProjectRequestMatchesFullEstimate(t *testing.T) {
	t.Parallel()

	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "projection")
	require.NoError(t, err)
	sa, _ := compactionAgent(t, env, 1_000_000, "unused")
	for i := range 3 {
		seedToolTurn(t, env, sess.ID, i, 5000)
	}
	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)

	history, _ := sa.preparePrompt(msgs, false)
	history = withSummary("summary so far", history)
	want := approxTokenCount(sa.systemPrompt.Get()) + estimateMessageTokens(history)

	estimator := newHistoryTokenEstimator()
	require.Equal(t, want, sa.projectRequest(estimator, "summary so far", msgs, false))
	require.Equal(t, want, sa.projectRequest(estimator, "summary so far", msgs, false))
}
