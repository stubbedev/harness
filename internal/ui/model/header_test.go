package model

import (
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/config"
	csync "github.com/stubbedev/harness/internal/csync"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/workspace"
)

type headerWorkspace struct {
	workspace.Workspace
	cfg *config.Config
}

func (w *headerWorkspace) Config() *config.Config {
	if w.cfg != nil {
		return w.cfg
	}
	return &config.Config{}
}

// drawHeaderLine renders the compact header into a fresh screen buffer
// and returns its single row, styles stripped.
func drawHeaderLine(t *testing.T, com *common.Common, sess *session.Session, diagnostics lsp.DiagnosticCounts) string {
	t.Helper()
	const w = 120
	scr := uv.NewScreenBuffer(w, 1)
	newHeader(com).drawHeader(scr, uv.Rect(0, 0, w, 1), sess, w, diagnostics, "")
	return strings.TrimRight(ansi.Strip(scr.Render()), " ")
}

// headerTestCommon builds the common state the header renders from: a
// config-bearing workspace, since the header also reads the agent's
// model and context window.
func headerTestCommon() *common.Common {
	return common.DefaultCommon(&headerWorkspace{Workspace: &countingWorkspace{ready: true}})
}

// TestHeaderDiagnosticsBreakDownBySeverity pins the header's diagnostic
// hint to the per-severity form the details view uses: 1 error, 2
// warnings and 3 hints render as E1 W2 H3 - not the old total badge
// ("E6") that passed a warning count off as errors.
func TestHeaderDiagnosticsBreakDownBySeverity(t *testing.T) {
	t.Parallel()

	sess := &session.Session{ID: "s1"}
	line := drawHeaderLine(t, headerTestCommon(), sess, lsp.DiagnosticCounts{Error: 1, Warning: 2, Hint: 3})
	require.Contains(t, line, "E1")
	require.Contains(t, line, "W2")
	require.Contains(t, line, "H3")
	require.NotContains(t, line, "E6")
}

// TestHeaderDiagnosticsAllClearRendersNothing pins that a session with
// no diagnostics shows no diagnostic hint at all.
func TestHeaderDiagnosticsAllClearRendersNothing(t *testing.T) {
	t.Parallel()

	sess := &session.Session{ID: "s1"}
	line := drawHeaderLine(t, headerTestCommon(), sess, lsp.DiagnosticCounts{})
	require.NotContains(t, line, "E0")
}

// TestHeaderRendersWithoutSession pins the landing behavior: the status
// line renders before any session exists, so the working directory and
// git branch are on screen from the first frame instead of appearing
// only after the first message creates a session.
func TestHeaderRendersWithoutSession(t *testing.T) {
	t.Parallel()

	line := drawHeaderLine(t, headerTestCommon(), nil, lsp.DiagnosticCounts{Error: 1})
	require.Contains(t, line, "E1", "the status line must render before a session exists")
}

// TestHeaderCarriesNoDetailsHint pins that the session-details toggle is
// hinted on the bottom help row (see help_hints_test.go), never inside
// the status line itself.
func TestHeaderCarriesNoDetailsHint(t *testing.T) {
	t.Parallel()

	sess := &session.Session{ID: "s1"}
	line := drawHeaderLine(t, headerTestCommon(), sess, lsp.DiagnosticCounts{})
	require.NotContains(t, line, "ctrl+d")
	require.NotContains(t, line, "details")
}

// drawHeaderViewLine renders a headerView into a fresh screen buffer and
// returns its single row, styles stripped.
func drawHeaderViewLine(t *testing.T, com *common.Common, view headerView) string {
	t.Helper()
	const w = 140
	scr := uv.NewScreenBuffer(w, 1)
	newHeader(com).drawHeaderView(scr, uv.Rect(0, 0, w, 1), view)
	return strings.TrimRight(ansi.Strip(scr.Render()), " ")
}

// headerTestConfig builds a config with a reasoning coder model and a
// separate small model for the fast agent, so a viewed agent's model is
// distinguishable from the main session's.
func headerTestConfig() *config.Config {
	providers := csync.NewMap[catalog.InferenceProvider, config.ProviderConfig]()
	providers.Set("p", config.ProviderConfig{
		ID: "p",
		Models: []catalog.Model{
			{ID: "coder-model", ContextWindow: 200_000, CanReason: true, ReasoningLevels: []string{"low", "medium", "high"}},
			{ID: "fast-model", ContextWindow: 100_000},
		},
	})
	return &config.Config{
		Models: map[config.SelectedModelType]config.SelectedModel{
			config.SelectedModelTypeLarge: {Provider: "p", Model: "coder-model", ReasoningEffort: "high"},
			config.SelectedModelTypeSmall: {Provider: "p", Model: "fast-model"},
		},
		Providers: providers,
		Agents: map[string]config.Agent{
			config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			config.AgentFast:  {Model: config.SelectedModelTypeSmall},
		},
	}
}

