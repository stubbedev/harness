package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/toolname"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/ui/util"
	"github.com/stubbedev/harness/internal/workspace"
)

// shiftUp and shiftDown build the shifted arrows the terminal delivers.
func shiftUp() tea.KeyPressMsg   { return tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift} }
func shiftDown() tea.KeyPressMsg { return tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift} }

// TestShiftArrowsChainTranscriptTasksEditor pins the shift-arrow focus
// chain: transcript -> background tasks -> editor going down, editor
// -> tasks -> transcript going up. Each region hands focus to the next
// at its edge; without subagents the strip is skipped.
func TestShiftArrowsChainTranscriptTasksEditor(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.focus = uiFocusMain
	u.chat.SelectLast()
	require.Equal(t, u.chat.Len()-1, u.chat.Selected())

	// Down off the newest item without subagents: straight to the editor.
	_, _ = u.Update(shiftDown())
	require.Equal(t, uiFocusEditor, u.focus)

	// Up from the editor without subagents: back to the transcript.
	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusMain, u.focus)
	require.Equal(t, u.chat.Len()-1, u.chat.Selected(), "returning to the transcript lands on the newest item")

	// A running subagent inserts the strip into the chain, both ways.
	_ = u.upsertAgentTask(&message.Message{ID: "m1", Role: message.Assistant}, agentToolCall("a1"))

	_, _ = u.Update(shiftDown())
	require.Equal(t, uiFocusTasks, u.focus, "down off the newest item selects the strip")

	_, _ = u.Update(shiftDown())
	require.Equal(t, uiFocusEditor, u.focus, "down off the strip's last row focuses the editor")

	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusTasks, u.focus, "up from the editor selects the strip")

	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusMain, u.focus, "up off the strip's first row returns to the transcript")
}

// TestTranscriptEntryGestures pins the landing rule for every way
// focus enters the transcript: the tab cycle restores the kept
// selection, an upward arrow arriving from below (from the editor or
// off the strip's top) always lands on the newest entry.
func TestTranscriptEntryGestures(t *testing.T) {
	t.Parallel()

	// An older item, kept on screen, that focus could return to.
	pinKeptSelection := func(t *testing.T) *UI {
		t.Helper()
		u := newFrameTestUI(t)
		u.chat.SetSelected(10)
		_ = u.chat.ScrollItemIntoView(10)
		require.True(t, u.chat.HasManualSelection())
		return u
	}
	toEditor := func(u *UI) {
		u.focus = uiFocusEditor
		u.textarea.Focus()
		u.chat.Blur()
	}
	withStrip := func(u *UI) {
		_ = u.upsertAgentTask(&message.Message{ID: "m1", Role: message.Assistant}, agentToolCall("a1"))
		u.focusTasks()
	}

	t.Run("tab from editor restores", func(t *testing.T) {
		t.Parallel()
		u := pinKeptSelection(t)
		toEditor(u)
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		require.Equal(t, uiFocusMain, u.focus)
		require.Equal(t, 10, u.chat.Selected())
	})

	t.Run("shift+tab from editor restores", func(t *testing.T) {
		t.Parallel()
		u := pinKeptSelection(t)
		toEditor(u)
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
		require.Equal(t, uiFocusMain, u.focus)
		require.Equal(t, 10, u.chat.Selected())
	})

	t.Run("shift+up from editor lands on newest", func(t *testing.T) {
		t.Parallel()
		u := pinKeptSelection(t)
		toEditor(u)
		_, _ = u.Update(shiftUp())
		require.Equal(t, uiFocusMain, u.focus)
		require.Equal(t, u.chat.Len()-1, u.chat.Selected())
		require.False(t, u.chat.HasManualSelection())
	})

	t.Run("shift+tab from strip restores", func(t *testing.T) {
		t.Parallel()
		u := pinKeptSelection(t)
		withStrip(u)
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
		require.Equal(t, uiFocusMain, u.focus)
		require.Equal(t, 10, u.chat.Selected())
	})

	t.Run("shift+up off strip top lands on newest", func(t *testing.T) {
		t.Parallel()
		u := pinKeptSelection(t)
		withStrip(u)
		_, _ = u.Update(shiftUp())
		require.Equal(t, uiFocusMain, u.focus)
		require.Equal(t, u.chat.Len()-1, u.chat.Selected())
	})
}

// TestPlainArrowsStopAtStripEdges pins that the unshifted arrows keep
// their meaning inside the strip: they move the cursor and stop at the
// edges instead of handing focus off.
func TestPlainArrowsStopAtStripEdges(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	_ = u.upsertAgentTask(&message.Message{ID: "m1", Role: message.Assistant}, agentToolCall("a1"))
	u.focusTasks()

	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, uiFocusTasks, u.focus, "plain up at the top of the strip stays in the strip")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, uiFocusTasks, u.focus, "plain down at the bottom of the strip stays in the strip")
}

// TestShiftUpLetterAliasStaysTypeable pins that only the arrow form of
// the up-one-item binding leaves the editor: its letter alias must
// insert text instead of moving focus.
func TestShiftUpLetterAliasStaysTypeable(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.focus = uiFocusEditor
	u.textarea.Focus()
	u.chat.Blur()

	_, _ = u.Update(tea.KeyPressMsg{Code: 'k', Mod: tea.ModShift, Text: "K"})
	require.Equal(t, uiFocusEditor, u.focus, "the K alias must not move focus from the editor")
	require.Equal(t, "K", u.textarea.Value(), "the K alias must stay typeable")
}

// agentToolCall builds the tool call a parent-session agent dispatch
// produces. Blocking keeps the inline-result semantics these strip tests
// were written against: the tool result is the sub-agent's final output.
func agentToolCall(id string) message.ToolCall {
	return message.ToolCall{
		ID:       id,
		Name:     "agent",
		Input:    `{"subagent_type":"researcher","prompt":"dig into the git history","blocking":true}`,
		Finished: false,
	}
}

func TestBackgroundTasksStrip(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 100

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))

	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task)
	assert.Equal(t, "dig into the git history", task.description, "the prompt excerpt is the fallback description")
	assert.True(t, u.tasksSpinning(), "a fresh dispatch with no result is running")

	// The strip renders a header counting the agents, then one row per
	// task: its type, description and elapsed time.
	u.refreshTasksView()
	require.NotEmpty(t, u.tasksView)
	out := ansi.Strip(u.tasksView)
	assert.Contains(t, out, "Agents · 1 running", "the header counts the agents")
	assert.Contains(t, out, "dig into the git history")
	assert.Contains(t, out, "researcher", "the row names the subagent type")
	assert.Contains(t, out, "0s", "the row shows how long the agent has run")
	assert.Contains(t, out, styles.AgentIcon, "a subagent row carries the robot glyph")
	assert.NotContains(t, out, styles.MainAgentIcon, "a subagent row does not carry the main glyph")
	require.Len(t, u.taskRows, 1)

	// The generated title replaces the excerpt once the child session's
	// title lands.
	assert.True(t, u.applyTaskTitle(task.childSessionID, "Dig into git history for the culprit"))
	u.refreshTasksView()
	assert.Contains(t, ansi.Strip(u.tasksView), "Dig into git history for the culprit")
	assert.False(t, u.applyTaskTitle(task.childSessionID, "New Agent Session"), "the placeholder title is ignored")

	// Clicking a row activates it: the transcript switches to the
	// agent's session once the fetch lands.
	clicked, clickCmd := u.handleTaskClick(2, u.taskRows[0].yStart)
	assert.True(t, clicked)
	assert.NotNil(t, clickCmd)
	assert.Equal(t, task.childSessionID, u.agentView.requested)

	// The final result completes the task — and reaps it: the strip is
	// a viewer for ongoing work only.
	assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
		ToolCallID: "a1", Name: "agent", Content: "found the culprit",
	}))
	assert.Equal(t, subagents.StatusCompleted, task.status)
	assert.False(t, u.tasksSpinning())
	assert.Empty(t, u.agentTasks, "a finished task leaves the strip")

	// Session switches drop the strip.
	u.resetTasks()
	assert.Empty(t, u.agentTasks)
	assert.Equal(t, 0, u.tasksAreaHeight())
}

// TestTaskRowClickActivatesOnce pins that one click on a background task
// row issues one transcript fetch. The click's focus handler and the chat
// branch of the same click both activated the row, and activation is not
// idempotent while the fetch is in flight, so every click fetched twice.
func TestTaskRowClickActivatesOnce(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.state = uiChat
	ws := &testWorkspace{cfg: &config.Config{}}
	u.com.Workspace = ws
	u.session = &session.Session{ID: "parent"}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task)

	u.updateLayoutAndSize()
	u.refreshTasksView()
	require.NotEmpty(t, u.taskRows)
	require.Greater(t, u.layout.tasks.Dy(), 0, "the strip is on screen")

	click := tea.MouseClickMsg(tea.Mouse{
		Button: tea.MouseLeft,
		X:      u.layout.tasks.Min.X + 2,
		Y:      u.layout.tasks.Min.Y + u.taskRows[0].yStart,
	})
	_, cmd := u.Update(click)
	drainMsgs(cmd)

	require.Equal(t, []string{task.childSessionID}, ws.listed,
		"one click issues one transcript fetch")
}

