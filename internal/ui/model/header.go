package model

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/home"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/fsext"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

const (
	leftPadding  = 1
	rightPadding = 1
	// titleWidth caps the session title segment: it identifies the
	// conversation without crowding out the directory and git state.
	titleWidth = 40
)

type header struct {
	com *common.Common

	// view memoizes the rendered header line. drawHeader runs on every
	// frame, so the line is rebuilt only when an input to it changed:
	// the draw width, the theme (refresh), or any of the state inputs
	// in headerState.
	view      string
	viewWidth int
	viewState headerState
	viewValid bool
}

// headerActivity is the live agent state the compact line's chip shows.
// It is derived from state the model already tracks, so the chip never
// disagrees with the spinners elsewhere on screen.
type headerActivity uint8

// Possible headerActivity values. None is the zero value so a caller
// that does not describe activity draws no chip rather than claiming idle.
const (
	headerActivityNone headerActivity = iota
	headerIdle
	headerThinking
	headerStreaming
	headerRetrying
	headerWaitingOnTool
)

// label is the chip's word, carrying a mark from the display vocabulary
// so it reads as a state rather than another piece of the directory
// trail.
func (a headerActivity) label(t *styles.Styles) string {
	marks := t.Display.Marks()
	switch a {
	case headerThinking:
		return marks.Dot + " thinking"
	case headerStreaming:
		return marks.Dot + " streaming"
	case headerRetrying:
		return marks.Dot + " retrying"
	case headerWaitingOnTool:
		return marks.Dot + " waiting on tool"
	case headerIdle:
		return marks.RadioOff + " idle"
	default:
		return ""
	}
}

// style colors the chip: an idle session is muted, a retry warns like the
// git working-tree count, and a tool wait is informational.
func (a headerActivity) style(t *styles.Styles) lipgloss.Style {
	switch a {
	case headerThinking, headerStreaming:
		return t.Header.Goal
	case headerRetrying:
		return t.Header.GitStatus
	case headerWaitingOnTool:
		return t.Header.GitRemote
	default:
		return t.Header.Percentage
	}
}

// headerView is the single set of inputs the compact status line
// describes: the session whose transcript is shown, the model behind it
// and the live agent state. It names the session explicitly so the line
// cannot keep describing the main session while a subagent's transcript
// is on screen.
type headerView struct {
	session     *session.Session
	agentType   string
	title       string
	breadcrumb  string
	diagnostics lsp.DiagnosticCounts
	activity    headerActivity
}

// headerState is the memo key for the rendered header line: everything
// renderHeaderState reads, in its cheapest comparable form. The
// diagnostics, git segment, token use, cost, title, activity and goal
// each move through their own watcher or message; the width changes
// through layout; the theme goes through refresh.
type headerState struct {
	breadcrumb  string
	diagnostics lsp.DiagnosticCounts
	cwd         string
	git         string
	title       string
	sessionID   string
	tokens      int64
	cost        float64
	estimated   bool
	goalActive  bool
	hasModel    bool
	modelID     string
	reasoning   string
	usable      int64
	activity    headerActivity
}

// newHeader creates a new header model.
func newHeader(com *common.Common) *header {
	h := &header{
		com: com,
	}
	h.refresh()
	return h
}

// refresh invalidates cached header state. Call after the theme changes.
func (h *header) refresh() {
	h.viewValid = false
}

// drawHeader draws the compact status line for the given session: working
// directory, git state, diagnostics, and context usage with model flush as
// one row directly above the editor. It renders in every state with an
// editor, landing included - only the session-scoped context usage needs a
// session, so the directory and branch are on screen from the first frame.
// diagnostics come from the UI's memoized LSP state: drawing runs on every
// frame and must not probe the workspace (a synchronous HTTP round-trip in
// client/server mode). breadcrumb is the parent-session breadcrumb shown
// when a child (subagent) session is being viewed, empty otherwise.
//
// It is the main-session shorthand for drawHeaderView; callers that can
// describe a viewed agent should build a headerView instead.
func (h *header) drawHeader(
	scr uv.Screen,
	area uv.Rectangle,
	session *session.Session,
	width int,
	diagnostics lsp.DiagnosticCounts,
	breadcrumb string,
) {
	view := headerView{
		session:     session,
		breadcrumb:  breadcrumb,
		diagnostics: diagnostics,
	}
	if session != nil {
		view.title = session.Title
	}
	h.drawHeaderView(scr, area, view)
}

