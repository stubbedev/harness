package model

import (
	"encoding/json"
	"fmt"
	"image"
	"strings"
	"time"

	"github.com/stubbedev/harness/internal/session"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/agent"
	agenttools "github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/toolname"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/ui/util"
	"github.com/stubbedev/harness/internal/workspace"
)

// agentTask tracks one subagent run for the background tasks strip.
// Subagents do not render in the transcript; this is their holder, and
// the transcript shows their session when the row is activated.
type agentTask struct {
	toolCallID     string
	childSessionID string
	description    string
	// agentType is the subagent the dispatch runs (fast, task,
	// research...), shown until the runtime names the agent itself.
	agentType string
	// activity is what the agent is doing right now, read from its
	// session's latest assistant message: the call it is making, or
	// thinking or writing. Empty until the agent's first step.
	activity  string
	status    subagents.RunStatus
	startedAt time.Time
	// endedAt is when the run reached a terminal state. A settled row
	// that stays in the strip (a failure) freezes its elapsed time
	// against it instead of growing with the clock.
	endedAt    time.Time
	background bool
	dispatched bool
	// titled marks a description that came from the child session's
	// generated title rather than the dispatch-prompt excerpt, so a
	// later message update cannot overwrite it with the excerpt again.
	titled bool
}

// jobTask is one background shell job in the tasks strip. A job is not
// a session, so unlike an agent row it is a status viewer: it shows the
// command and how long it has been running, and activating it does
// nothing.
type jobTask struct {
	id      string
	command string
	elapsed time.Duration
}

// taskRow maps a rendered strip row to its task for click handling.
type taskRow struct {
	yStart, yEnd int
	key          string
}

// taskRowRef is one row of the tasks strip: the pinned Main row, a
// sub-agent dispatch, or a background job.
type taskRowRef struct {
	isMain bool
	task   *agentTask
	job    *jobTask
}

// key identifies a row across reaps and reorders, since reaping an
// earlier row shifts every index after it. Agent tool-call ids and job
// ids come from separate spaces, so the kind is part of the key. The
// pinned Main row never moves and has no key.
func (r taskRowRef) key() string {
	switch {
	case r.isMain:
		return ""
	case r.task != nil:
		return "agent:" + r.task.toolCallID
	case r.job != nil:
		return "job:" + r.job.id
	}
	return ""
}

// spinning reports whether the run is still in flight.
func (t *agentTask) spinning() bool {
	return t.status == subagents.StatusRunning || t.status == subagents.StatusRetrying
}

// agentTaskByToolCall returns the task for a parent-session agent tool
// call, or nil.
func (m *UI) agentTaskByToolCall(toolCallID string) *agentTask {
	for _, t := range m.agentTasks {
		if t.toolCallID == toolCallID {
			return t
		}
	}
	return nil
}

// upsertAgentTask registers or updates the task for an agent tool call
// seen in a parent-session assistant message. A call whose Finished
// flag flips only means the model finished emitting it — the subagent
// keeps running until its result or a terminal RuntimeEvent lands, so
// neither flag reaps here.
func (m *UI) upsertAgentTask(msg *message.Message, tc message.ToolCall) tea.Cmd {
	// A settled dispatch stays gone: the step-finish update of the
	// assistant message publishes after its tool results, so this call
	// runs again for an already-reaped task and would resurrect it as a
	// forever-running ghost.
	if m.reapedAgentTasks.has(m.currentSessionID(), tc.ID) {
		return nil
	}

	params, kind, decided := agent.DecodeAgentCall(tc)
	if tc.Name == agent.AgentToolName && (!decided || kind != agent.AgentCallDispatch) {
		return nil
	}

	task := m.agentTaskByToolCall(tc.ID)
	if task == nil {
		task = &agentTask{
			toolCallID:  tc.ID,
			status:      subagents.StatusRunning,
			startedAt:   time.Now(),
			description: m.promptExcerpt(params.Prompt),
		}
		m.agentTasks = append(m.agentTasks, task)
	}
	task.background = !params.Blocking
	task.agentType = dispatchAgentType(tc, params)
	if !task.titled {
		task.description = m.promptExcerpt(params.Prompt)
	}
	task.childSessionID = m.childSessionIDFor(msg.ID, tc.ID)
	m.updateLayoutAndSize()
	return m.tickTaskSpinner()
}

// resolveAgentTaskResult records a parent-session tool result against its
// task and reports whether the tool call belonged to one. A successful
// result means the subagent finished, so the task is reaped: the strip is
// a viewer for ongoing work only. A failure keeps its row until the user
// dismisses it, so the run leaves a trace instead of vanishing.
func (m *UI) resolveAgentTaskResult(tr message.ToolResult) bool {
	task := m.agentTaskByToolCall(tr.ToolCallID)
	if task == nil {
		return false
	}
	// A background dispatch's tool result is only the start handle — the
	// subagent has not returned yet. Keep it spinning; a terminal
	// RuntimeEvent (or reconciliation against the running list) reaps it.
	// An error result is different: the dispatch never started (unknown
	// type, build or session failure), so it is the run's terminal
	// signal and settles the task. Without this an unstarted background
	// dispatch would spin forever — it never registers with the runtime,
	// so no terminal event can ever arrive.
	task.dispatched = true
	if tr.IsError {
		task.status = subagents.StatusFailed
		task.endedAt = time.Now()
		return true
	}
	if task.background {
		return true
	}
	task.status = subagents.StatusCompleted
	task.endedAt = time.Now()
	m.reapAgentTask(tr.ToolCallID)
	return true
}

// dismissFinishedTasks drops every settled row. A run that ended without
// completing keeps its row until it is acknowledged, and acknowledging
// several of them should not mean walking the strip.
func (m *UI) dismissFinishedTasks() tea.Cmd {
	settled := make([]string, 0, len(m.agentTasks))
	for _, task := range m.agentTasks {
		if !task.status.IsLive() {
			settled = append(settled, task.toolCallID)
		}
	}
	if len(settled) == 0 {
		return util.ReportInfo("Nothing finished to dismiss")
	}
	for _, toolCallID := range settled {
		m.reapAgentTask(toolCallID)
	}
	m.updateLayoutAndSize()
	return m.leaveVanishedTasks()
}

// reapAgentTask removes a finished task from the strip and marks the
// dispatch as settled so late assistant-message updates for the same
// tool call cannot re-register it. Focus on a strip the reap empties
// is handed back by leaveVanishedTasks.
func (m *UI) reapAgentTask(toolCallID string) {
	m.reapedAgentTasks.add(m.currentSessionID(), toolCallID)
	for i, t := range m.agentTasks {
		if t.toolCallID == toolCallID {
			m.agentTasks = append(m.agentTasks[:i], m.agentTasks[i+1:]...)
			break
		}
	}
	m.clampTaskCursor()
}