// TestSubagentNoteNeverRenders pins that a background sub-agent's
// send_message content is LLM-to-LLM mail: it never renders in the
// transcript, no matter which session is being viewed.
func TestSubagentNoteNeverRenders(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 100

	note := message.Message{ID: "n1", SessionID: "s1", Role: message.User, Parts: []message.ContentPart{
		message.SubagentNote{AgentName: "researcher", Handle: "bg-1", ChildSessionID: "child-1", Text: "halfway there"},
	}}
	before := u.chat.Len()
	_ = u.appendSessionMessage(note)
	assert.Equal(t, before, u.chat.Len(), "the note renders nowhere in the transcript")
}

// TestLoadAgentTasksUsesPromptExcerpt pins the reload path: a rebuilt
// task's description falls back to the dispatch-prompt excerpt until a
// generated title arrives.
func TestLoadAgentTasksUsesPromptExcerpt(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	child := u.childSessionIDFor("m1", "a1")
	require.NotEmpty(t, child)
	msgs := []*message.Message{
		{ID: "m1", Role: message.Assistant, Parts: []message.ContentPart{
			message.ToolCall{ID: "a1", Name: "agent", Input: `{"prompt":"dig into the parser"}`, Finished: true},
		}},
	}
	u.loadAgentTasks(msgs, nil)

	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task)
	assert.Equal(t, "dig into the parser", task.description)
}

// TestLayoutCountsTheStripWithoutRenderingIt pins that sizing the strip
// costs a count, not a render: the layout pass runs on every update,
// while only the frame that paints the strip needs its text. The counted
// height must agree with what rendering produces, or the strip would
// clip or leave a gap.
func TestLayoutCountsTheStripWithoutRenderingIt(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.state = uiChat
	u.width = 100
	for range 7 {
		_ = u.upsertAgentTask(&message.Message{ID: "m", Role: message.Assistant}, agentToolCall("a"+fmt.Sprint(len(u.agentTasks))))
	}

	u.updateLayoutAndSize()
	require.Positive(t, u.layout.tasks.Dy(), "the strip is on screen")
	require.Empty(t, u.tasksView, "laying out must not render the strip")

	u.refreshTasksView()
	require.Equal(t, lipgloss.Height(u.tasksView), u.layout.tasks.Dy(),
		"the counted height is the height the strip renders")

	// With no rows the strip takes no space and holds no rows.
	reaped := make([]string, 0, len(u.agentTasks))
	for _, task := range u.agentTasks {
		reaped = append(reaped, task.toolCallID)
	}
	for _, toolCallID := range reaped {
		u.reapAgentTask(toolCallID)
	}
	u.updateLayoutAndSize()
	require.Zero(t, u.tasksAreaHeight())
	require.Zero(t, u.layout.tasks.Dy())
}

func TestBackgroundTasksWindowScrolls(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 100

	ids := []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7"}
	for _, id := range ids {
		bg := agentToolCall(id)
		bg.Input = fmt.Sprintf(`{"prompt":"dig %s"}`, id)
		_ = u.upsertAgentTask(&message.Message{ID: "m", Role: message.Assistant}, bg)
	}
	require.Len(t, u.agentTasks, len(ids))

	// The header counts every agent, the window shows tasksWindowSize
	// rows, and the footer says how many are out of view.
	height := u.tasksAreaHeight()
	u.refreshTasksView()
	out := ansi.Strip(u.tasksView)
	assert.Contains(t, out, fmt.Sprintf("Agents · %d running", len(ids)))
	assert.Len(t, u.taskRows, tasksWindowSize)
	assert.Contains(t, out, "↓ 2 below")
	assert.NotContains(t, out, "above")
	assert.Equal(t, 1+tasksWindowSize+1, height, "header, window and footer")

	// Move the cursor onto the last task: the window follows it, the
	// footer flips to what is above, and the height holds still.
	u.taskCursor = len(ids) - 1
	assert.Equal(t, height, u.tasksAreaHeight(), "scrolling never resizes the strip")
	u.refreshTasksView()
	out = ansi.Strip(u.tasksView)
	assert.Contains(t, out, "dig a7", "the window follows the cursor onto the last task")
	assert.NotContains(t, out, "dig a1")
	assert.Contains(t, out, "↑ 2 above")
	assert.NotContains(t, out, "below")

	// Reaping the task under the cursor clamps the cursor back in range.
	u.reapAgentTask("a7")
	u.clampTaskCursor()
	assert.Equal(t, len(ids)-2, u.taskCursor)
}

func TestTaskRowShowsLiveStepElapsedAndTokens(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 120

	startedAt := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	u.agentTasks = []*agentTask{{
		toolCallID:     "a1",
		childSessionID: "child-1",
		agentType:      "fast",
		description:    "Audit the dispatch path",
		status:         subagents.StatusRunning,
		startedAt:      startedAt,
	}}
	u.runningSubagents = []workspace.RunningSubagentInfo{{
		ChildSessionID:   "child-1",
		Name:             "explore",
		StartedAt:        startedAt,
		PromptTokens:     12_000,
		CompletionTokens: 345,
	}}

	assert.True(t, u.applyTaskActivity(message.Message{
		SessionID: "child-1",
		Role:      message.Assistant,
		Parts: []message.ContentPart{message.ToolCall{
			ID: "c1", Name: "bash", Input: `{"command":"go test ./internal/agent"}`,
		}},
	}), "a tool call is the agent's current step")
	assert.False(t, u.applyTaskActivity(message.Message{
		SessionID: "child-1", Role: message.Tool,
	}), "a tool result says nothing new")
	assert.False(t, u.applyTaskActivity(message.Message{
		SessionID: "main", Role: message.Assistant,
	}), "another session's message touches no row")

	out := ansi.Strip(u.renderTasks(u.width, startedAt.Add(102*time.Second)))
	assert.Contains(t, out, "explore", "the runtime's name for the agent wins over the dispatch type")
	assert.Contains(t, out, "Audit the dispatch path")
	assert.Contains(t, out, "go test ./internal/agent", "the row shows the call in flight")
	assert.Contains(t, out, "1m 42s")
	assert.Contains(t, out, "12.3k tok")

	assert.True(t, u.applyTaskActivity(message.Message{
		SessionID: "child-1", Role: message.Assistant,
	}))
	assert.Contains(t, ansi.Strip(u.renderTasks(u.width, startedAt)), "thinking",
		"a fresh step with no call or text yet is thinking")
}

func TestTaskColumnsAlignAcrossRows(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 100

	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	u.agentTasks = []*agentTask{
		{toolCallID: "a1", agentType: "fast", description: "short", status: subagents.StatusRunning, startedAt: now.Add(-5 * time.Second)},
		{toolCallID: "a2", agentType: "research", description: "a longer title", status: subagents.StatusRunning, startedAt: now.Add(-90 * time.Second)},
	}
	lines := strings.Split(ansi.Strip(u.renderTasks(u.width, now)), "\n")
	require.Len(t, lines, 3)
	assert.Equal(t, strings.Index(lines[1], "short"), strings.Index(lines[2], "a longer title"),
		"titles start in one column whatever the type's length")
	assert.Equal(t, len(strings.TrimRight(lines[1], " ")), len(strings.TrimRight(lines[2], " ")),
		"elapsed times end in one column")
}

// activateAgentView is the test-side act of entering an agent's
// transcript: focus the strip, press enter, run the fetch the switch
// returns, and apply it.
func activateAgentView(t *testing.T, u *UI) {
	t.Helper()
	u.focusTasks()
	cmd := u.activateTaskAtCursor()
	require.NotNil(t, cmd, "activating a row returns the transcript fetch")
	applyAgentTranscript(t, u, cmd())
}

// applyAgentTranscript runs a fetched transcript through the handler,
// as Update would, and follows the switch's single retrace (which folds
// in events that raced the first snapshot and must not retrace again).
func applyAgentTranscript(t *testing.T, u *UI, msg tea.Msg) {
	t.Helper()
	tr, ok := msg.(agentTranscriptMsg)
	require.True(t, ok, "the view switch fetches the transcript")
	retrace := u.handleAgentTranscriptMsg(tr)
	if retrace == nil {
		return
	}
	tr2, ok := retrace().(agentTranscriptMsg)
	require.True(t, ok)
	require.True(t, tr2.retraced, "the retrace is marked so it stops after one round")
	assert.Nil(t, u.handleAgentTranscriptMsg(tr2))
}