// drawHeaderView draws the compact status line described by view. The
// state snapshot is the memo key, so every input the line renders from
// arrives here rather than being read live in Render.
func (h *header) drawHeaderView(scr uv.Screen, area uv.Rectangle, view headerView) {
	width := area.Dx()
	state := h.currentState(view)
	if !h.viewValid || h.viewWidth != width || h.viewState != state {
		h.view = h.renderLine(width, state)
		h.viewWidth = width
		h.viewState = state
		h.viewValid = true
	}
	uv.NewStyledString(h.view).Draw(scr, area)
}

// currentState snapshots the inputs the compact status line renders
// from. The state is the memo key, so every read here is one the line
// actually depends on; the git segment comes from the watcher's cache
// and the model from config, both cheap enough to read per frame. A
// viewed subagent supplies its own session and its agent type selects
// its model, so the numbers on screen describe the transcript on screen.
func (h *header) currentState(view headerView) headerState {
	const dirTrimLimit = 4
	cfg := h.com.Config()
	modelType := agentSelection(cfg, view.agentType)
	model := cfg.GetModelByType(modelType)

	state := headerState{
		breadcrumb:  view.breadcrumb,
		diagnostics: view.diagnostics,
		cwd:         fsext.DirTrim(home.Short(h.com.Workspace.WorkingDir()), dirTrimLimit),
		git:         gitSegment(h.com),
		title:       view.title,
		activity:    view.activity,
	}
	if state.title == "" && view.session != nil {
		state.title = view.session.Title
	}
	if view.session != nil {
		state.sessionID = view.session.ID
		state.tokens = view.session.CompletionTokens + view.session.PromptTokens
		state.cost = view.session.Cost
		state.estimated = view.session.EstimatedUsage
		state.goalActive = view.session.Goal.Active()
	}
	if model != nil {
		state.hasModel = true
		state.modelID = model.ID
		state.reasoning = reasoningState(cfg, modelType)
		state.usable = cfg.UsableContextWindowFor(modelType)
	}
	return state
}

// agentSelection resolves the model type an agent runs: the coder's
// when no agent type is given, and the coder's again when a type has no
// configuration of its own.
func agentSelection(cfg *config.Config, agentType string) config.SelectedModelType {
	agentCfg, ok := cfg.Agents[agentType]
	if !ok {
		agentCfg = cfg.Agents[config.AgentCoder]
	}
	return agentCfg.Model
}

// reasoningState describes the selected reasoning configuration the way
// the model picker does, so the two read the same. Empty when the model
// cannot reason.
func reasoningState(cfg *config.Config, modelType config.SelectedModelType) string {
	modelCfg, ok := cfg.Models[modelType]
	if !ok {
		return ""
	}
	catalogCfg := cfg.GetModelByType(modelType)
	if catalogCfg == nil || !catalogCfg.CanReason {
		return ""
	}
	if len(catalogCfg.ReasoningLevels) == 0 {
		if modelCfg.Think {
			return "Thinking On"
		}
		return "Thinking Off"
	}
	effort := cmp.Or(modelCfg.ReasoningEffort, catalog.DefaultReasoningLevel(catalogCfg.ReasoningLevels))
	return "Reasoning " + common.FormatReasoningEffort(effort)
}