// reapedDispatches is the set of reaped dispatch tool call IDs of one
// session. The resurrection it guards against happens within a session:
// late updates of its own assistant messages, and the strip rebuilding
// from its history on every switch between its transcript and an
// agent's. Another session's dispatches never reach its strip, so
// recording a reap for a different session than the set holds starts
// the set over, which bounds it by one session's dispatches instead of
// every dispatch the process has seen. A session loaded afresh needs no
// carried-over entries: its old dispatches are past tasksReconcileGrace,
// so the running list it fetches settles them at once.
type reapedDispatches struct {
	sessionID   string
	toolCallIDs map[string]struct{}
}

// add records a reaped dispatch of sessionID.
func (r *reapedDispatches) add(sessionID, toolCallID string) {
	if r.toolCallIDs == nil || r.sessionID != sessionID {
		r.sessionID = sessionID
		r.toolCallIDs = make(map[string]struct{})
	}
	r.toolCallIDs[toolCallID] = struct{}{}
}

// forget drops a reaped dispatch of sessionID whose run is live again.
func (r *reapedDispatches) forget(sessionID, toolCallID string) {
	if r.sessionID == sessionID {
		delete(r.toolCallIDs, toolCallID)
	}
}

// has reports whether the dispatch of sessionID was reaped.
func (r *reapedDispatches) has(sessionID, toolCallID string) bool {
	if r.sessionID != sessionID {
		return false
	}
	_, ok := r.toolCallIDs[toolCallID]
	return ok
}

// leaveVanishedTasks hands focus to the editor when the background tasks
// strip holding it is gone, whatever removed it: the last task reaped, a
// session switch resetting the strip, or a state without a transcript.
// Otherwise the caret would vanish with the strip (Draw only draws a
// cursor for the editor), the hints would describe a dead surface and the
// next key would be spent leaving it. It returns the command that
// restarts the caret's blink cycle.
func (m *UI) leaveVanishedTasks() tea.Cmd {
	if m.focus != uiFocusTasks || m.state == uiChat && m.taskRowCount() > 0 {
		return nil
	}
	return m.focusEditor()
}

// childSessionIDFor derives the sub-session ID behind a dispatch. Empty
// when no workspace is wired (unit tests); the task then learns the ID
// from runtime events instead.
func (m *UI) childSessionIDFor(msgID, toolCallID string) string {
	if m.com == nil || m.com.Workspace == nil {
		return ""
	}
	return session.AgentToolSessionID(msgID, toolCallID)
}

// tasksSpinning reports whether the strip holds work still in flight.
// A running job counts: it keeps the spinner ticking so the backstop
// below keeps reaping job rows whose finish nothing else announces.
func (m *UI) tasksSpinning() bool {
	return m.runningAgentCount() > 0 || len(m.jobTasks) > 0
}

func (m *UI) tickTaskSpinner() tea.Cmd {
	if !m.tasksSpinning() {
		return nil
	}
	return m.taskSpinner.Tick
}

// runningAgentCount is how many tracked tasks are still running. One
// source for the historical dispatcher wait's "Waiting for N agents"
// header (via itemEnv) and the strip's spinning state. A built-in wait
// call names its own targets from its input, so it needs no count.
func (m *UI) runningAgentCount() int {
	n := 0
	for _, t := range m.agentTasks {
		if t.spinning() {
			n++
		}
	}
	return n
}

// resetTasks drops task state on session switches: the strip shows the
// viewed session's own work, and jobs and dispatches both belong to the
// session being left.
func (m *UI) resetTasks() {
	m.agentTasks = nil
	m.jobTasks = nil
	m.lastTaskFocusKey = ""
	m.taskRows = nil
}

// loadAgentTasks rebuilds the task list from a session's persisted
// messages. The strip shows ongoing work and runs that can be resumed:
// finished dispatches are skipped, and unfinished ones count as running
// only while the session is actually busy (a session killed mid-generation
// would otherwise leave a ghost spinner, mirroring the chat's ghost-spinner
// guard). A row the strip already settled is the last known status of its
// run, which the transcript may not record (a cancel nothing collected), so
// a rebuild of the same session keeps it as it stands.
func (m *UI) loadAgentTasks(msgs []*message.Message, toolResults map[string]message.ToolResult) {
	settledRows := m.settledAgentTasks()
	m.resetTasks()
	busy := m.isAgentBusy()
	reported := reportBackgroundRuns(msgs)
	for _, msg := range msgs {
		if msg.Role != message.Assistant {
			continue
		}
		for _, tc := range msg.ToolCalls() {
			if !chat.IsSubagentTool(tc.Name) {
				continue
			}
			// A dispatch that already ran to completion stays gone. The
			// strip rebuilds here on every switch back to a session's
			// transcript, and a reaped background dispatch passes the
			// blocking-dispatch skip below - its result is just the start
			// handle - so without this it re-entered as a running ghost
			// for the second or so until reconciliation reaped it again.
			if m.reapedAgentTasks.has(m.currentSessionID(), tc.ID) {
				continue
			}
			if task, ok := settledRows[tc.ID]; ok {
				m.agentTasks = append(m.agentTasks, task)
				continue
			}
			params, kind, decided := agent.DecodeAgentCall(tc)
			if tc.Name == agent.AgentToolName && (!decided || kind != agent.AgentCallDispatch) {
				continue
			}
			result, hasResult := toolResults[tc.ID]
			task := &agentTask{
				toolCallID:     tc.ID,
				startedAt:      time.Unix(msg.CreatedAt, 0),
				status:         subagents.StatusRunning,
				background:     !params.Blocking,
				dispatched:     hasResult,
				description:    m.promptExcerpt(params.Prompt),
				agentType:      dispatchAgentType(tc, params),
				childSessionID: m.childSessionIDFor(msg.ID, tc.ID),
			}
			// A dispatch whose result is an error never ran, and its row is
			// kept until dismissed: rebuilding the strip must keep that trace
			// in place instead of showing the run as still under way.
			if hasResult && result.IsError {
				task.status = subagents.StatusFailed
				task.endedAt = task.startedAt
				m.agentTasks = append(m.agentTasks, task)
				continue
			}
			// The run's reported status outranks the message it was
			// dispatched from: a cancel or interrupt of the parent turn is
			// what stops its background runs, so they settle inside a
			// stopped message and keep their row to be resumed from.
			if run, settled := reported.settled(result); settled {
				if !run.status.IsResumable() {
					continue
				}
				task.status = run.status
				task.endedAt = run.reportedAt
				m.agentTasks = append(m.agentTasks, task)
				continue
			}
			stopped := msg.FinishReason() == message.FinishReasonCanceled ||
				msg.FinishReason() == message.FinishReasonInterrupted
			// A set Finished flag only means the model finished emitting
			// the call; the subagent runs until a result lands. Skip only
			// blocking dispatches that settled, or that cannot be running
			// because the session is idle. A background dispatch (the
			// default) is excepted on both counts: its tool result is just
			// the start handle and it runs independently of the parent's
			// busy state; the running list reconciles it instead.
			if stopped || (params.Blocking && (hasResult || !busy)) {
				continue
			}
			m.agentTasks = append(m.agentTasks, task)
		}
	}
	m.clampTaskCursor()
}