// TestEnterSwitchesToAgentAndMainBack pins the strip's core gesture:
// enter on an agent row shows that agent's session in the transcript
// with a Main Agent row pinned above, and enter (or escape) on Main
// returns to the main session.
func TestEnterSwitchesToAgentAndMainBack(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	task := u.agentTaskByToolCall("a1")
	require.Equal(t, "m1$$a1", task.childSessionID)

	// Enter on the agent row: the transcript shows its session, focus
	// moves to the transcript, and the Main Agent row is the strip's
	// only row — the strip is one level deep, so the main session's
	// other dispatches stay hidden while an agent is viewed.
	activateAgentView(t, u)
	require.Equal(t, "m1$$a1", u.agentView.shown)
	require.Equal(t, uiFocusMain, u.focus, "activating a row moves focus to the transcript")
	require.Equal(t, 1, u.taskRowCount(), "only the pinned Main row shows while an agent is viewed")
	u.refreshTasksView()
	out := ansi.Strip(u.tasksView)
	assert.Contains(t, out, "Main Agent")
	assert.Contains(t, out, styles.MainAgentIcon, "the Main row carries the main glyph")
	assert.NotContains(t, out, styles.AgentIcon, "the Main row does not carry the subagent glyph")
	assert.NotContains(t, out, "dig into the git history", "main-session dispatches do not render in an agent's strip")

	// Enter on the Main row (row 0) returns to the main session and
	// drops the pinned row. The main reload also rebuilds the strip from
	// the main session's history; the stub returns none, so the strip
	// empties here.
	u.focusTasks()
	u.taskCursor = 0
	cmd := u.activateTaskAtCursor()
	require.NotNil(t, cmd)
	require.Empty(t, u.agentView.requested, "main is requested")
	applyAgentTranscript(t, u, cmd())
	require.Empty(t, u.agentView.shown)
	require.Equal(t, 0, u.taskRowCount(), "the reload rebuilds the strip from the main session's history")
}

// TestEscapeFromAgentViewReturnsToMain pins escape as the fast way out
// of an agent's transcript.
func TestEscapeFromAgentViewReturnsToMain(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}
	u.keyMap = DefaultKeyMap()

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	activateAgentView(t, u)
	require.Equal(t, "m1$$a1", u.agentView.shown)

	u.focusTasks()
	consumed, cmd := u.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.True(t, consumed)
	require.NotNil(t, cmd)
	applyAgentTranscript(t, u, cmd())
	assert.Empty(t, u.agentView.shown, "escape returns to the main session")
}

// TestSwitchBackReloadsMainTranscript pins the main leg of the view
// switch: returning to main lists the main session's messages by ID —
// an empty ID would query nothing and blank the transcript — repaints
// them, and retraces once so events racing the snapshot are not lost.
func TestSwitchBackReloadsMainTranscript(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	ws := &testWorkspace{cfg: &config.Config{}}
	u.com.Workspace = ws
	u.session = &session.Session{ID: "s1"}

	ws.messages = map[string][]message.Message{
		"s1": {
			{ID: "u1", SessionID: "s1", Role: message.User, Parts: []message.ContentPart{
				message.TextContent{Text: "the initial ask"},
			}},
		},
		"m1$$a1": {
			{ID: "c1", SessionID: "m1$$a1", Role: message.User, Parts: []message.ContentPart{
				message.TextContent{Text: "the dispatch prompt"},
			}},
		},
	}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	activateAgentView(t, u)
	require.Equal(t, "m1$$a1", u.agentView.shown)
	require.NotNil(t, u.chat.MessageItem("c1"), "the agent's transcript shows its dispatch prompt")
	assert.Nil(t, u.chat.MessageItem("u1"), "main history does not leak into the agent's view")

	// Enter on the Main row returns to main: the fetch lists the main
	// session by ID and repaints its history.
	u.focusTasks()
	u.taskCursor = 0
	cmd := u.activateTaskAtCursor()
	require.NotNil(t, cmd)
	tr := cmd().(agentTranscriptMsg)
	require.Empty(t, tr.childSessionID)
	require.Empty(t, u.agentView.requested, "main is requested")
	retrace := u.handleAgentTranscriptMsg(tr)
	require.NotNil(t, retrace, "the main swap retraces once")
	require.NotNil(t, u.chat.MessageItem("u1"), "the main transcript is reloaded, not blanked")
	assert.NotContains(t, ws.listed, "", "the fetch never lists an empty session ID")

	// The retrace folds in a message that raced the first snapshot —
	// main traffic does not paint mid-switch, so without it the gap
	// between snapshot and swap would stay missing until a reload.
	ws.messages["s1"] = append(ws.messages["s1"], message.Message{
		ID: "raced", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "landed mid-switch"},
		},
	})
	tr2 := retrace().(agentTranscriptMsg)
	require.True(t, tr2.retraced)
	assert.Nil(t, u.handleAgentTranscriptMsg(tr2), "the retrace does not retrace again")
	assert.NotNil(t, u.chat.MessageItem("raced"), "the retrace picks up events that raced the snapshot")
	assert.Empty(t, u.agentView.shown, "the switch back completes on the main session")
	assert.Equal(t, []string{"m1$$a1", "m1$$a1", "s1", "s1"}, ws.listed,
		"every fetch targets the viewed session by ID")
}

// TestActivateUnstartedAgentReports pins the edge: a dispatch that is
// still streaming has no child session yet, so activating its row
// reports instead of switching to an empty transcript.
func TestActivateUnstartedAgentReports(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task)
	task.childSessionID = ""

	u.focusTasks()
	cmd := u.activateTaskAtCursor()
	require.NotNil(t, cmd, "activating an unstarted agent reports instead of switching")
	report := cmd()
	info, ok := report.(util.InfoMsg)
	require.True(t, ok, "the report is an info message")
	assert.Contains(t, info.Msg, "not started")
	assert.Empty(t, u.agentView.shown, "nothing to switch to")
}

// TestSessionEventTitlesTaskRow pins the live path: the child session's
// generated title arrives as a session event and becomes the row's
// description, replacing the prompt excerpt.
func TestSessionEventTitlesTaskRow(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task)
	require.False(t, task.titled)

	_, _ = u.Update(pubsub.Event[session.Session]{
		Type:    pubsub.UpdatedEvent,
		Payload: session.Session{ID: task.childSessionID, Title: "Investigating parser drift"},
	})
	assert.Equal(t, "Investigating parser drift", task.description)
	assert.True(t, task.titled)

	// A later dispatch-prompt update (the step-finish message update)
	// must not overwrite the title with the excerpt again.
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	assert.Equal(t, "Investigating parser drift", task.description)
}

// TestViewedAgentIgnoresMainTraffic pins the one-session invariant of
// the chat: while an agent's session is viewed, main-session message
// events do not paint into the transcript (the main reload on
// switch-back picks them up instead).
func TestViewedAgentIgnoresMainTraffic(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.session = &session.Session{ID: "s1"}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	activateAgentView(t, u)
	require.Equal(t, "m1$$a1", u.agentView.shown)

	before := u.chat.Len()
	_, _ = u.Update(pubsub.Event[message.Message]{
		Type: pubsub.CreatedEvent,
		Payload: message.Message{ID: "main-1", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "main session reply"},
		}},
	})
	assert.Equal(t, before, u.chat.Len(), "main traffic does not paint into the agent's transcript")

	// The viewed agent's own traffic does render.
	_, _ = u.Update(pubsub.Event[message.Message]{
		Type: pubsub.CreatedEvent,
		Payload: message.Message{ID: "child-1", SessionID: "m1$$a1", Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "agent reply"},
		}},
	})
	assert.Equal(t, before+1, u.chat.Len(), "the viewed agent's messages render")
}

// TestSteerWhileViewingSendsToAgent pins the editor's routing: with an
// agent's session viewed, a submitted prompt goes to that agent, not to
// the main session.
func TestSteerWhileViewingSendsToAgent(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	ws := &testWorkspace{cfg: &config.Config{}}
	u.com.Workspace = ws
	u.session = &session.Session{ID: "s1"}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	activateAgentView(t, u)
	require.Equal(t, "m1$$a1", u.agentView.shown)

	cmd := u.steerAgent("focus on the parser")
	require.NotNil(t, cmd)
	assert.Nil(t, cmd(), "a successful steer reports nothing")
	assert.Equal(t, "m1$$a1", ws.steeredSession)
	assert.Equal(t, "focus on the parser", ws.steeredText)
}