// renderLine renders the compact status line: the two halves flush left
// and right with the gap spread between them; when the halves do not
// fit, the left side shrinks first so the usage and model stay visible,
// then whatever still overflows is truncated. The result carries the
// wrapper's horizontal padding.
func (h *header) renderLine(width int, state headerState) string {
	availWidth := width - leftPadding - rightPadding
	left, right := renderHeaderState(h.com.Styles, state)

	gap := availWidth - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		maxLeft := max(0, availWidth-lipgloss.Width(right)-1)
		left = ansi.Truncate(left, maxLeft, h.com.Styles.Display.Marks().Truncation)
		if lipgloss.Width(left)+lipgloss.Width(right) > availWidth {
			right = ansi.Truncate(right, max(0, availWidth-lipgloss.Width(left)), h.com.Styles.Display.Marks().Truncation)
		}
		gap = availWidth - lipgloss.Width(left) - lipgloss.Width(right)
	}

	line := left + strings.Repeat(" ", max(gap, 0)) + right

	return h.com.Styles.Header.Wrapper.Padding(0, rightPadding, 0, leftPadding).Render(line)
}

// renderHeaderState renders the two halves of the compact status line:
// the left (breadcrumb when viewing a child session, session title,
// working directory and git state) and the right (agent state, goal, LSP
// errors, tokens, cost, context usage with model, and reasoning). An
// empty half renders empty, never a bare separator.
func renderHeaderState(t *styles.Styles, state headerState) (left, right string) {
	// Left: breadcrumb, session title, working directory and git state.
	var leftParts []string
	if state.breadcrumb != "" {
		leftParts = append(leftParts, state.breadcrumb)
	}
	if state.title != "" {
		leftParts = append(leftParts, t.Header.Wrapper.Render(ansi.Truncate(state.title, titleWidth, t.Display.Marks().Truncation)))
	}
	leftParts = append(leftParts, t.Header.WorkingDir.Render(state.cwd))
	if state.git != "" {
		leftParts = append(leftParts, state.git)
	}

	// Right: live state, diagnostics, then what the session has spent.
	var rightParts []string
	// The chip is the persistent answer to "is it doing anything?", the
	// question the editor placeholder and spinners only answer while in
	// view.
	if label := state.activity.label(t); label != "" {
		rightParts = append(rightParts, state.activity.style(t).Render(label))
	}
	// An active goal means the agent will keep taking turns on its own,
	// which is worth knowing before typing into the session.
	if state.goalActive {
		rightParts = append(rightParts, t.Header.Goal.Render(t.Display.Marks().Dot+" goal"))
	}
	// Diagnostics are shown broken down by severity, the same rendered
	// form the LSP section uses; the all-clear case renders nothing.
	if diagnostics := lspDiagnostics(t, severityCounts(state.diagnostics)); diagnostics != "" {
		rightParts = append(rightParts, diagnostics)
	}

	if state.sessionID != "" {
		// Token use is the absolute count behind the percentage, so the
		// size of the conversation is readable even when the window is
		// not known.
		if state.tokens > 0 {
			rightParts = append(rightParts, t.Header.Percentage.Render(common.FormatTokens(state.tokens)))
		}
		if state.cost > 0 {
			rightParts = append(rightParts, t.Header.Percentage.Render(fmt.Sprintf("$%.2f", state.cost)))
		}
	}

	if state.hasModel {
		// Measured against the usable window, not the raw one: max_tokens is
		// reserved from the same window, so a percentage of the raw number
		// reads lower than the share of the budget actually spent.
		if state.sessionID != "" && state.usable > 0 {
			percentage := (float64(state.tokens) / float64(state.usable)) * 100
			// The model ID rides beside the context percentage so the
			// line shows what is answering, not just how full it is.
			percentageText := fmt.Sprintf("%d%% %s", int(percentage), state.modelID)
			if state.estimated {
				percentageText = "~" + percentageText
			}
			rightParts = append(rightParts, t.Header.Percentage.Render(percentageText))
		} else {
			// No session yet (landing): the line still shows what will
			// answer, just without a context percentage.
			rightParts = append(rightParts, t.Header.Percentage.Render(state.modelID))
		}
		if state.reasoning != "" {
			rightParts = append(rightParts, t.Header.Percentage.Render(state.reasoning))
		}
	}

	dot := t.Header.Separator.Render(" " + t.Display.Marks().Separator + " ")
	left = strings.Join(leftParts, dot)
	if len(rightParts) == 0 {
		return left, ""
	}
	right = strings.Join(rightParts, dot)
	if left != "" {
		right = dot + right
	}
	return left, right
}