// settledAgentTasks indexes the strip's settled rows by dispatch.
func (m *UI) settledAgentTasks() map[string]*agentTask {
	settled := make(map[string]*agentTask, len(m.agentTasks))
	for _, task := range m.agentTasks {
		if !task.status.IsLive() {
			settled[task.toolCallID] = task
		}
	}
	return settled
}

type reportedRun struct {
	status     subagents.RunStatus
	reportedAt time.Time
}

type reportedRuns map[string]reportedRun

func reportBackgroundRuns(msgs []*message.Message) reportedRuns {
	runs := make(reportedRuns)
	for _, msg := range msgs {
		if msg.Role != message.Tool {
			continue
		}
		for _, tr := range msg.ToolResults() {
			if !chat.IsSubagentTool(tr.Name) && tr.Name != toolname.Wait {
				continue
			}
			for _, job := range backgroundJobs(tr).Jobs {
				runs[job.Handle] = reportedRun{status: job.Status, reportedAt: time.Unix(msg.CreatedAt, 0)}
			}
		}
	}
	return runs
}

func (r reportedRuns) settled(dispatch message.ToolResult) (reportedRun, bool) {
	for _, job := range backgroundJobs(dispatch).Jobs {
		if run, ok := r[job.Handle]; ok && run.status.IsTerminal() {
			return run, true
		}
	}
	return reportedRun{}, false
}

func backgroundJobs(tr message.ToolResult) agent.BackgroundJobs {
	var jobs agent.BackgroundJobs
	if tr.Metadata == "" || json.Unmarshal([]byte(tr.Metadata), &jobs) != nil {
		return agent.BackgroundJobs{}
	}
	return jobs
}

// marks is the glyph vocabulary the strip draws with. The display rides
// the styles the model was built from (see [styles.Styles.SetDisplay]);
// a model built without them in a test draws the default vocabulary.
func (m *UI) marks() styles.Icons {
	if m.com == nil || m.com.Styles == nil {
		return styles.Display{}.Marks()
	}
	return m.com.Styles.Display.Marks()
}

// promptExcerpt builds a strip row's fallback description: the first
// line of the dispatch prompt, ellipsized. The child session's generated
// title replaces it once it lands (applyTaskTitle).
func (m *UI) promptExcerpt(prompt string) string {
	const max = 64
	line := strings.TrimSpace(chat.FirstLine(prompt))
	return ansi.Truncate(line, max, m.marks().Truncation)
}

// applyTaskTitle adopts a child session's generated title as its task's
// description. The "New Agent Session" placeholder the dispatch created
// the session with is ignored: it says nothing the prompt excerpt does
// not.
func (m *UI) applyTaskTitle(childSessionID, title string) bool {
	title = strings.TrimSpace(title)
	if title == "" || title == "New Agent Session" {
		return false
	}
	task := m.agentTaskByChildSession(childSessionID)
	if task == nil || task.titled && task.description == title {
		return false
	}
	task.description = title
	task.titled = true
	return true
}

// dispatchAgentType names the subagent a strip row's dispatch runs. The
// research tool is an agent of its own; the dispatcher names one in its
// input.
func dispatchAgentType(tc message.ToolCall, params agent.AgentDispatchParams) string {
	if tc.Name == agent.AgentToolName {
		return params.AgentType()
	}
	return tc.Name
}

// applyTaskActivity records what a child session's message says its
// agent is doing now. It reports whether a row's text changed.
func (m *UI) applyTaskActivity(msg message.Message) bool {
	task := m.agentTaskByChildSession(msg.SessionID)
	if task == nil {
		return false
	}
	activity, ok := subagentActivity(msg, m.itemEnv().WorkingDir)
	if !ok || task.activity == activity {
		return false
	}
	task.activity = activity
	return true
}

// subagentActivity reads what an agent is doing from its session's
// latest assistant message: the call it is making, labeled and
// summarized the way a collapsed tool group labels it, or thinking or
// writing. Any other message says nothing new, and ok is false.
func subagentActivity(msg message.Message, workingDir string) (activity string, ok bool) {
	if msg.Role != message.Assistant {
		return "", false
	}
	if calls := msg.ToolCalls(); len(calls) > 0 {
		tc := calls[len(calls)-1]
		label := chat.ToolCallLabel(tc)
		if summary := chat.ToolCallSummary(tc, workingDir); summary != "" {
			return label + " " + summary, true
		}
		return label, true
	}
	if strings.TrimSpace(msg.Content().Text) != "" {
		return "writing", true
	}
	return "thinking", true
}

// refreshTasksView re-renders the strip in place for changes that keep
// its height - the elapsed column ticking, a new current step - without
// relaying out the screen. Row count changes go through
// updateLayoutAndSize, which sizes the strip.
func (m *UI) refreshTasksViewAt(now time.Time) {
	if m.state != uiChat || m.taskRowCount() == 0 {
		m.tasksView = ""
		m.taskRows = nil
		return
	}
	m.tasksView = m.renderTasks(m.width, now)
}

// refreshTasksView is the clock-reading shorthand for refreshTasksViewAt.
func (m *UI) refreshTasksView() {
	m.refreshTasksViewAt(time.Now())
}

// agentTaskByChildSession returns the task running the given child
// session, or nil.
func (m *UI) agentTaskByChildSession(childSessionID string) *agentTask {
	for _, t := range m.agentTasks {
		if t.childSessionID == childSessionID {
			return t
		}
	}
	return nil
}

// agentViewRef is the shown/requested session pair behind the
// transcript's agent view; see UI.agentView. Empty strings mean main.
type agentViewRef struct {
	shown     string
	requested string
}

// agentTranscriptMsg carries the messages of the session whose
// transcript the strip switched to (an agent's, or back to main),
// fetched off-thread. forSession guards against a session switch
// racing the fetch, childSessionID against a newer view switch.
type agentTranscriptMsg struct {
	forSession     string
	childSessionID string
	msgs           []message.Message
	// retraced marks the second fetch of a switch, sent to pick up
	// events that landed between the first snapshot and the swap; its
	// handler must not retrace again.
	retraced bool
}

// viewAgentSession switches the transcript to a subagent's session: its
// dispatch prompt is its first user message, so its work renders exactly
// like the main chat. The fetch is off-thread; the switch back is
// viewMainSession.
func (m *UI) viewAgentSession(childSessionID string) tea.Cmd {
	if childSessionID == "" {
		return util.ReportWarn("Agent has not started yet")
	}
	if m.agentView.requested == childSessionID && m.agentView.shown == childSessionID {
		return nil
	}
	if m.session == nil {
		return nil
	}
	m.agentView.requested = childSessionID
	m.focusTranscript()
	sessionID := m.session.ID
	return m.fetchAgentTranscript(sessionID, childSessionID, false)
}

// viewMainSession switches the transcript back to the main session and
// reloads it: messages that arrived while an agent was viewed were
// never applied to the chat.
func (m *UI) viewMainSession() tea.Cmd {
	if m.agentView.shown == "" && m.agentView.requested == "" || m.session == nil {
		return nil
	}
	m.agentView.requested = ""
	m.focusTranscript()
	sessionID := m.session.ID
	return m.fetchAgentTranscript(sessionID, "", false)
}