// TestViewSwitchIsAtomicUntilPopulated pins the no-blank-swap: while the
// agent transcript is still being fetched, the old view keeps rendering
// and keeps receiving its own session's traffic; only the completed
// fetch swaps the view over.
func TestViewSwitchIsAtomicUntilPopulated(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.session = &session.Session{ID: "s1"}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	u.focusTasks()
	cmd := u.activateTaskAtCursor()
	require.NotNil(t, cmd)

	// Mid-switch: main is still shown and still paints; the agent's
	// traffic waits for the swap.
	require.Empty(t, u.agentView.shown)
	require.Equal(t, "m1$$a1", u.agentView.requested)
	_, _ = u.Update(pubsub.Event[message.Message]{
		Type: pubsub.CreatedEvent,
		Payload: message.Message{ID: "main-2", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "still main"},
		}},
	})
	mainItem := u.chat.MessageItem("main-2")
	require.NotNil(t, mainItem, "the old view keeps painting until the swap")

	// The fetch lands: the agent's transcript takes over, and the
	// retrace folds in anything that raced the first snapshot.
	tr := cmd().(agentTranscriptMsg)
	retrace := u.handleAgentTranscriptMsg(tr)
	require.Equal(t, "m1$$a1", u.agentView.shown)
	require.NotNil(t, retrace, "a child swap retraces once")
	_, _ = u.Update(pubsub.Event[message.Message]{
		Type: pubsub.CreatedEvent,
		Payload: message.Message{ID: "child-race", SessionID: "m1$$a1", Role: message.User, Parts: []message.ContentPart{
			message.TextContent{Text: "steer"},
		}},
	})
	tr2 := retrace().(agentTranscriptMsg)
	require.True(t, tr2.retraced)
	assert.Nil(t, u.handleAgentTranscriptMsg(tr2), "the retrace does not retrace again")
}

// TestWaitingCallRendersAgentsPins pins the wait form's transcript
// rendering: the agent tool's no-prompt call renders as "Waiting for N
// agents" with a live count, and its result carries the collected
// reports.
func TestWaitingCallRendersAgentsPins(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}

	for _, id := range []string{"a1", "a2"} {
		_ = u.upsertAgentTask(&message.Message{ID: "m1", Role: message.Assistant}, agentToolCall(id))
	}
	require.Equal(t, 2, u.runningAgentCount())

	// OnToolCall stores the call finished before the wait starts running;
	// a call still streaming has not shown it is a wait yet.
	wait := message.Message{ID: "m2", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "w1", Name: "agent", Input: `{}`, Finished: true},
	}}
	_ = u.updateSessionMessage(wait)

	item := u.chat.MessageItem("w1")
	require.NotNil(t, item, "the wait call renders in the transcript")
	out := ansi.Strip(waitCallRender(t, item, 80))
	assert.Contains(t, out, "Waiting for 2 agents")
	assert.NotContains(t, out, "Waiting for tool response", "the header already says the call is waiting")
	assert.Contains(t, ansi.Strip(item.Render(80)), "Waiting for 2 agents", "the collapsed row names the wait, not the bare tool")

	// The collected reports land as the call's result.
	_ = u.appendSessionMessage(message.Message{ID: "tm2", SessionID: "s1", Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "w1", Name: "agent", Content: "All waited agents finished.\n\nworker (a1): completed\n  Result:\n**found** the culprit"},
	}})
	_ = u.updateSessionMessage(wait)
	out = ansi.Strip(waitCallRender(t, u.chat.MessageItem("w1"), 80))
	assert.Contains(t, out, "Waited for agents")
	assert.Contains(t, out, "All waited agents finished.")
	assert.Contains(t, ansi.Strip(u.chat.MessageItem("w1").Render(80)), "Waited for agents")
	assert.Contains(t, out, "found the culprit", "the reports render as markdown")
	assert.NotContains(t, out, "**found**")
}

// waitCallRender renders the tool call inside whatever container holds
// it (a singleton group once folded), at the body width.
func waitCallRender(t *testing.T, item chat.MessageItem, width int) string {
	t.Helper()
	return groupedToolRender(t, item, "w1", width)
}

// groupedToolRender renders the tool call with the given ID inside the
// group that folded it, at the body width.
func groupedToolRender(t *testing.T, item chat.MessageItem, toolCallID string, width int) string {
	t.Helper()
	group, ok := item.(interface {
		ChildTool(string) chat.ToolMessageItem
	})
	require.True(t, ok, "tool calls fold into groups")
	tool := group.ChildTool(toolCallID)
	require.NotNil(t, tool)
	return tool.RawRender(width)
}

// TestStreamingDispatchShowsStripRowNotWait pins what a dispatch looks
// like while the model is still writing its prompt: a strip row with the
// prompt so far, never a "Waiting for agents" item in the transcript.
// Before the input shows its form the call shows nowhere.
func TestStreamingDispatchShowsStripRowNotWait(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}

	stream := func(input string) message.Message {
		call := message.ToolCall{ID: "d1", Name: "agent", Input: input}
		return message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{call}}
	}

	_ = u.updateSessionMessage(stream(`{`))
	assert.Nil(t, u.chat.MessageItem("d1"), "an undecided call does not render as a wait")
	assert.Empty(t, u.agentTasks, "an undecided call has no strip row yet")

	_ = u.updateSessionMessage(stream(`{"prompt":"Audit the dispatch path`))
	assert.Nil(t, u.chat.MessageItem("d1"), "a dispatch never renders in the transcript")
	require.Len(t, u.agentTasks, 1, "the strip shows the agent as soon as its prompt streams")
	assert.Contains(t, u.agentTasks[0].description, "Audit the dispatch path")
}

// TestAgentControlCallsRenderInTranscriptNotStrip pins the message and
// cancel forms of the agent tool: they act on agents already running, so
// they never add a strip row, and they render in the transcript named by
// their action with the delivery acknowledgement as the body.
func TestAgentControlCallsRenderInTranscriptNotStrip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, running, settled, ack string
	}{
		{
			name:    "message",
			input:   `{"message":"skip the tests","handles":["bg-1"]}`,
			running: "Messaging agents",
			settled: "Messaged agents",
			ack:     "Message delivered to 1 agent(s)",
		},
		{
			name:    "cancel",
			input:   `{"cancel":true,"handles":["bg-1"]}`,
			running: "Cancelling agents",
			settled: "Cancelled agents",
			ack:     "Cancelled 1 agent(s)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := newTestUI()
			u.state = uiChat
			u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
			u.session = &session.Session{ID: "s1"}

			call := message.ToolCall{ID: "c1", Name: "agent", Input: tc.input}
			assistant := message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{call}}
			_ = u.upsertAgentTask(&assistant, call)
			assert.Empty(t, u.agentTasks, "a control call is not a dispatch and gets no strip row")

			_ = u.updateSessionMessage(assistant)
			item := u.chat.MessageItem("c1")
			require.NotNil(t, item, "the control call renders in the transcript")
			assert.Contains(t, ansi.Strip(groupedToolRender(t, item, "c1", 80)), tc.running)

			_ = u.appendSessionMessage(message.Message{ID: "tm1", SessionID: "s1", Role: message.Tool, Parts: []message.ContentPart{
				message.ToolResult{ToolCallID: "c1", Name: "agent", Content: tc.ack + ": worker (bg-1)."},
			}})
			call.Finished = true
			assistant.Parts[0] = call
			_ = u.updateSessionMessage(assistant)
			out := ansi.Strip(groupedToolRender(t, u.chat.MessageItem("c1"), "c1", 80))
			assert.Contains(t, out, tc.settled)
			assert.Contains(t, out, "bg-1")
			assert.Contains(t, out, tc.ack)
		})
	}
}

// TestRunningDispatchesLiveOnlyInTheStrip pins that a dispatch shows up
// as a strip row and nowhere else: no companion entry is appended to the
// transcript, so the only thing to look at while subagents run is the
// list of the subagents themselves, each expandable to its tool calls.
func TestRunningDispatchesLiveOnlyInTheStrip(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 100

	before := u.chat.Len()
	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	_ = u.upsertAgentTask(msg, agentToolCall("a2"))
	require.Len(t, u.agentTasks, 2, "each dispatch is a strip row")
	require.True(t, u.tasksSpinning())
	assert.Equal(t, before, u.chat.Len(), "dispatches add nothing to the transcript")

	// The emitted flag flipping must not reap the running subagent.
	finished := agentToolCall("a1")
	finished.Finished = true
	_ = u.upsertAgentTask(msg, finished)
	require.NotNil(t, u.agentTaskByToolCall("a1"), "an emitted-but-unresolved dispatch keeps running")

	_ = u.resolveAgentTaskResult(message.ToolResult{ToolCallID: "a1", Name: "agent", Content: "ok"})
	_ = u.resolveAgentTaskResult(message.ToolResult{ToolCallID: "a2", Name: "agent", Content: "ok"})
	assert.Empty(t, u.agentTasks)
	assert.False(t, u.tasksSpinning())
	assert.Equal(t, before, u.chat.Len())
}