// headerView snapshots what the compact status line describes for the
// session on screen: the main session, or the subagent whose transcript
// is shown. width sizes the breadcrumb so the line stays one row.
func (m *UI) headerView(width int) headerView {
	view := headerView{
		session:     m.session,
		breadcrumb:  parentBreadcrumbLine(m.com.Styles, m.subagentColor, m.parentTitle, width),
		diagnostics: m.lspDiagnosticTotals(),
		activity:    m.headerActivity(),
	}
	childID := m.agentView.shown
	if childID == "" {
		if m.session != nil {
			view.title = m.session.Title
		}
		return view
	}
	// The child's session record is not held in memory, so the line is
	// built from the strip's row and the runtime's live token counts.
	// Cost is derived from those counts at the model's published
	// prices; it tracks the session without a probe on the draw path.
	child := &session.Session{ID: childID}
	if task := m.agentTaskByChildSession(childID); task != nil {
		view.agentType = task.agentType
		child.Title = task.description
	}
	view.title = child.Title
	for _, info := range m.runningSubagents {
		if info.ChildSessionID != childID {
			continue
		}
		child.PromptTokens = info.PromptTokens
		child.CompletionTokens = info.CompletionTokens
		if model := m.com.Config().GetModelByType(agentSelection(m.com.Config(), view.agentType)); model != nil {
			child.Cost = float64(info.PromptTokens)/1_000_000*model.CostPer1MIn +
				float64(info.CompletionTokens)/1_000_000*model.CostPer1MOut
		}
		break
	}
	view.session = child
	return view
}

// headerActivity derives the chip's state from what the model already
// knows: a retry notice or retrying task, the newest transcript item,
// and whether the shown session is busy. The newest item is what the
// turn is doing now; an older running tool is not.
func (m *UI) headerActivity() headerActivity {
	if m.retryNotice || m.anyRetryingTask() {
		return headerRetrying
	}
	if m.chat != nil && m.chat.list != nil && m.chat.list.Len() > 0 {
		switch item := m.chat.list.ItemAt(m.chat.list.Len() - 1).(type) {
		case *chat.ToolGroupMessageItem:
			if item.Spinning() {
				return headerWaitingOnTool
			}
		case chat.ToolMessageItem:
			if item.EffectiveStatus() == chat.ToolStatusRunning {
				return headerWaitingOnTool
			}
		case *chat.AssistantMessageItem:
			if item.IsLiveThinking() {
				return headerThinking
			}
		}
	}
	if m.viewedSessionBusy() {
		return headerStreaming
	}
	return headerIdle
}

// anyRetryingTask reports whether any tracked subagent is backing off.
func (m *UI) anyRetryingTask() bool {
	for _, task := range m.agentTasks {
		if task.status == subagents.StatusRetrying {
			return true
		}
	}
	for _, info := range m.runningSubagents {
		if info.Status == subagents.StatusRetrying {
			return true
		}
	}
	return false
}

// viewedSessionBusy reports whether the session on screen still has work
// in flight. A viewed agent runs independently of the main session's
// busy flag, so it reads the agent's own row instead.
func (m *UI) viewedSessionBusy() bool {
	if m.agentView.shown == "" {
		return m.isAgentBusy()
	}
	if task := m.agentTaskByChildSession(m.agentView.shown); task != nil {
		return task.spinning()
	}
	return m.chat != nil && m.chat.hasVisibleAnimation()
}