// TestHeaderShowsTitleTokensCostAndReasoning pins the compact line's
// session-level facts: the title identifies the conversation, and the
// absolute tokens, cost and reasoning setup sit beside the context
// percentage instead of living only in the details dialog.
func TestHeaderShowsTitleTokensCostAndReasoning(t *testing.T) {
	t.Parallel()

	com := common.DefaultCommon(&headerWorkspace{Workspace: &countingWorkspace{ready: true}, cfg: headerTestConfig()})
	sess := &session.Session{
		ID:               "s1",
		Title:            "Refactor the auth flow",
		PromptTokens:     3_000,
		CompletionTokens: 400,
		Cost:             0.45,
	}
	line := drawHeaderViewLine(t, com, headerView{
		session:  sess,
		title:    sess.Title,
		activity: headerStreaming,
	})

	require.Contains(t, line, "Refactor the auth flow", "the session title identifies the conversation")
	require.Contains(t, line, "3.4k tok", "absolute token use sits on the line")
	require.Contains(t, line, "$0.45", "spend sits on the line")
	require.Contains(t, line, "coder-model")
	require.Contains(t, line, "Reasoning High", "the reasoning setup is shown")
	require.Contains(t, line, "● streaming", "the state chip shows a busy turn")
}

// TestHeaderDescribesViewedAgent pins that the line follows the transcript:
// when a subagent's session is on screen its own title, session numbers
// and the model its agent type selects are shown, not the main session's.
func TestHeaderDescribesViewedAgent(t *testing.T) {
	t.Parallel()

	com := common.DefaultCommon(&headerWorkspace{Workspace: &countingWorkspace{ready: true}, cfg: headerTestConfig()})
	child := &session.Session{
		ID:               "child",
		Title:            "Child audit",
		PromptTokens:     1_000,
		CompletionTokens: 234,
		Cost:             0.01,
	}
	line := drawHeaderViewLine(t, com, headerView{
		session:   child,
		title:     child.Title,
		agentType: config.AgentFast,
		activity:  headerIdle,
	})

	require.Contains(t, line, "Child audit")
	require.Contains(t, line, "1.2k tok", "the viewed agent's own token use is shown")
	require.Contains(t, line, "$0.01")
	require.Contains(t, line, "fast-model", "the subagent's model, not the coder's")
	require.NotContains(t, line, "coder-model")
	require.Contains(t, line, "○ idle")
}

// TestHeaderStateChip pins the chip's five persistent states.
func TestHeaderStateChip(t *testing.T) {
	t.Parallel()

	com := headerTestCommon()
	for _, tc := range []struct {
		activity headerActivity
		want     string
	}{
		{headerIdle, "○ idle"},
		{headerThinking, "● thinking"},
		{headerStreaming, "● streaming"},
		{headerRetrying, "● retrying"},
		{headerWaitingOnTool, "● waiting on tool"},
	} {
		line := drawHeaderViewLine(t, com, headerView{activity: tc.activity})
		require.Contains(t, line, tc.want)
	}
}

// TestHeaderEmptyRightHalfHasNoSeparator pins that a line with nothing
// on the right ends at the left half instead of dangling a separator.
func TestHeaderEmptyRightHalfHasNoSeparator(t *testing.T) {
	t.Parallel()

	line := drawHeaderViewLine(t, headerTestCommon(), headerView{})
	require.NotContains(t, line, "•", "an empty right half leaves no separator behind")
}

// TestHeaderViewMemoKeysOnExtendedState pins that the session title,
// activity, tokens and cost are part of the memo key: changing any of
// them re-renders the line instead of serving a stale frame.
func TestHeaderViewMemoKeysOnExtendedState(t *testing.T) {
	t.Parallel()

	com := common.DefaultCommon(&headerWorkspace{Workspace: &countingWorkspace{ready: true}, cfg: headerTestConfig()})
	h := newHeader(com)
	sess := &session.Session{ID: "s1", Title: "first", PromptTokens: 100, Cost: 0.10}

	draw := func(view headerView) string {
		scr := uv.NewScreenBuffer(140, 1)
		h.drawHeaderView(scr, uv.Rect(0, 0, 140, 1), view)
		return scr.Render()
	}

	base := headerView{session: sess, title: sess.Title, activity: headerIdle}
	first := draw(base)
	require.Equal(t, first, draw(base), "an unchanged view is served from the memo")

	busy := base
	busy.activity = headerThinking
	require.NotEqual(t, first, draw(busy), "the activity is part of the memo key")

	renamed := base
	renamed.title = "second"
	require.NotEqual(t, first, draw(renamed), "the title is part of the memo key")

	priced := base
	costly := *sess
	costly.Cost = 0.99
	priced.session = &costly
	require.NotEqual(t, first, draw(priced), "the cost is part of the memo key")
}