// TestStripCountsDispatchesOnly pins that the strip and the wait entry
// count only agent/research dispatches: the main agent's own tool calls
// (bash, view, ...) never create tasks, and child-session traffic (the
// subagent's own work, including its own dispatches) attaches as nested
// detail rather than new top-level rows.
func TestStripCountsDispatchesOnly(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	// One turn: two plain tool calls and one dispatch.
	msg := message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "b1", Name: "Bash", Input: `{"command":"ls"}`, Finished: true},
		message.ToolCall{ID: "v1", Name: "View", Input: `{"file_path":"a.go"}`, Finished: true},
	}}
	_ = u.updateSessionMessage(msg)
	require.Len(t, u.agentTasks, 0, "plain tool calls never count as subagents")

	msg.Parts = append(msg.Parts, message.ToolCall{ID: "a1", Name: "agent", Input: `{"prompt":"dig","blocking":true}`})
	_ = u.updateSessionMessage(msg)
	require.Len(t, u.agentTasks, 1)

	// Results for the plain tools must not reap the dispatch's task.
	toolMsg := message.Message{ID: "tm1", SessionID: "s1", Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "b1", Name: "Bash", Content: "ok"},
		message.ToolResult{ToolCallID: "v1", Name: "View", Content: "ok"},
	}}
	_ = u.appendSessionMessage(toolMsg)
	require.Len(t, u.agentTasks, 1, "plain tool results never reap subagent tasks")
}

// TestTasksViewRendersAgainstSuppliedTime pins issue #204: the elapsed
// column is computed from the frame timestamp the caller supplies, not
// from the wall clock inside the render path, so a render is a pure
// function of (width, version, now).
func TestTasksViewRendersAgainstSuppliedTime(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 120

	startedAt := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	u.agentTasks = []*agentTask{{
		toolCallID:  "a1",
		description: "audit",
		status:      subagents.StatusRunning,
		startedAt:   startedAt,
	}}

	u.refreshTasksViewAt(startedAt.Add(5 * time.Second))
	assert.Contains(t, ansi.Strip(u.tasksView), "5s", "the supplied frame time drives elapsed")

	u.refreshTasksViewAt(startedAt.Add(65 * time.Second))
	assert.Contains(t, ansi.Strip(u.tasksView), "1m 5s", "a later frame time ticks the elapsed column")
}

// TestBackgroundDispatchStaysVisible pins that a background dispatch is
// not settled by its immediate handle tool result: the subagent keeps
// running, and only the runtime's terminal event (or reconciliation
// against the running list) removes it from the strip.
func TestBackgroundDispatchStaysVisible(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 100
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	bg := agentToolCall("a1")
	bg.Input = `{"subagent_type":"researcher","prompt":"dig"}`
	_ = u.upsertAgentTask(msg, bg)

	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task)
	require.True(t, task.background)

	// The handle result must not complete the task.
	assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
		ToolCallID: "a1", Name: "agent", Content: "Started background agent",
	}))
	require.NotNil(t, u.agentTaskByToolCall("a1"), "a background dispatch outlives its handle result")
	assert.True(t, u.tasksSpinning())

	// The terminal runtime event reaps it.
	u.applyRunningSubagentInfo(childSessionInfo{
		ChildSessionID: task.childSessionID,
		Status:         subagents.StatusCompleted,
	})
	assert.Empty(t, u.agentTasks, "a finished background task leaves the strip")
}

// TestBackgroundDispatchReconcileAgainstRunningList pins the
// reconciliation path: a dispatched background task whose child session
// is absent from the authoritative running list is settled, while one
// still present stays. A dispatch that has not returned its handle yet
// is never settled this way: during a wide fan-out the strip rows
// register while the model is still streaming the message, minutes
// before fantasy executes the calls and the runtime registers the
// children, so absence from the list is expected, not terminal.
func TestBackgroundDispatchReconcileAgainstRunningList(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	for _, id := range []string{"a1", "a2"} {
		bg := agentToolCall(id)
		bg.Input = `{"prompt":"dig"}`
		_ = u.upsertAgentTask(msg, bg)
	}
	t1 := u.agentTaskByToolCall("a1")
	t2 := u.agentTaskByToolCall("a2")
	require.NotNil(t, t1)
	require.NotNil(t, t2)
	t1.childSessionID = "child-1"
	t2.childSessionID = "child-2"
	// Aged past the reconcile grace: a fetch that raced the runtime
	// Register of a just-dispatched task must not settle it, so only a
	// task that has been spinning a while may be reaped this way.
	t2.startedAt = time.Now().Add(-2 * tasksReconcileGrace)
	// The handle results mark both dispatches as started.
	assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
		ToolCallID: "a1", Name: "agent", Content: "Started background agent",
	}))
	assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
		ToolCallID: "a2", Name: "agent", Content: "Started background agent",
	}))

	// child-1 is still running; child-2 is not.
	u.reconcileBackgroundTasks([]workspace.RunningSubagentInfo{
		{ChildSessionID: "child-1"},
	})
	assert.Nil(t, u.agentTaskByToolCall("a2"), "a dispatched background task missing from the running list is reaped")
	assert.NotNil(t, u.agentTaskByToolCall("a1"), "a background task still running stays")

	// A dispatch still streaming its input (no handle result yet) is
	// left alone even when absent from the list and long past the
	// grace: its child session does not exist until fantasy executes
	// the call, which for a fan-out is only after the whole message has
	// finished streaming.
	bg := agentToolCall("a3")
	bg.Input = `{"prompt":"dig"}`
	_ = u.upsertAgentTask(msg, bg)
	t3 := u.agentTaskByToolCall("a3")
	require.NotNil(t, t3)
	t3.childSessionID = "child-3"
	t3.startedAt = time.Now().Add(-2 * tasksReconcileGrace)
	u.reconcileBackgroundTasks([]workspace.RunningSubagentInfo{
		{ChildSessionID: "child-1"},
	})
	assert.NotNil(t, u.agentTaskByToolCall("a3"), "a streaming dispatch must not be settled for absence from the running list")

	// Once its handle result lands, the same absence settles it.
	assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
		ToolCallID: "a3", Name: "agent", Content: "Started background agent",
	}))
	u.reconcileBackgroundTasks(nil)
	assert.Nil(t, u.agentTaskByToolCall("a3"), "a dispatched task absent from the running list is reaped")
}

// TestStreamingFanOutKeepsAllRows pins the wide fan-out: seven
// dispatches stream in one message and register rows as their inputs
// complete, but the child sessions do not exist until the message
// finishes. Reconcile fetches during that window used to settle every
// row older than the grace, leaving one spinner for a seven-agent
// fan-out; none of them may be reaped before their handles return.
func TestStreamingFanOutKeepsAllRows(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	msg := message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant}
	for i, id := range []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7"} {
		msg.Parts = append(msg.Parts, message.ToolCall{
			ID: id, Name: "agent",
			Input: fmt.Sprintf(`{"subagent_type":"task","prompt":"survey %d"}`, i),
		})
		_ = u.updateSessionMessage(msg)
	}
	require.Len(t, u.agentTasks, 7, "each streaming dispatch registers its row")

	// Reconcile runs while the model is still streaming: the running
	// list is empty and the first rows are far past the grace.
	for _, task := range u.agentTasks {
		task.startedAt = time.Now().Add(-2 * tasksReconcileGrace)
	}
	u.reconcileBackgroundTasks(nil)
	assert.Len(t, u.agentTasks, 7, "streaming dispatches survive reconcile before their handles return")

	// The message finishes; all seven start and their handles return.
	for _, id := range []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7"} {
		assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
			ToolCallID: id, Name: "agent", Content: "Started background agent",
		}))
	}
	require.Len(t, u.agentTasks, 7, "a handle keeps its task spinning")

	// Terminal runtime events then settle them one by one.
	for i, task := range append([]*agentTask(nil), u.agentTasks...) {
		u.applyRunningSubagentInfo(childSessionInfo{
			ChildSessionID: task.childSessionID,
			Status:         subagents.StatusCompleted,
		})
		assert.Len(t, u.agentTasks, 6-i)
	}
}

// TestFailedBackgroundDispatchKeepsRow pins that an error handle result
// settles a background dispatch - the run never started (unknown type,
// build or session failure), so no terminal event would ever arrive -
// but keeps its row and counts it in the strip header, so a failure
// cannot disappear without the user ever seeing it.
func TestFailedBackgroundDispatchKeepsRow(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 120

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	bg := agentToolCall("a1")
	bg.Input = `{"subagent_type":"nope","prompt":"dig"}`
	_ = u.upsertAgentTask(msg, bg)
	require.NotNil(t, u.agentTaskByToolCall("a1"))

	assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
		ToolCallID: "a1", Name: "agent", IsError: true, Content: "unknown subagent type",
	}))
	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task, "a failed row stays in the strip")
	assert.Equal(t, subagents.StatusFailed, task.status)
	assert.False(t, task.spinning())
	assert.False(t, u.tasksSpinning())

	u.refreshTasksView()
	out := ansi.Strip(u.tasksView)
	assert.Contains(t, out, "Agents · 1 failed", "the header counts the failure")
	assert.Contains(t, out, "failed", "the row shows its settled state")
}