// fetchAgentTranscript builds the off-thread transcript fetch. The
// session ID is captured so a session switch during the fetch invalidates
// the result. An empty child session ID means main and lists the main
// session itself: the workspace keys on a concrete session ID.
func (m *UI) fetchAgentTranscript(sessionID, childSessionID string, retraced bool) tea.Cmd {
	return func() tea.Msg {
		listID := childSessionID
		if listID == "" {
			listID = sessionID
		}
		ctx, cancel := common.WorkspaceCallContext()
		defer cancel()
		msgs, err := m.com.Workspace.ListMessages(ctx, listID)
		if err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: fmt.Sprintf("Failed to load transcript: %v", err)}
		}
		return agentTranscriptMsg{forSession: sessionID, childSessionID: childSessionID, msgs: msgs, retraced: retraced}
	}
}

// handleAgentTranscriptMsg applies a fetched transcript. A fetch is
// discarded when it raced a newer switch: a session change, or the user
// moving to another agent (or back to main) before it resolved. The swap
// is atomic — the old transcript stays visible until the fetched one is
// complete, so a switch never shows a half-populated view — and either
// view retraces once to fold in events that landed between snapshot and
// swap (the viewed session's own traffic does not paint mid-switch).
func (m *UI) handleAgentTranscriptMsg(msg agentTranscriptMsg) tea.Cmd {
	if m.session == nil || msg.forSession != m.session.ID {
		return nil
	}
	if msg.childSessionID != m.agentView.requested {
		return nil
	}
	if msg.childSessionID == "" {
		m.agentView.shown = ""
		// The set's animation ticks are dropped, mirroring the child
		// path below: the retrace applies again with fresh messages.
		m.setSessionMessages(msg.msgs)
		if msg.retraced {
			return m.tickTaskSpinner()
		}
		return tea.Batch(m.tickTaskSpinner(), m.fetchAgentTranscript(msg.forSession, "", true))
	}
	m.setChildSessionMessages(msg.childSessionID, msg.msgs)
	m.agentView.shown = msg.childSessionID
	if msg.retraced {
		return nil
	}
	return m.fetchAgentTranscript(msg.forSession, msg.childSessionID, true)
}

// setChildSessionMessages renders a subagent's session into the
// transcript, mirroring setSessionMessages minus the main-session
// bookkeeping (the task strip is not rebuilt from a child's history,
// queued prompts are a main-session concept, and assistant-info items
// are only defined for the main turn).
func (m *UI) setChildSessionMessages(childSessionID string, msgs []message.Message) {
	msgPtrs := make([]*message.Message, len(msgs))
	for i := range msgs {
		msgPtrs[i] = &msgs[i]
	}
	toolResultMap := chat.BuildToolResultMap(msgPtrs)
	items := m.buildTranscriptItems(msgPtrs, toolResultMap)
	// A viewed agent is by definition working; keep the animation clock
	// running so its in-flight tool spinners move.
	m.chat.SetAnimationsAllowed(true)
	m.resetQueuedPromptsUnlessFor(m.currentSessionID())
	m.chat.SetMessages(childSessionID, items...)
}

// buildTranscriptItems converts messages into transcript items. One
// path for every transcript build — main or agent, load or live append
// is delegated through it — so the item shape cannot drift between
// them.
func (m *UI) buildTranscriptItems(msgs []*message.Message, toolResultMap map[string]message.ToolResult) []chat.MessageItem {
	items := make([]chat.MessageItem, 0, len(msgs))
	for _, msg := range msgs {
		items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.itemEnv())...)
	}
	return items
}

// itemEnv carries the live bindings message items render from: the
// still-running subagent count behind an agent-wait call's header, and
// the display and diff settings resolved once when the chat was built.
func (m *UI) itemEnv() *chat.ItemEnv {
	env := &chat.ItemEnv{
		WaitingAgents: m.runningAgentCount,
		Display:       m.chat.opts.Display,
		DiffMode:      m.chat.opts.Diff,
	}
	if m.com != nil && m.com.Workspace != nil {
		env.WorkingDir = m.com.Workspace.WorkingDir()
	}
	return env
}

// focusTranscript moves focus onto the transcript after a view switch:
// the point of switching is reading the transcript, so the user lands
// there with the editor blurred.
func (m *UI) focusTranscript() {
	m.setState(m.state, uiFocusMain)
	m.textarea.Blur()
	m.chat.Focus()
}

// applyRunningSubagentInfo merges live runtime info (name, start time,
// status, tokens) into the matching task, registering a row for an interrupted
// run the session's own history did not surface. A dismissed run stays gone
// until it runs again (a resume). A terminal status reaps the
// task, except an interrupted one: that run keeps its row because it can be
// continued, and its row is how the user gets back to it.
func (m *UI) applyRunningSubagentInfo(info childSessionInfo) {
	if m.com == nil || m.com.Workspace == nil {
		return
	}
	_, toolCallID, ok := session.ParseAgentToolSessionID(info.ChildSessionID)
	if !ok {
		return
	}
	task := m.agentTaskByToolCall(toolCallID)
	if task == nil {
		reaped := m.reapedAgentTasks.has(m.currentSessionID(), toolCallID)
		switch {
		case reaped && info.Status.IsLive():
			m.reapedAgentTasks.forget(m.currentSessionID(), toolCallID)
		case reaped || !info.Status.IsResumable():
			return
		}
		startedAt := info.StartedAt
		if startedAt.IsZero() {
			startedAt = time.Now()
		}
		task = &agentTask{
			toolCallID:     toolCallID,
			childSessionID: info.ChildSessionID,
			agentType:      info.Name,
			status:         info.Status,
			startedAt:      startedAt,
			dispatched:     true,
			background:     true,
		}
		m.agentTasks = append(m.agentTasks, task)
		m.clampTaskCursor()
		m.updateLayoutAndSize()
	}
	if task.childSessionID == "" {
		task.childSessionID = info.ChildSessionID
	}
	if info.Status.IsTerminal() && !info.Status.IsResumable() {
		// A failure keeps its row so it cannot disappear unannounced;
		// every other terminal status settles and leaves the strip.
		if info.Status == subagents.StatusFailed {
			task.status = info.Status
			task.endedAt = time.Now()
			return
		}
		m.reapAgentTask(toolCallID)
		return
	}
	if info.Status != "" {
		task.status = info.Status
	}
}

// resumeTaskAtCursor continues the interrupted agent under the strip cursor in
// its own session. It reports an error for a row that has nothing to resume.
func (m *UI) resumeTaskAtCursor() tea.Cmd {
	if m.taskRowCount() == 0 {
		return nil
	}
	m.clampTaskCursor()
	row := m.taskRowAt(m.taskCursor)
	if row.task == nil {
		return nil
	}
	task := row.task
	if task.status != subagents.StatusInterrupted || task.childSessionID == "" {
		return util.ReportWarn("This agent cannot be resumed")
	}
	workspace, childSessionID := m.com.Workspace, task.childSessionID
	return func() tea.Msg {
		ctx, cancel := common.WorkspaceCallContext()
		defer cancel()
		if err := workspace.ResumeAgent(ctx, childSessionID); err != nil {
			return util.InfoMsg{Type: util.InfoTypeError, Msg: fmt.Sprintf("Failed to resume agent: %v", err)}
		}
		return nil
	}
}

// tasksReconcileInterval paces the backstop refresh of the running
// list while tasks spin (see maybeReconcileSpinningTasks).
const tasksReconcileInterval = 2 * time.Second

// tasksReconcileGrace is how long a task must have been running before
// the authoritative running list may settle it. A fetch dispatched
// right after a dispatch's assistant message landed can race the
// runtime Register that announces the child; the grace keeps that fetch
// from reaping a task that is about to start. A lost terminal event
// still heals within interval plus grace.
const tasksReconcileGrace = 10 * time.Second

// applyRunningJobs reconciles the strip's job rows against the feed: a
// running job keeps its row (or gains one), and a job that reached a
// terminal state loses it. The strip shows ongoing work only, and a
// finished job stays in the registry until a wait collects it, so the
// terminal state is the reap signal rather than the row's absence.
func (m *UI) applyRunningJobs(list []workspace.RunningJobInfo) {
	rows := make([]jobTask, 0, len(list))
	for _, info := range list {
		if info.State != agent.JobRunning {
			continue
		}
		rows = append(rows, jobTask{
			id:      info.ID,
			command: info.Command,
			elapsed: info.Elapsed,
		})
	}
	m.jobTasks = rows
	m.clampTaskCursor()
	if m.focus == uiFocusTasks && m.taskRowCount() == 0 {
		m.focusEditor()
	}
}

// jobStarted reports whether a tool result is a background job's start
// acknowledgement: the moment a strip row has work to show, since a
// finished job is never announced again.
func jobStarted(tr message.ToolResult) bool {
	if tr.Metadata == "" {
		return false
	}
	var meta agenttools.ShellResponseMetadata
	if err := json.Unmarshal([]byte(tr.Metadata), &meta); err != nil {
		return false
	}
	return meta.Background && meta.JobID != ""
}

// maybeReconcileSpinningTasks refreshes the authoritative running lists
// while tasks spin, at most once per tasksReconcileInterval. Runtime
// events drive the normal path; this is the backstop for a terminal
// event lost in flight — for a subagent the runtime entry is already
// deleted, and for a job nothing pushes at all — so no later event would
// ever settle the strip row and the spinner would run forever. Each feed
// is fetched only while its rows exist, since only one may be spinning.
func (m *UI) maybeReconcileSpinningTasks() tea.Cmd {
	if !m.tasksSpinning() || m.session == nil {
		return nil
	}
	if m.lastTasksReconcile.IsZero() {
		m.lastTasksReconcile = time.Now()
		return nil
	}
	if time.Since(m.lastTasksReconcile) < tasksReconcileInterval {
		return nil
	}
	m.lastTasksReconcile = time.Now()
	// Capture the ID now: the fetch runs off the Update goroutine, where
	// m.session may already be nil or point at another session.
	sessionID := m.session.ID
	var cmds []tea.Cmd
	if m.runningAgentCount() > 0 {
		cmds = append(cmds, m.refreshRunningSubagents(sessionID))
	}
	if len(m.jobTasks) > 0 {
		cmds = append(cmds, m.refreshRunningJobs(sessionID))
	}
	return tea.Batch(cmds...)
}

// reconcileBackgroundTasks settles dispatches the event stream can miss
// (a Finished RuntimeEvent raced a session switch or was lost in
// flight, or the session was reloaded from history): the fetched
// running list is authoritative, so a task whose child session is
// absent from it is done — blocking and background dispatches alike.
// Only dispatched tasks qualify: a dispatch that is still streaming
// its input registers a strip row long before fantasy executes the
// call and creates the child session, so its absence from the list is
// expected, not terminal — settling it there reaped all but the newest
// row of a wide fan-out while the model was still emitting it. Young
// dispatched tasks are also left alone so a fetch that raced the
// runtime Register cannot reap a dispatch that is about to start (see
// tasksReconcileGrace).
func (m *UI) reconcileBackgroundTasks(list []workspace.RunningSubagentInfo) {
	running := make(map[string]bool, len(list))
	for _, info := range list {
		running[info.ChildSessionID] = true
	}
	tasks := append([]*agentTask(nil), m.agentTasks...)
	for _, t := range tasks {
		if !t.spinning() {
			continue
		}
		if !t.dispatched || t.childSessionID == "" || running[t.childSessionID] {
			continue
		}
		if time.Since(t.startedAt) < tasksReconcileGrace {
			continue
		}
		m.reapAgentTask(t.toolCallID)
	}
}

// childSessionInfo is the subset of runtime data the strip consumes, so
// both the RuntimeEvent and the enriched runningSubagentsMsg paths can
// feed it.
type childSessionInfo struct {
	ChildSessionID string
	Name           string
	Status         subagents.RunStatus
	StartedAt      time.Time
}

// mainRowCount is the number of pinned rows ahead of the task rows:
// the Main Agent row exists only while an agent's session is viewed.
func (m *UI) mainRowCount() int {
	if m.agentView.shown != "" {
		return 1
	}
	return 0
}

// taskRowCount is the strip's row count. The strip is one level deep:
// while an agent is viewed only the pinned Main row shows, otherwise the
// main session's dispatches and running jobs, in that order.
func (m *UI) taskRowCount() int {
	if m.agentView.shown != "" {
		return m.mainRowCount()
	}
	return len(m.agentTasks) + len(m.jobTasks)
}

// taskRowAt resolves a strip row index to its row. While an agent is
// viewed the Main row is pinned first and is the only row; from main,
// the dispatches follow in dispatch order, then the jobs oldest first.
func (m *UI) taskRowAt(row int) taskRowRef {
	if row < m.mainRowCount() {
		return taskRowRef{isMain: true}
	}
	if m.agentView.shown != "" {
		return taskRowRef{}
	}
	row -= m.mainRowCount()
	if row < len(m.agentTasks) {
		return taskRowRef{task: m.agentTasks[row]}
	}
	row -= len(m.agentTasks)
	if row < len(m.jobTasks) {
		return taskRowRef{job: &m.jobTasks[row]}
	}
	return taskRowRef{}
}

// tasksAreaHeight is the strip height: the header, one line per row in
// the window and the footer that counts the rows out of view, inside the
// row style the strip borrows. Counting the lines is what layout needs;
// rendering them belongs to the frame that draws them.
func (m *UI) tasksAreaHeight() int {
	if m.state != uiChat || m.taskRowCount() == 0 {
		return 0
	}
	start, end := m.taskWindow()
	lines := end - start
	if m.agentView.shown == "" {
		lines++
	}
	if start > 0 || end < m.taskRowCount() {
		lines++
	}
	return lines + m.com.Styles.Tool.Body.GetVerticalFrameSize()
}