// TestFailedRowDismissedWithEscape pins the failed row's dismissal: it
// stays until the user dismisses it, and escape on the focused row is
// that dismissal.
func TestFailedRowDismissedWithEscape(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.state = uiChat
	u.width = 120

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	assert.True(t, u.resolveAgentTaskResult(message.ToolResult{
		ToolCallID: "a1", Name: "agent", IsError: true, Content: "boom",
	}))
	require.NotNil(t, u.agentTaskByToolCall("a1"))

	u.focusTasks()
	consumed, _ := u.handleTaskKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	assert.True(t, consumed)
	assert.Nil(t, u.agentTaskByToolCall("a1"), "escape dismisses the failed row")
	assert.True(t, u.reapedAgentTasks.has(u.currentSessionID(), "a1"), "dismissal is remembered so the row cannot resurrect")
}

// TestStripDoesNotResurrectFinishedDispatch pins the ordering that ghosts
// the strip: fantasy delivers a step's tool results before the
// step-finish update of the assistant message, so the dispatch's task is
// reaped and then upsertAgentTask sees the same tool call again. The
// second update must not re-register the finished dispatch.
func TestStripDoesNotResurrectFinishedDispatch(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	msg := message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "a1", Name: "agent", Input: `{"prompt":"dig","blocking":true}`, Finished: true},
	}}
	_ = u.updateSessionMessage(msg)
	require.Len(t, u.agentTasks, 1)

	resultMsg := message.Message{ID: "tm1", SessionID: "s1", Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "a1", Name: "agent", Content: "found it"},
	}}
	_ = u.appendSessionMessage(resultMsg)
	require.Empty(t, u.agentTasks, "the dispatch's result reaps its task")

	// The step-finish update re-delivers the same assistant message,
	// finish part included, after the result landed.
	msg.Parts = append(msg.Parts, message.Finish{Reason: message.FinishReasonToolUse})
	_ = u.updateSessionMessage(msg)
	assert.Empty(t, u.agentTasks, "a post-result update must not resurrect the task")
	assert.False(t, u.tasksSpinning())

	// The same guard holds when the reap came from a terminal runtime
	// status instead of the tool result.
	_ = u.updateSessionMessage(message.Message{ID: "m2", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "a2", Name: "agent", Input: `{"prompt":"more"}`, Finished: true},
	}})
	require.Len(t, u.agentTasks, 1)
	u.reapAgentTask("a2")
	require.Empty(t, u.agentTasks)
	_ = u.updateSessionMessage(message.Message{ID: "m2", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "a2", Name: "agent", Input: `{"prompt":"more"}`, Finished: true},
		message.Finish{Reason: message.FinishReasonToolUse},
	}})
	assert.Empty(t, u.agentTasks, "a runtime-reaped dispatch stays gone too")

	// A fresh dispatch in a later step still registers normally.
	_ = u.updateSessionMessage(message.Message{ID: "m3", SessionID: "s1", Role: message.Assistant, Parts: []message.ContentPart{
		message.ToolCall{ID: "a3", Name: "agent", Input: `{"prompt":"next"}`, Finished: true},
	}})
	assert.Len(t, u.agentTasks, 1, "unrelated later dispatches still register")
}

// TestAgentWaitCallGetsNoStripRow pins that the waiting form of the
// agent tool -- a call with no prompt, which dispatches nothing and
// blocks until the background subagents already running report back --
// never gets a strip row of its own. It would double every row it
// waits on with a descriptionless Agent row.
func TestAgentWaitCallGetsNoStripRow(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 100

	msg := &message.Message{ID: "m1", Role: message.Assistant}

	// A background dispatch takes its row.
	_ = u.upsertAgentTask(msg, message.ToolCall{
		ID: "a1", Name: "agent",
		Input: `{"subagent_type":"fast","prompt":"read the diff"}`,
	})
	// The wait that collects it does not.
	_ = u.upsertAgentTask(msg, message.ToolCall{
		ID: "a2", Name: "agent", Input: `{}`, Finished: true,
	})

	require.Len(t, u.agentTasks, 1)
	assert.Equal(t, "read the diff", u.agentTasks[0].description)
	assert.Nil(t, u.agentTaskByToolCall("a2"))

	u.refreshTasksView()
	assert.NotContains(t, ansi.Strip(u.tasksView), "subagent")
}

// TestLoadAgentTasksSkipsWaitCalls pins the same policy on the reload
// path: a session restored from history must not resurrect the ghost row
// for a wait call that was in flight.
func TestLoadAgentTasksSkipsWaitCalls(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	msgs := []*message.Message{{
		ID:   "m1",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.ToolCall{ID: "a1", Name: "agent", Input: `{"subagent_type":"fast","prompt":"read the diff"}`},
			message.ToolCall{ID: "a2", Name: "agent", Input: `{"timeout_seconds":60}`},
		},
	}}
	u.loadAgentTasks(msgs, map[string]message.ToolResult{})

	require.Len(t, u.agentTasks, 1)
	assert.Equal(t, "a1", u.agentTasks[0].toolCallID)
}

// Switching back to the main view rebuilds the strip from the session's
// messages. A dispatch that already ran to completion and was reaped
// stays gone: it re-entered as a running ghost for a second until
// reconciliation reaped it again, which is the flicker the strip showed
// on every return from an agent's transcript.
func TestLoadAgentTasksKeepsReapedTasksGone(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	msgs := []*message.Message{
		{ID: "m1", Role: message.Assistant, Parts: []message.ContentPart{
			message.ToolCall{ID: "done1", Name: "agent", Input: `{"prompt":"finished dig"}`, Finished: true},
		}},
		{ID: "m2", Role: message.Assistant, Parts: []message.ContentPart{
			message.ToolCall{ID: "live1", Name: "agent", Input: `{"prompt":"still digging"}`, Finished: true},
		}},
	}
	toolResults := map[string]message.ToolResult{
		"done1": {ToolCallID: "done1"},
	}

	// While the turn is live both dispatches track as running, and the
	// terminal event for done1 reaps it.
	for _, msg := range msgs {
		_ = u.upsertAgentTask(msg, msg.ToolCalls()[0])
	}
	require.Len(t, u.agentTasks, 2)
	u.reapAgentTask("done1")
	require.Len(t, u.agentTasks, 1)

	// The switch back rebuilds from the same messages: done1 stays gone,
	// live1 stays on the strip.
	u.loadAgentTasks(msgs, toolResults)
	require.Len(t, u.agentTasks, 1)
	assert.Equal(t, "live1", u.agentTasks[0].toolCallID)
}

func backgroundDispatch(id string) message.ToolCall {
	return message.ToolCall{ID: id, Name: agent.AgentToolName, Input: `{"subagent_type":"task","prompt":"dig"}`, Finished: true}
}

func jobsResult(t *testing.T, toolCallID, name, handle string, status subagents.RunStatus) message.ToolResult {
	t.Helper()
	metadata, err := json.Marshal(agent.BackgroundJobs{Jobs: []agent.BackgroundJob{{Handle: handle, Status: status}}})
	require.NoError(t, err)
	return message.ToolResult{ToolCallID: toolCallID, Name: name, Metadata: string(metadata)}
}

func toolResultMessage(id string, createdAt int64, results ...message.ToolResult) message.Message {
	parts := make([]message.ContentPart, 0, len(results))
	for _, result := range results {
		parts = append(parts, result)
	}
	return message.Message{ID: id, SessionID: "s1", Role: message.Tool, CreatedAt: createdAt, Parts: parts}
}