// taskWindow is the range of rows the strip shows: all of them, or the
// window of tasksWindowSize rows that holds the cursor.
func (m *UI) taskWindow() (start, end int) {
	n := m.taskRowCount()
	start, end = 0, n
	if n > tasksWindowSize {
		start = max(0, min(m.taskCursor-1, n-tasksWindowSize))
		end = start + tasksWindowSize
	}
	return start, end
}

// clampTaskCursor keeps the cursor inside the row list after rows
// arrive, finish, or the strip is focused.
func (m *UI) clampTaskCursor() {
	n := m.taskRowCount()
	if n == 0 {
		m.taskCursor = 0
		return
	}
	m.taskCursor = min(max(m.taskCursor, 0), n-1)
}

// noteTaskFocus records the row under the strip cursor so focus can
// return to it later. Reaps shift indices, so an index alone can drift
// onto a different row between visits.
func (m *UI) noteTaskFocus() {
	if m.focus != uiFocusTasks {
		return
	}
	m.lastTaskFocusKey = m.taskRowAt(m.taskCursor).key()
}

// focusTasks moves focus to the strip, returning the cursor to the row
// the user last focused when it is still tracked, and leaving it where
// clampTaskCursor parks it otherwise.
func (m *UI) focusTasks() {
	n := m.taskRowCount()
	if n == 0 {
		return
	}
	if m.lastTaskFocusKey != "" {
		for row := range n {
			if m.taskRowAt(row).key() == m.lastTaskFocusKey {
				m.taskCursor = row
				break
			}
		}
	}
	m.focus = uiFocusTasks
	m.textarea.Blur()
	m.chat.Blur()
	m.clampTaskCursor()
}

// taskCursorDown moves the strip cursor down one row. It reports
// whether the cursor moved.
func (m *UI) taskCursorDown() bool {
	if m.taskRowCount() == 0 {
		return false
	}
	m.clampTaskCursor()
	if m.taskCursor < m.taskRowCount()-1 {
		m.taskCursor++
		m.noteTaskFocus()
		return true
	}
	return false
}

// taskCursorUp moves the strip cursor up one row, mirroring
// taskCursorDown. It reports whether the cursor moved.
func (m *UI) taskCursorUp() bool {
	if m.taskRowCount() == 0 {
		return false
	}
	m.clampTaskCursor()
	if m.taskCursor > 0 {
		m.taskCursor--
		m.noteTaskFocus()
		return true
	}
	return false
}

// activateTaskAtCursor implements the enter key and clicks: switch the
// transcript to the cursor row's session — the agent's from an agent
// row, back to main from the Main row. A job row has no session to show,
// so activating it does nothing.
func (m *UI) activateTaskAtCursor() tea.Cmd {
	if m.taskRowCount() == 0 {
		return nil
	}
	m.clampTaskCursor()
	row := m.taskRowAt(m.taskCursor)
	switch {
	case row.isMain:
		return m.viewMainSession()
	case row.task != nil:
		return m.viewAgentSession(row.task.childSessionID)
	}
	return nil
}

// handleTaskKey processes a keypress while the strip is focused. Arrows
// (plain or shifted) move the cursor or hand focus off at the edges,
// enter/space switch the transcript to the row's session, escape
// returns to main while an agent is viewed (otherwise it leaves for the
// editor), tab leaves for the editor.
func (m *UI) handleTaskKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keyMap.Chat.Up):
		m.taskCursorUp()
		return true, nil
	case key.Matches(msg, m.keyMap.Chat.UpOneItem):
		// Shift+up at the top of the strip continues into the
		// transcript, landing on its newest entry; the plain arrow
		// stops at the edge.
		if !m.taskCursorUp() {
			return true, m.focusChatFromTasks(chatEntryFromBelow)
		}
		return true, nil
	case key.Matches(msg, m.keyMap.Chat.Down):
		m.taskCursorDown()
		return true, nil
	case key.Matches(msg, m.keyMap.Chat.DownOneItem):
		// Shift+down at the bottom of the strip continues into the
		// editor; the plain arrow stops at the edge.
		if !m.taskCursorDown() {
			return true, m.focusEditorFromTasks()
		}
		return true, nil
	case key.Matches(msg, m.keyMap.Chat.DigIn), key.Matches(msg, m.keyMap.Chat.Expand):
		return true, m.activateTaskAtCursor()
	case key.Matches(msg, m.keyMap.Chat.ResumeAgent):
		return true, m.resumeTaskAtCursor()
	case key.Matches(msg, m.keyMap.Chat.DismissFinished):
		return true, m.dismissFinishedTasks()
	case key.Matches(msg, m.keyMap.Chat.ClearHighlight):
		// A settled row is kept so the run cannot vanish unannounced
		// and can still be resumed; escape is how it is acknowledged.
		if row := m.taskRowAt(m.taskCursor); row.task != nil && !row.task.status.IsLive() {
			m.reapAgentTask(row.task.toolCallID)
			m.updateLayoutAndSize()
			return true, m.leaveVanishedTasks()
		}
		// Escape is the fast way back: from an agent's transcript it
		// returns to main without hunting for the Main row.
		if m.agentView.shown != "" {
			return true, m.viewMainSession()
		}
		return true, m.focusEditorFromTasks()
	case key.Matches(msg, m.keyMap.Tab):
		return true, m.focusEditorFromTasks()
	case key.Matches(msg, m.keyMap.ShiftTab):
		return true, m.focusChatFromTasks(chatEntryCycled)
	}
	return false, nil
}

func (m *UI) focusEditorFromTasks() tea.Cmd {
	return m.focusEditor()
}

// chatEntry names the gesture that moves focus into the transcript,
// since the two land differently: the tab cycle restores the last
// selection, an upward arrow arriving from below always lands on the
// newest entry.
type chatEntry uint8

// Possible chatEntry values.
const (
	chatEntryCycled chatEntry = iota
	chatEntryFromBelow
)

// focusChat enters the transcript with the entry gesture's landing
// rule. It only picks the Chat entry point; the caller owns moving
// focus off the region it came from.
func (m *UI) focusChat(entry chatEntry) tea.Cmd {
	if entry == chatEntryFromBelow {
		return m.chat.FocusSelectingNewest()
	}
	return m.chat.FocusRestoringSelection()
}

func (m *UI) focusChatFromTasks(entry chatEntry) tea.Cmd {
	m.focus = uiFocusMain
	return m.focusChat(entry)
}

// focusBelowChat moves focus out of the transcript to the region below
// it: the background tasks strip when present, otherwise the editor.
func (m *UI) focusBelowChat() tea.Cmd {
	m.chat.Blur()
	if m.state == uiChat && m.taskRowCount() > 0 {
		m.focusTasks()
		return nil
	}
	return m.focusEditor()
}

// focusAboveEditor moves focus out of the editor to the region above
// it: the background tasks strip when present, otherwise the
// transcript, entered with the given gesture's landing rule. The
// landing state has no transcript, so it stays put.
func (m *UI) focusAboveEditor(entry chatEntry) tea.Cmd {
	if m.state == uiChat && m.taskRowCount() > 0 {
		m.focusTasks()
		return nil
	}
	if m.state == uiLanding {
		return nil
	}
	m.setState(m.state, uiFocusMain)
	m.textarea.Blur()
	return m.focusChat(entry)
}

// tasksWindowSize is how many rows the strip shows at once. The rest
// scroll with the cursor, and the footer says how many are out of view.
const tasksWindowSize = 5

// taskCells is one task row's text before styling, so the columns can
// be measured across the visible rows and aligned.
type taskCells struct {
	agentType string
	title     string
	activity  string
	elapsed   string
	tokens    string
}

// taskColumns is the width of each aligned column over the visible
// rows; title and activity share what is left.
type taskColumns struct {
	agentType, elapsed, tokens int
	title, activity            int
}

// renderTasks renders the background tasks strip and records the row
// layout for mouse handling. From the main session it is a header
// counting the agents, one aligned row per agent in view - its type,
// title, current step, elapsed time and tokens - and, when agents are
// out of view, a footer saying how many sit above and below. While an
// agent's session is viewed it is the pinned Main Agent row. Rows carry
// the same focused/blurred prefix bar as transcript items.
func (m *UI) renderTasks(width int, now time.Time) string {
	t := m.com.Styles
	m.taskRows = nil
	m.clampTaskCursor()
	n := m.taskRowCount()
	if n == 0 {
		return ""
	}
	start, end := m.taskWindow()
	prefixWidth := lipgloss.Width(t.Messages.ToolCallFocused.Render())

	var lines []string
	if m.agentView.shown == "" {
		lines = append(lines, tasksHeader(t, m.agentTasks, len(m.jobTasks), prefixWidth))
	}
	cells := m.visibleTaskCells(start, end, now)
	cols := layoutTaskColumns(cells, max(width-prefixWidth, 1))
	for row := start; row < end; row++ {
		y := len(lines)
		ref := m.taskRowAt(row)
		lines = append(lines, m.renderTaskRow(ref, row, y, cells[row-start], cols, width))
		m.taskRows = append(m.taskRows, taskRow{yStart: y, yEnd: y + 1, key: ref.key()})
	}
	if footer := tasksFooter(t, start, n-end, prefixWidth); footer != "" {
		lines = append(lines, footer)
	}

	// The strip borrows the tool group's row style (the one behind
	// "Ran/Running (N calls)"), so subagent rows read like the
	// transcript's tool-call rows they sit beside.
	return t.Tool.Body.Render(strings.Join(lines, "\n"))
}

// tasksHeader counts what the strip holds, so how many agents and jobs
// there are is readable at a glance however many rows fit. It is headed
// by the agents when there are any and by the jobs when they are all
// the strip holds.
func tasksHeader(t *styles.Styles, tasks []*agentTask, jobs, indent int) string {
	counts := make(map[subagents.RunStatus]int, len(subagents.RunStatuses()))
	for _, task := range tasks {
		counts[task.status]++
	}
	dim := t.Resource.AdditionalText
	header := strings.Repeat(" ", indent)
	separator := " " + t.Display.Marks().Separator + " "
	if len(tasks) == 0 {
		return header + t.Resource.Heading.Render("Jobs") + dim.Render(fmt.Sprintf("%s%d running", separator, jobs))
	}
	header += t.Resource.Heading.Render("Agents")
	for _, status := range subagents.RunStatuses() {
		if n := counts[status]; n > 0 {
			header += dim.Render(fmt.Sprintf("%s%d %s", separator, n, status))
		}
	}
	switch {
	case jobs == 1:
		header += dim.Render(separator + "1 job")
	case jobs > 1:
		header += dim.Render(fmt.Sprintf("%s%d jobs", separator, jobs))
	}
	return header
}

// tasksFooter says how many rows the window hides on each side, empty
// when everything is in view. It shows whenever the window scrolls, so
// the strip's height does not change as the cursor moves through it.
func tasksFooter(t *styles.Styles, above, below, indent int) string {
	if above == 0 && below == 0 {
		return ""
	}
	var parts []string
	if above > 0 {
		parts = append(parts, fmt.Sprintf("%s %d above", t.Display.Marks().Up, above))
	}
	if below > 0 {
		parts = append(parts, fmt.Sprintf("%s %d below", t.Display.Marks().Down, below))
	}
	return strings.Repeat(" ", indent) + t.Resource.AdditionalText.Render(strings.Join(parts, " "+t.Display.Marks().Separator+" "))
}

// visibleTaskCells collects the text of the rows in [start, end). The
// runtime's entry for an agent, when it has one, is authoritative for
// its name, start time and token use. A job row is its command and how
// long it has run, as the job feed last reported it.
func (m *UI) visibleTaskCells(start, end int, now time.Time) []taskCells {
	runtime := make(map[string]workspace.RunningSubagentInfo, len(m.runningSubagents))
	for _, info := range m.runningSubagents {
		runtime[info.ChildSessionID] = info
	}
	cells := make([]taskCells, 0, end-start)
	for row := start; row < end; row++ {
		ref := m.taskRowAt(row)
		if ref.job != nil {
			cells = append(cells, taskCells{
				agentType: "job",
				title:     chat.FirstLine(ref.job.command),
				elapsed:   common.FormatDuration(ref.job.elapsed),
			})
			continue
		}
		task := ref.task
		if task == nil {
			cells = append(cells, taskCells{})
			continue
		}
		info, known := runtime[task.childSessionID]
		c := taskCells{
			agentType: task.agentType,
			title:     task.description,
			activity:  task.activity,
		}
		startedAt := task.startedAt
		if known {
			if info.Name != "" {
				c.agentType = info.Name
			}
			if !info.StartedAt.IsZero() {
				startedAt = info.StartedAt
			}
			c.tokens = common.FormatSubagentTokenCount(info.PromptTokens, info.CompletionTokens)
		}
		if label := task.status.Label(); label != "" {
			c.activity = label
		}
		// A settled row measures to when it ended, so its elapsed time
		// does not keep growing after the run is over.
		endedAt := now
		if !task.endedAt.IsZero() {
			endedAt = task.endedAt
		}
		if !startedAt.IsZero() {
			c.elapsed = common.FormatDuration(max(endedAt.Sub(startedAt), 0))
		}
		cells = append(cells, c)
	}
	return cells
}