func cancelledRunTranscript(t *testing.T) []message.Message {
	t.Helper()
	return []message.Message{
		{ID: "m1", SessionID: "s1", Role: message.Assistant, CreatedAt: 100, Parts: []message.ContentPart{
			backgroundDispatch("a1"), backgroundDispatch("a2"), backgroundDispatch("a3"),
		}},
		toolResultMessage("t1", 101,
			jobsResult(t, "a1", agent.AgentToolName, "bg-1", subagents.StatusRunning),
			jobsResult(t, "a2", agent.AgentToolName, "bg-2", subagents.StatusRunning),
			jobsResult(t, "a3", agent.AgentToolName, "bg-3", subagents.StatusRunning),
		),
		{ID: "m2", SessionID: "s1", Role: message.Assistant, CreatedAt: 200, Parts: []message.ContentPart{
			message.ToolCall{ID: "w1", Name: toolname.Wait, Input: `{"wait_for":["bg-1"]}`, Finished: true},
		}},
		toolResultMessage("t2", 201, jobsResult(t, "w1", toolname.Wait, "bg-1", subagents.StatusCompleted)),
		{ID: "m3", SessionID: "s1", Role: message.Assistant, CreatedAt: 300, Parts: []message.ContentPart{
			message.ToolCall{ID: "c1", Name: agent.AgentToolName, Input: `{"cancel":true,"handles":["bg-2"]}`, Finished: true},
		}},
		toolResultMessage("t3", 301, jobsResult(t, "c1", agent.AgentToolName, "bg-2", subagents.StatusCancelled)),
		{ID: "m4", SessionID: "s1", Role: message.Assistant, CreatedAt: 400, Parts: []message.ContentPart{
			message.ToolCall{ID: "w2", Name: toolname.Wait, Input: `{"wait_for":["bg-2"]}`, Finished: true},
		}},
		toolResultMessage("t4", 401, jobsResult(t, "w2", toolname.Wait, "bg-2", subagents.StatusCancelled)),
	}
}

func TestLoadAgentTasksSettlesReportedBackgroundRuns(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	loadTranscriptTasks(u, cancelledRunTranscript(t))

	assert.Nil(t, u.agentTaskByToolCall("a1"), "a run the wait collected as completed leaves the strip")
	cancelled := u.agentTaskByToolCall("a2")
	require.NotNil(t, cancelled, "a cancelled run keeps its row so it can be resumed")
	assert.Equal(t, subagents.StatusCancelled, cancelled.status)
	assert.Equal(t, time.Unix(401, 0), cancelled.endedAt)
	running := u.agentTaskByToolCall("a3")
	require.NotNil(t, running)
	assert.Equal(t, subagents.StatusRunning, running.status)
	assert.Equal(t, 1, u.runningAgentCount())
}

func loadTranscriptTasks(u *UI, msgs []message.Message) {
	msgPtrs := make([]*message.Message, len(msgs))
	for i := range msgs {
		msgPtrs[i] = &msgs[i]
	}
	u.loadAgentTasks(msgPtrs, chat.BuildToolResultMap(msgPtrs))
}

func dispatchTranscript(t *testing.T, finish message.FinishReason, status subagents.RunStatus) []message.Message {
	t.Helper()
	return []message.Message{
		{ID: "m1", SessionID: "s1", Role: message.Assistant, CreatedAt: 100, Parts: []message.ContentPart{
			backgroundDispatch("a1"), message.Finish{Reason: finish},
		}},
		toolResultMessage("t1", 101, jobsResult(t, "a1", agent.AgentToolName, "bg-1", status)),
	}
}

func TestRebuildKeepsARunTheStripSettled(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}

	msgs := dispatchTranscript(t, message.FinishReasonToolUse, subagents.StatusRunning)
	loadTranscriptTasks(u, msgs)
	child := u.childSessionIDFor("m1", "a1")
	u.applyRunningSubagentInfo(childSessionInfo{ChildSessionID: child, Status: subagents.StatusCancelled})
	require.Equal(t, subagents.StatusCancelled, u.agentTaskByToolCall("a1").status)

	loadTranscriptTasks(u, msgs)
	u.reconcileBackgroundTasks(nil)

	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task, "a cancel nothing collected keeps its row across a rebuild")
	assert.Equal(t, subagents.StatusCancelled, task.status)
}

func TestRunningListSettlesAStoppedRunInsteadOfReapingIt(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}

	loadTranscriptTasks(u, dispatchTranscript(t, message.FinishReasonToolUse, subagents.StatusRunning))
	require.Equal(t, subagents.StatusRunning, u.agentTaskByToolCall("a1").status)

	u.handleTaskMsg(runningSubagentsMsg{forSession: "s1", list: []workspace.RunningSubagentInfo{
		{ChildSessionID: u.childSessionIDFor("m1", "a1"), Status: subagents.StatusCancelled},
	}})

	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task, "a run the list reports cancelled keeps its row")
	assert.Equal(t, subagents.StatusCancelled, task.status)
}

func TestStoppedTurnKeepsItsReportedRuns(t *testing.T) {
	t.Parallel()
	for _, finish := range []message.FinishReason{message.FinishReasonCanceled, message.FinishReasonInterrupted} {
		for _, status := range []subagents.RunStatus{subagents.StatusRunning, subagents.StatusCompleted, subagents.StatusCancelled} {
			t.Run(string(finish)+"/"+string(status), func(t *testing.T) {
				t.Parallel()
				u := newTestUI()
				u.state = uiChat
				u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

				loadTranscriptTasks(u, dispatchTranscript(t, finish, status))

				task := u.agentTaskByToolCall("a1")
				if !status.IsResumable() {
					assert.Nil(t, task, "a %s run of a stopped turn is left to the running list", status)
					return
				}
				require.NotNil(t, task, "a run its stopped turn reported %s keeps a row to resume from", status)
				assert.Equal(t, status, task.status)
			})
		}
	}
}

func TestSwitchBackToMainTicksTheTaskSpinner(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1"}

	for _, retraced := range []bool{false, true} {
		cmd := u.handleAgentTranscriptMsg(agentTranscriptMsg{forSession: "s1", msgs: cancelledRunTranscript(t), retraced: retraced})
		require.NotNil(t, cmd)
		require.Equal(t, 1, u.runningAgentCount())
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			require.Len(t, batch, 2)
			msg = batch[0]()
		}
		assert.IsType(t, spinner.TickMsg{}, msg, "retraced=%v", retraced)
	}
}

// runningJob builds a feed entry for a job in the given state.
func runningJob(id, command string, state agent.JobState, elapsed time.Duration) workspace.RunningJobInfo {
	return workspace.RunningJobInfo{
		ID:        id,
		Command:   command,
		State:     state,
		StartedAt: time.Now().Add(-elapsed),
		Elapsed:   elapsed,
	}
}

// TestBackgroundJobRowTracksTheJob pins a background job's strip row:
// the feed gives it a row while it runs, the row names the command and
// its elapsed time, and the terminal state reaps it.
func TestBackgroundJobRowTracksTheJob(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.session = &session.Session{ID: "s1"}
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	_, _ = u.Update(runningJobsMsg{forSession: "s1", list: []workspace.RunningJobInfo{
		runningJob("job-1", "go test ./...", agent.JobRunning, 12*time.Second),
	}})

	require.True(t, u.tasksSpinning(), "a running job keeps the strip alive")
	u.refreshTasksView()
	out := ansi.Strip(u.tasksView)
	assert.Contains(t, out, "Jobs · 1 running", "a strip of jobs alone counts them as jobs")
	assert.Contains(t, out, " job ", "the row names its kind in the type column")
	assert.Contains(t, out, "go test ./...")
	assert.Contains(t, out, "12s")
	assert.Contains(t, out, styles.JobIcon, "a job row carries its own glyph")
	assert.NotContains(t, out, styles.AgentIcon)
	require.Len(t, u.taskRows, 1)

	// A job is not a session: activating its row switches nothing.
	require.Nil(t, u.activateTaskAtCursor())
	assert.Empty(t, u.agentView.requested)

	// The job ends: the feed's terminal state reaps the row.
	_, _ = u.Update(runningJobsMsg{forSession: "s1", list: []workspace.RunningJobInfo{
		runningJob("job-1", "go test ./...", agent.JobExited, 90*time.Second),
	}})
	assert.Empty(t, u.jobTasks, "a finished job leaves the strip")
	assert.False(t, u.tasksSpinning())
	assert.Equal(t, 0, u.tasksAreaHeight())
}

// TestJobsAndAgentsShareTheStrip pins the row order: dispatches first,
// then jobs, and a stale feed for another session is discarded.
func TestJobsAndAgentsShareTheStrip(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.session = &session.Session{ID: "s1"}

	msg := &message.Message{ID: "m1", Role: message.Assistant}
	_ = u.upsertAgentTask(msg, agentToolCall("a1"))
	u.applyRunningJobs([]workspace.RunningJobInfo{
		runningJob("job-1", "make watch", agent.JobRunning, time.Second),
	})

	require.Equal(t, 2, u.taskRowCount())
	require.NotNil(t, u.taskRowAt(0).task)
	require.NotNil(t, u.taskRowAt(1).job)
	assert.Equal(t, "job:job-1", u.taskRowAt(1).key())

	_, _ = u.Update(runningJobsMsg{forSession: "other", list: nil})
	assert.Len(t, u.jobTasks, 1, "a fetch scoped to another session is discarded")
}

// TestJobRowReconcileBackstop pins that a running job is polled until it
// ends: nothing pushes a job's terminal state, so the spinner tick's
// reconcile is the only thing that reaps the row.
func TestJobRowReconcileBackstop(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.session = &session.Session{ID: "s1"}
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}, jobs: []workspace.RunningJobInfo{
		runningJob("job-1", "make watch", agent.JobRunning, time.Second),
	}}
	u.applyRunningJobs(u.com.Workspace.RunningJobs("s1"))

	require.Nil(t, u.maybeReconcileSpinningTasks(), "the first tick only arms the clock")

	u.lastTasksReconcile = time.Now().Add(-tasksReconcileInterval)
	cmd := u.maybeReconcileSpinningTasks()
	require.NotNil(t, cmd)
	msg, ok := cmd().(runningJobsMsg)
	require.True(t, ok, "the backstop refreshes the job feed")
	assert.Equal(t, "s1", msg.forSession)
	assert.Len(t, msg.list, 1)
}

// TestJobStartedRecognizesOnlyJobStarts pins the row trigger: the shell
// result that starts a job, and no other tool result, asks for a feed
// refresh.
func TestJobStartedRecognizesOnlyJobStarts(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		tr   message.ToolResult
		want bool
	}{
		{"job start", message.ToolResult{Metadata: `{"background":true,"job_id":"job-1"}`}, true},
		{"foreground shell", message.ToolResult{Metadata: `{"background":false,"job_id":""}`}, false},
		{"background without a job id", message.ToolResult{Metadata: `{"background":true}`}, false},
		{"other tool", message.ToolResult{Metadata: `{"additions":1}`}, false},
		{"no metadata", message.ToolResult{}, false},
		{"broken metadata", message.ToolResult{Metadata: `{"background":`}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, jobStarted(tt.tr))
		})
	}
}

// TestSessionSwitchLeavesVanishedTaskStrip is the regression test for
// focus stranded on the background tasks strip: switching from a session
// whose strip held focus to one without tasks empties the strip, and the
// editor must take focus back with a live caret instead of the next key
// being spent leaving a strip that is no longer drawn.
func TestSessionSwitchLeavesVanishedTaskStrip(t *testing.T) {
	pinTTLs(t)

	u := newBusyUI(&countingWorkspace{ready: true})
	_ = u.upsertAgentTask(&message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant}, agentToolCall("a1"))
	u.focusTasks()
	require.Equal(t, uiFocusTasks, u.focus)
	u.textarea.Blur()

	u.sessionLoadRequested = "s2"
	u.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})

	require.Empty(t, u.agentTasks)
	require.Equal(t, uiFocusEditor, u.focus, "focus leaves the vanished strip")
	require.True(t, u.textarea.Focused(), "the editor takes the keyboard back")
}

// TestDismissedRowStaysGoneAcrossSessionSwitches pins that a dismissal
// outlives a visit to another session: the running list keeps reporting
// a settled run until the user dismisses its row, so a dismissal that a
// reap in another session forgot brought the row back on return.
func TestDismissedRowStaysGoneAcrossSessionSwitches(t *testing.T) {
	t.Parallel()

	for _, status := range []subagents.RunStatus{
		subagents.StatusCancelled,
		subagents.StatusFailed,
		subagents.StatusInterrupted,
	} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			u := newTestUI()
			u.state = uiChat
			u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

			u.session = &session.Session{ID: "s1"}
			settled := childSessionInfo{ChildSessionID: u.childSessionIDFor("m1", "a1"), Name: "fast", Status: status}
			u.applyRunningSubagentInfo(settled)
			require.NotNil(t, u.agentTaskByToolCall("a1"))
			_ = u.dismissFinishedTasks()

			u.session = &session.Session{ID: "s2"}
			u.resetTasks()
			u.applyRunningSubagentInfo(childSessionInfo{ChildSessionID: u.childSessionIDFor("m2", "b1"), Name: "fast", Status: status})
			_ = u.dismissFinishedTasks()

			u.session = &session.Session{ID: "s1"}
			u.resetTasks()
			u.applyRunningSubagentInfo(settled)
			assert.Nil(t, u.agentTaskByToolCall("a1"), "the row dismissed in s1 stays gone after a visit to s2")
		})
	}
}

// TestInterruptedAgentKeepsItsRow pins the strip contract for a run that
// stopped without finishing: the runtime entry registers a row even though
// the session's history holds no live dispatch for it, its status reads
// interrupted, and the backstop reconciliation (which reaps anything not
// running) leaves it alone because it can be resumed.
func TestInterruptedAgentKeepsItsRow(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.state = uiChat
	u.width = 120
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "parent"}

	child := u.childSessionIDFor("m1", "a1")
	u.applyRunningSubagentInfo(childSessionInfo{
		ChildSessionID: child,
		Name:           "fast",
		Status:         subagents.StatusInterrupted,
	})

	task := u.agentTaskByToolCall("a1")
	require.NotNil(t, task, "an interrupted run needs a row to be reachable from")
	assert.Equal(t, child, task.childSessionID)
	assert.Equal(t, subagents.StatusInterrupted, task.status)
	assert.False(t, task.spinning(), "nothing is running for it")

	u.reconcileBackgroundTasks(nil)
	require.NotNil(t, u.agentTaskByToolCall("a1"),
		"reconciliation reaps running work that vanished, not work that can be resumed")

	out := ansi.Strip(u.renderTasks(u.width, time.Now()))
	assert.Contains(t, out, "1 interrupted")
}

func TestDismissedInterruptedRowStaysGoneUntilResumed(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "parent"}

	child := u.childSessionIDFor("m1", "a1")
	interrupted := childSessionInfo{ChildSessionID: child, Name: "fast", Status: subagents.StatusInterrupted}
	u.applyRunningSubagentInfo(interrupted)
	require.NotNil(t, u.agentTaskByToolCall("a1"))

	_ = u.dismissFinishedTasks()
	u.applyRunningSubagentInfo(interrupted)
	assert.Nil(t, u.agentTaskByToolCall("a1"), "a refresh of the running list does not bring back a dismissed row")

	u.applyRunningSubagentInfo(childSessionInfo{ChildSessionID: child, Name: "fast", Status: subagents.StatusRunning})
	resumed := u.agentTaskByToolCall("a1")
	require.NotNil(t, resumed, "a dismissed run that runs again gets its row back")
	assert.Equal(t, subagents.StatusRunning, resumed.status)
	assert.False(t, u.reapedAgentTasks.has("parent", "a1"))
}

// TestResumeKeyContinuesTheInterruptedAgent pins the strip's resume key:
// on an interrupted row it asks the workspace to continue that agent in
// its own session, and on any other row it does nothing.
func TestResumeKeyContinuesTheInterruptedAgent(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.state = uiChat
	u.width = 120
	ws := &testWorkspace{cfg: &config.Config{}}
	u.com.Workspace = ws
	u.session = &session.Session{ID: "parent"}
	u.keyMap = DefaultKeyMap()

	child := u.childSessionIDFor("m1", "a1")
	u.applyRunningSubagentInfo(childSessionInfo{
		ChildSessionID: child,
		Name:           "fast",
		Status:         subagents.StatusInterrupted,
	})
	u.focusTasks()
	require.Equal(t, 0, u.taskCursor)

	consumed, cmd := u.handleTaskKey(tea.KeyPressMsg{Code: 'r', Text: "r"})
	require.True(t, consumed)
	require.NotNil(t, cmd)
	cmd()
	assert.Equal(t, child, ws.resumedSession)

	// A running row has nothing to resume.
	ws.resumedSession = ""
	u.agentTasks[0].status = subagents.StatusRunning
	_, cmd = u.handleTaskKey(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if cmd != nil {
		cmd()
	}
	assert.Empty(t, ws.resumedSession)
}

// TestTasksStripRendersSevenBitOnly is #212 and #237 for the background
// tasks strip: with the ASCII display installed on the styles the model
// was built from, the header's separator, the row icons, the footer's
// arrows and the truncation marker are all 7-bit, so no rune the strip
// draws needs a font the terminal lacks.
func TestTasksStripRendersSevenBitOnly(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.state = uiChat
	u.width = 60
	u.com.Styles.SetDisplay(styles.Display{Icons: config.IconSetASCII})

	ids := []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7"}
	for _, id := range ids {
		bg := agentToolCall(id)
		bg.Input = fmt.Sprintf(`{"prompt":"dig %s into a long prompt worth truncating %s"}`, id, id)
		_ = u.upsertAgentTask(&message.Message{ID: "m", Role: message.Assistant}, bg)
	}
	u.taskCursor = len(ids) - 1
	u.refreshTasksView()

	out := ansi.Strip(u.tasksView)
	require.Contains(t, out, "Agents | 7 running", "the header uses the ASCII separator")
	require.Contains(t, out, "^ 2 above", "the footer uses the ASCII up arrow")
	for line := range strings.SplitSeq(out, "\n") {
		for _, r := range line {
			require.Less(t, r, rune(0x80), "the tasks strip renders %q on an ASCII display: %q", r, line)
		}
	}
}