// layoutTaskColumns sizes the columns to the widest visible cell. Type,
// elapsed and tokens keep their width; title and step share what is
// left. The title gets its full width when both fit, and otherwise at
// least two fifths, the step taking the rest since it is what changes.
// A narrow strip drops tokens first, then the step.
func layoutTaskColumns(cells []taskCells, width int) taskColumns {
	var cols taskColumns
	var titleWidth, activityWidth int
	for _, c := range cells {
		cols.agentType = max(cols.agentType, ansi.StringWidth(c.agentType))
		titleWidth = max(titleWidth, ansi.StringWidth(c.title))
		activityWidth = max(activityWidth, ansi.StringWidth(c.activity))
		cols.elapsed = max(cols.elapsed, ansi.StringWidth(c.elapsed))
		cols.tokens = max(cols.tokens, ansi.StringWidth(c.tokens))
	}
	const (
		iconWidth   = 2
		gap         = 2
		minFlexible = 16
		// maxActivityClaim caps how much room a long step (a full shell
		// command) can take from the title; the step still fills any
		// room the title leaves.
		maxActivityClaim = 40
	)
	fixed := func() int {
		w := iconWidth + cols.agentType + gap
		if cols.elapsed > 0 {
			w += gap + cols.elapsed
		}
		if cols.tokens > 0 {
			w += gap + cols.tokens
		}
		return w
	}
	if width-fixed() < minFlexible {
		cols.tokens = 0
	}
	flexible := max(width-fixed(), 1)
	if activityWidth == 0 || flexible < 2*minFlexible {
		cols.title = flexible
		return cols
	}
	share := flexible - gap
	cols.title = min(max(share-min(activityWidth, maxActivityClaim), share*2/5), titleWidth)
	cols.activity = share - cols.title
	return cols
}

// renderTaskRow renders one strip row at strip line y.
func (m *UI) renderTaskRow(ref taskRowRef, row, y int, c taskCells, cols taskColumns, width int) string {
	t := m.com.Styles
	onCursor := m.focus == uiFocusTasks && row == m.taskCursor
	prefix := t.Messages.ToolCallBlurred.Render()
	if m.taskHoverY == y {
		prefix = t.Messages.ToolCallHovered.Render()
	}
	if onCursor {
		prefix = t.Messages.ToolCallFocused.Render()
	}
	rowWidth := max(width-lipgloss.Width(prefix), 1)
	marks := t.Display.Marks()

	// Every row shares the accent color: they must pop out of the grey
	// tool-call surroundings they sit beside, not blend into them. The
	// glyph tells the main session, a subagent and a background job apart.
	if ref.isMain {
		word := t.Tool.NameNormal
		if onCursor {
			word = t.Tool.NameNormalSelected
		}
		line := t.Tool.AgentIcon.Render(marks.MainAgent) + " " + word.Render("Main Agent")
		return prefix + ansi.Truncate(line, rowWidth, marks.Truncation)
	}

	var icon string
	var word lipgloss.Style
	switch {
	case ref.task != nil:
		task := ref.task
		icon = t.Tool.AgentIcon.Render(marks.Agent)
		word = chat.GroupVerbStyle(t, task.spinning(),
			task.status == subagents.StatusCancelled,
			boolToInt(task.status == subagents.StatusFailed),
			boolToInt(task.status == subagents.StatusCompleted),
			onCursor)
	case ref.job != nil:
		// A job row only exists while the job runs; the feed reaps it
		// when it ends, so there is no settled state to render.
		icon = t.Tool.AgentIcon.Render(marks.Job)
		word = chat.GroupVerbStyle(t, true, false, 0, 0, onCursor)
	default:
		return prefix
	}
	dim := t.Resource.AdditionalText

	var sb strings.Builder
	sb.WriteString(icon)
	sb.WriteString(" ")
	sb.WriteString(padCell(word, c.agentType, cols.agentType, false, marks.Truncation))
	sb.WriteString("  ")
	sb.WriteString(padCell(t.Tool.Body, c.title, cols.title, false, marks.Truncation))
	if cols.activity > 0 {
		sb.WriteString("  ")
		sb.WriteString(padCell(dim, c.activity, cols.activity, false, marks.Truncation))
	}
	if cols.elapsed > 0 {
		sb.WriteString("  ")
		sb.WriteString(padCell(dim, c.elapsed, cols.elapsed, true, marks.Truncation))
	}
	if cols.tokens > 0 {
		sb.WriteString("  ")
		sb.WriteString(padCell(dim, c.tokens, cols.tokens, true, marks.Truncation))
	}
	return prefix + ansi.Truncate(sb.String(), rowWidth, marks.Truncation)
}

// padCell fits text to exactly width cells: truncated with an ellipsis
// when longer, padded with spaces when shorter. It is not
// [common.PadToWidth], which never truncates, nor [ansi.Truncate], which
// never pads: a strip cell must do both, and the padding sits outside the
// style so it carries no color. The numeric columns right-align, padding
// on the left where common.PadToWidth pads on the right.
func padCell(style lipgloss.Style, text string, width int, alignRight bool, truncation string) string {
	if text == "" {
		return common.PadToWidth(text, width)
	}
	cell := style.Render(ansi.Truncate(text, width, truncation))
	if alignRight {
		return strings.Repeat(" ", max(width-ansi.StringWidth(cell), 0)) + cell
	}
	return common.PadToWidth(cell, width)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// updateHover tracks the pointer over the two clickable regions: the
// background tasks strip and the transcript's clickable items. Leaving
// both clears the marks, so no affordance outlives the pointer. It
// reports whether a mark changed, which lets an update that only moved
// the pointer over the same item reuse the memoized frame.
func (m *UI) updateHover(msg tea.MouseMotionMsg) bool {
	p := image.Pt(msg.X, msg.Y)
	if p.In(m.layout.tasks) {
		changed := m.chat.ClearHover()
		if hoverY := msg.Y - m.layout.tasks.Min.Y; hoverY != m.taskHoverY {
			m.taskHoverY = hoverY
			changed = true
		}
		return changed
	}
	changed := false
	if m.taskHoverY != -1 {
		m.taskHoverY = -1
		changed = true
	}
	if p.In(m.layout.main) {
		if m.chat.HandleMouseMove(msg.X-m.layout.main.Min.X, msg.Y-m.layout.main.Min.Y) {
			changed = true
		}
		return changed
	}
	if m.chat.ClearHover() {
		changed = true
	}
	return changed
}

// clearHover drops both hover marks.
func (m *UI) clearHover() {
	m.taskHoverY = -1
	m.chat.ClearHover()
}

// handleTaskClick moves the cursor onto the clicked row and activates
// it: the transcript switches to the clicked agent's session, or back
// to main from the Main row. A job row has nothing to open. It reports
// whether a row was hit.
func (m *UI) handleTaskClick(_, y int) (bool, tea.Cmd) {
	if len(m.taskRows) == 0 {
		return false, nil
	}
	for _, row := range m.taskRows {
		if y >= row.yStart && y < row.yEnd {
			m.restoreTaskFocus(row.key)
			return true, m.activateTaskAtCursor()
		}
	}
	return false, nil
}

// restoreTaskFocus parks the cursor on the row with the given key, and
// on the Main row when there is none: the cursor is an index, so the
// key is what survives the window it scrolls within.
func (m *UI) restoreTaskFocus(key string) {
	m.taskCursor, m.lastTaskFocusKey = 0, key
	if key == "" {
		return
	}
	for row := range m.taskRowCount() {
		if m.taskRowAt(row).key() == key {
			m.taskCursor = row
			return
		}
	}
}
