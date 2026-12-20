package model

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"maps"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stubbedev/harness/internal/envvars"

	"charm.land/bubbles/v2/cursor"
	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
	"github.com/charmbracelet/ultraviolet/screen"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/editor"
	xstrings "github.com/charmbracelet/x/exp/strings"
	"github.com/stubbedev/harness/internal/agent/notify"
	agenttools "github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/agent/tools/mcp"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/checkpoints"
	"github.com/stubbedev/harness/internal/clipboard"
	"github.com/stubbedev/harness/internal/commands"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/fsext"
	"github.com/stubbedev/harness/internal/history"
	"github.com/stubbedev/harness/internal/home"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/skills"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/completions"
	"github.com/stubbedev/harness/internal/ui/dialog"

	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/notification"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/ui/util"
	"github.com/stubbedev/harness/internal/update"
	"github.com/stubbedev/harness/internal/workspace"
)

// Session details panel max height.
const sessionDetailsMaxHeight = 20

// TextareaMaxHeight is the maximum height of the prompt textarea.
const TextareaMaxHeight = 15

// editorFrameRows is the height of the editor's frame: one rule line
// above the content and one below it. drawEditorArea draws them and
// generateLayout reserves them; editorContentOrigin derives the
// content's top from the same knowledge.
const editorFrameRows = 2

// TextareaMinHeight is the minimum height of the prompt textarea when
// options.tui.textarea_min_height is unset; the live value comes from
// TUIOptions.MinTextareaHeight.
const TextareaMinHeight = config.DefaultTextareaMinHeight

const (
	// statusRows is the compact status line's height, one row directly
	// above the editor in every state that has an editor.
	statusRows = 1
	// minChatRows is the transcript height every layout leaves when the
	// terminal can pay for it: one row of conversation plus the row of
	// bottom margin main gives up.
	minChatRows = 2
)

// uiFocusState represents the current focus state of the UI.
type uiFocusState uint8

// Possible uiFocusState values.
const (
	uiFocusNone uiFocusState = iota
	uiFocusEditor
	uiFocusMain
	uiFocusTasks
)

type uiState uint8

// Possible uiState values.
const (
	uiLanding uiState = iota
	uiChat
)

type openEditorMsg struct {
	Text  string
	Shell bool
}

// rewindSession performs the rewind on a background command and, for
// modes that restore the conversation, refills the editor with the
// rewound prompt so it can be edited and re-sent. It mirrors
// exportConversationToFile's error reporting.
func (m *UI) rewindSession(sessionID, messageID, prompt string, mode checkpoints.Mode) tea.Cmd {
	return func() tea.Msg {
		err := m.com.Workspace.Rewind(context.Background(), sessionID, messageID, mode)
		if err != nil {
			return util.CmdHandler(util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("Rewind failed: %v", err),
			})()
		}
		if mode != checkpoints.ModeFiles {
			return tea.Sequence(
				func() tea.Msg { return openEditorMsg{Text: prompt} },
				util.ReportInfo("Rewound. Resend or edit the restored prompt."),
			)()
		}
		return util.ReportInfo("Working tree restored from checkpoint.")()
	}
}

type shellResultMsg struct {
	PendingID string // ID of the pending ShellItem to update.
	SessionID string // Session the command ran in.
	Command   string
	Output    string
	ExitCode  int
	// Err is why the command could not run; Output and ExitCode are
	// meaningless when it is set.
	Err error
}

// shellStreamMsg carries incremental output from a streaming shell command.
type shellStreamMsg struct {
	PendingID string
	Chunk     string
	streamCh  <-chan string // unexported; used to continue draining
}

type (
	// userCommandsLoadedMsg is sent when user commands are loaded.
	userCommandsLoadedMsg struct {
		Commands []commands.CustomCommand
	}
	// mcpPromptsLoadedMsg is sent when mcp prompts are loaded.
	mcpPromptsLoadedMsg struct {
		Prompts []commands.MCPPrompt
	}
	// mcpStateChangedMsg is sent when there is a change in MCP client states.
	mcpStateChangedMsg struct {
		states      map[string]mcp.ClientInfo
		pendingAuth []mcp.PendingAuthServer
	}
	// sendMessageMsg is sent to send a message. A set Name marks the
	// content as a named prompt invocation (custom command, MCP prompt
	// or extension command), the one place that wraps it for the
	// transcript's compact rendering.
	sendMessageMsg struct {
		Name        string
		Content     string
		Attachments []message.Attachment
	}

	// copyChatHighlightMsg is sent to copy the current chat highlight to clipboard.
	copyChatHighlightMsg struct{}

	// sessionFilesUpdatesMsg is sent when the files for this session have been updated
	sessionFilesUpdatesMsg struct {
		// forSession is the session the files were loaded for; a result
		// that raced a session switch is discarded.
		forSession   string
		sessionFiles []SessionFile
		err          error
	}

	// clearChatMouseMsg clears the chat's mouse selection state once a
	// copy to the clipboard has finished.
	clearChatMouseMsg struct{}
	// parentTitleMsg is sent when the parent session metadata has been
	// fetched: the title for the breadcrumb and this child's subagent color.
	parentTitleMsg struct {
		// forSession is the child session the fetch was scoped to; a result
		// that raced a session switch (the user navigated away before it
		// resolved) is discarded rather than applied, mirroring
		// promptQueueMsg.forSession.
		forSession string
		title      string
		color      string
	}

	// runningSubagentsMsg carries the refreshed running-subagent list,
	// resolved off the Update path to keep DB IO out of the message loop.
	runningSubagentsMsg struct {
		// forSession is the session the fetch was scoped to; a result that
		// raced a session switch (the user navigated away before this
		// resolved) is discarded rather than applied, mirroring
		// promptQueueMsg.forSession.
		forSession string
		list       []workspace.RunningSubagentInfo
	}

	// runningJobsMsg carries the refreshed background-job list,
	// resolved off the Update path.
	runningJobsMsg struct {
		// forSession is the session the fetch was scoped to; a result
		// that raced a session switch is discarded rather than applied.
		forSession string
		list       []workspace.RunningJobInfo
	}
)

// UI represents the main user interface model.
type UI struct {
	com     *common.Common
	session *session.Session
	// sessionLoadRequested is the session the latest loadSession asked
	// for, empty once a new session is started instead. A loadSessionMsg
	// for any other session lost a race against a newer switch and is
	// discarded rather than painted over it.
	sessionLoadRequested string
	sessionFiles         []SessionFile
	// sessionFilesLoading is the session whose file list is being
	// loaded, empty when no load is in flight; sessionFilesStale records
	// that a file event arrived during that load. A burst of writes then
	// costs one reload after the one running, not one reload per write
	// (see handleFileEvent).
	sessionFilesLoading string
	sessionFilesStale   bool

	// keeps track of read files while we don't have a session id
	sessionFileReads []string

	// initialSessionID is set when loading a specific session on startup.
	initialSessionID string
	// continueLastSession is set to continue the most recent session on startup.
	continueLastSession bool

	lastUserMessageTime int64

	// The width and height of the terminal in cells.
	width  int
	height int
	layout uiLayout
	// layoutMemo shares one layout between Update and Draw: both derive
	// the same spec from the same state, so the second pass of a frame
	// reuses the first pass's result instead of solving it again.
	layoutMemo layoutMemo

	// debugFrame draws the frame-change swatch. The env flag is read once
	// here rather than on every frame: Draw runs on the render path and
	// an environment lookup per frame is a needless syscall there.
	debugFrame bool

	// landingMark caches the landing page's placed letter mark against
	// the terminal size: typing grows the editor and shrinks the main
	// area, and the mark must not re-center on every keystroke - only a
	// resize recomputes its position. See landing.go.
	landingMarkSize image.Point
	landingMarkView string

	// landingViewMemo caches the assembled landing block against the
	// inputs it is built from, so a repaint that changes nothing visible
	// reuses it instead of re-measuring every line through lipgloss.
	landingViewMemo landingViewMemo
	landingRecent   landingRecentSessions

	// mouseEnabled controls whether Bubble Tea mouse reporting is active.
	// When false, the terminal emulator (or tmux) handles text selection,
	// copy/paste, right-click, and scrolling instead of Harness.
	mouseEnabled bool

	// themeKey identifies the currently applied theme so applyTheme can
	// skip the expensive style rebuild when switching to a provider that
	// resolves to the same theme.
	themeKey string

	// themePreview is live only while the theme picker is open; see
	// [themePreview] and [UI.previewTheme].
	themePreview themePreview

	focus uiFocusState
	state uiState

	// Frame memoization (see framecache.go). scrollOnlyUpdate is set by
	// handlers that change nothing but the chat scroll position; frameDirty
	// overrides it when a layout change happens in the same update.
	frames           *frameCache
	base             frameBase
	canvas           uv.ScreenBuffer
	scrollOnlyUpdate bool
	frameDirty       bool
	frameSkipPut     bool
	frameGCArmed     bool

	keyMap KeyMap
	keyenh tea.KeyboardEnhancementsMsg

	dialog *dialog.Overlay
	status *Status

	esc      timedArm[int]
	stopping bool
	stopDone chan struct{}
	// quitArm is set once the quit key has been pressed, arming the
	// double-press quit window.
	quitArm timedArm[bool]

	// bangMode tracks whether the editor is in bang (!) shell mode.
	bangMode     bool
	bangWasEmpty bool // true when bang prompt became empty on last keystroke

	// pendingBangCommand holds a shell command that was issued before
	// the session finished loading. The loadSessionMsg handler creates
	// the pending UI item and starts execution once the chat list is
	// stable, eliminating races between session load and shell output.
	pendingBangCommand string

	// submitPending is set while an editor submit waits for its readiness
	// check, so a repeated enter cannot send the same draft twice.
	submitPending bool
	// newSessionStarts holds the prompts and shell commands waiting for
	// the session being created for them; non-empty exactly while that
	// creation is in flight.
	newSessionStarts []sessionStart

	// bangRuns holds the running bang-mode shell commands, keyed by their
	// pending item's ID. Added by runShellCommand, removed by
	// shellResultMsg. Only the current session's runs count for
	// isAgentBusy and stopAgent, so Escape works for bang commands the
	// same way it does for agent runs without reaching into another
	// session.
	bangRuns map[string]bangRun

	header *header

	// sendProgressBar instructs the TUI to send progress bar updates to the
	// terminal.
	sendProgressBar    bool
	progressBarEnabled bool

	// caps hold different terminal capabilities that we query for.
	caps common.Capabilities

	images *common.ImageStore

	// Editor components
	textarea textarea.Model

	// editorCellMemo remembers the last cell resolved for a position in
	// a draft, so a held edge key does not walk the draft for it again.
	editorCellMemo editorCellMemo

	// textareaMouseSelecting tracks whether a mouse selection gesture is
	// currently in progress within the textarea (left button held after a
	// click inside the textarea region).
	textareaMouseSelecting bool

	// Active inline editor replaces the textarea when non-nil.
	activeInline dialog.InlineEditor
	// inlineCursor stores the cursor from the last inline editor
	// Draw call, used by the cursor positioning logic below.
	inlineCursor *tea.Cursor

	// inlineAttachments holds attachments referenced inline in the
	// editor - a paste by its placeholder token, a mention by the text
	// it inserted - keyed by the reference text. See paste.go.
	inlineAttachments map[string]inlineEntry

	// strip lists the draft's images in the order the draft references
	// them, refreshed whenever the draft may have changed.
	strip []stripImage
	// draftImages are the draft's images still decoding, by source;
	// imageDecodes the decodes not yet handed to the runtime.
	draftImages  map[*common.ImageSource]*draftImage
	imageDecodes []tea.Cmd

	readyPlaceholder   string
	workingPlaceholder string

	// completionsStartIndex is the offset of the '@' that opened the
	// mention picker; the picked mention replaces that '@' from there.
	// The picker itself is the shared dialog (dialog.MentionPicker).
	completionsStartIndex int

	// commandPicker lists the commands a partial "/name" in the editor
	// could become.
	commandPicker commandPicker

	// Chat components
	chat *Chat

	// lspStates / lspDiagnostics memoize the workspace LSP state and
	// per-server severity counts (each probe behind them is a synchronous
	// HTTP round-trip in client/server mode, and the sidebar, landing view,
	// and compact header render them every frame). LSP events refresh them
	// off-thread with a TTL backstop; see lsp.go. lspFileDiagnostics adds
	// the per-file breakdown that the transcript's diagnostics items
	// overlay onto their reports.
	lspStates          map[string]lsp.ClientInfo
	lspDiagnostics     map[string]lsp.DiagnosticCounts
	lspFileDiagnostics map[string]lsp.DiagnosticCounts
	lspFetchInFlight   bool
	// lspRefreshQueued records that an LSP event arrived while a fetch was
	// already in flight; applyLSPStates re-dispatches so the freshest state
	// still lands.
	lspRefreshQueued bool
	lspCheckedAt     time.Time

	// mcp
	mcpStates map[string]mcp.ClientInfo

	// skills
	skillStates []*skills.SkillState

	// runningSubagents holds the live subagent list for the current session,
	// refreshed on each RuntimeEvent.
	runningSubagents []workspace.RunningSubagentInfo

	// knownChildSessionIDs accumulates child (subagent) session IDs seen via
	// subagents.RuntimeEvent for the currently-viewed session. Gates live
	// history.File events in handleFileEvent (internal/ui/model/session.go)
	// without a DB round trip per event. Entries are only added, never
	// removed, so a child that already finished is still recognized for
	// file events that arrive just after RuntimeEvent's Finished drops it
	// from Entries.
	knownChildSessionIDs map[string]bool

	// Subagents — cached at init, static for session lifetime.
	activeSubagentItems []completions.SubagentCompletionValue
	activeSubagentNames map[string]bool

	// Notification state
	notifyBackend       notification.Backend
	notifyWindowFocused bool
	// custom commands & mcp commands
	customCommands []commands.CustomCommand
	mcpPrompts     []commands.MCPPrompt

	// Background tasks render in a strip under the chat, not in the
	// transcript. agentTasks is insertion-ordered and jobTasks oldest
	// first; taskRows maps rendered strip rows back to their rows for
	// click handling.
	agentTasks  []*agentTask
	jobTasks    []jobTask
	taskRows    []taskRow
	taskSpinner spinner.Model
	tasksView   string
	// taskHoverY is the strip line under the pointer, or -1. It is
	// derived from the pointer on every motion and resolved against the
	// rows the current frame renders, so reaping agents cannot leave the
	// hover on a different row.
	taskHoverY int
	// reapedAgentTasks records the dispatches whose task
	// was already reaped (result landed or terminal runtime status).
	// Assistant-message updates keep arriving after that — the step-finish
	// update publishes after its tool results — and would otherwise
	// resurrect the finished dispatch as a running task.
	reapedAgentTasks reapedDispatches
	// lastTasksReconcile paces the periodic running-list refresh while
	// tasks spin (see the spinner tick handler): a terminal RuntimeEvent
	// lost in flight would otherwise leave a spinner that nothing ever
	// settles, because no further event for that child arrives.
	lastTasksReconcile time.Time
	// taskCursor drives keyboard navigation of the strip; it indexes
	// the combined row list (the pinned Main row while an agent is
	// viewed, then the tasks).
	taskCursor int
	// lastTaskFocusKey is the row the cursor last rested on while the
	// strip was focused, so focus can return to it after reaps shift
	// the indices.
	lastTaskFocusKey string
	// agentView tracks which session the transcript renders (shown)
	// and which it has been asked to render (requested). A difference
	// is an in-flight switch: the old view stays visible until the new
	// session's transcript is fully fetched, so a switch never shows a
	// half-populated screen. Empty strings mean the main session.
	agentView agentViewRef
	// promptQueueItems is the one record of the session's queued
	// prompts: the authoritative list the workspace reports, extended
	// at submit time by the prompts this client queued itself (see
	// queued_prompts.go). It is event-driven with a TTL backstop,
	// fetched off-thread by dispatchPromptQueueRefresh (see
	// workspace_cache.go).
	promptQueueItems []string
	// promptQueueConfirmed is how many leading promptQueueItems an
	// authoritative fetch reported; the rest are the optimistic overlay
	// no fetch has confirmed yet.
	promptQueueConfirmed int
	promptQueueCheckedAt time.Time
	promptQueueInFlight  bool
	// promptQueueGen is bumped by every queue state transition; an
	// in-flight fetch captures it at dispatch and its result is discarded
	// if the generation has moved on (see workspace_cache.go).
	promptQueueGen uint64
	// pendingModelAction holds a model or reasoning-effort selection made
	// while the agent was mid-turn. The in-flight turn keeps the model it
	// started with; the queued action is re-dispatched when the turn
	// finishes, so the choice applies at the next turn.
	pendingModelAction tea.Msg
	rejectedProviders  map[catalog.InferenceProvider]bool
	// queuedPromptItem is the single transcript placeholder for prompts
	// queued behind the running turn (see queued_prompts.go), joining
	// every queued prompt into one entry. It is UI-local: nothing
	// persists until the agent dequeues the queue.
	queuedPromptItem *chat.QueuedMessageItem
	queuedPromptSeq  int
	// queuedPromptsSession is the session the queue belongs to; the
	// placeholder belongs to that session's main transcript only.
	queuedPromptsSession string
	// agentBusyCache memoizes whether the current session is busy, the
	// workspace busy probe (a synchronous HTTP round-trip in
	// client/server mode). Reads never probe; refreshes happen off-thread
	// (see workspace_cache.go). While an agent's transcript is shown it
	// still describes the main session: the agent runs under it, stop
	// cancels it and idle-only actions act on it.
	agentBusyCache ttlCache
	// anyAgentBusy is whether any session has a request in flight, from
	// the same probe. Only what acts on the whole process reads it (see
	// isAnyAgentBusy).
	anyAgentBusy      bool
	busyFetchInFlight bool
	// agentReady / agentModel memoize the coordinator readiness and
	// selected model (AgentIsReady/AgentModel are synchronous HTTP GETs in
	// client/server mode, and modelInfo renders them every frame). Seeded
	// once at construction and refreshed by the same off-thread probe as
	// agentBusyCache.
	agentReady bool
	agentModel workspace.AgentModel
	// busyFetchGen is bumped by every busy/permission state transition;
	// like promptQueueGen it lets a stale in-flight probe result be
	// discarded and re-fetched instead of clobbering newer state.
	busyFetchGen uint64

	// retryNotice tracks whether the status bar currently shows a
	// provider-retry notice. It is set on TypeAgentRetrying and
	// cleared on the next sign of progress (message, new turn,
	// session switch) so a stale backoff note never lingers.
	retryNotice bool
	// retryNoticeSession is the session whose provider request is backing
	// off. A sub-agent's retry pins the same notice, so progress is judged
	// against that session rather than the one on screen: the main turn
	// may already be idle.
	retryNoticeSession string

	// mouse highlighting related state
	lastClickTime time.Time
	hoverX        int
	hoverY        int

	// Prompt history for up/down navigation through previous messages.
	promptHistory struct {
		messages []message.PromptHistoryEntry
		// pos is the browsing position: 0 is the draft (not browsing),
		// n > 0 shows messages[n-1]. The zero value is therefore "not
		// browsing" before any history has loaded.
		pos   int
		draft message.PromptHistoryEntry
	}

	// historySearch is the editor's searchable prompt history (see
	// openHistorySearch).
	historySearch completions.HistorySearch

	// transcriptSearch is the search over the rendered conversation (see
	// openTranscriptSearch).
	transcriptSearch transcriptSearch

	// drafts holds the editor draft of every session the user left,
	// keyed by session ID (empty for the landing screen, which is the
	// editor belonging to no session yet). A switch replaces the editor
	// the way it replaces the transcript, and going back puts the draft
	// back; see saveDraft and applyDraft.
	drafts sessionDrafts

	// parentTitle holds the resolved parent session title for the breadcrumb.
	// subagentColor holds this child session's subagent color, looked up from
	// the runtime when the session loads.
	parentTitle   string
	subagentColor string
}

// New creates a new instance of the [UI] model.
func New(com *common.Common, initialSessionID string, continueLast bool) *UI {
	// The keymap is built before the components that copy bindings out of
	// it (the textarea's select-all, the chat items' copy/scroll keys), so
	// user overrides from options.tui.keybinds reach every consumer.
	keyMap := *com.KeyMap()
	// Floating dialogs anchor to the bottom edge (which-key style) unless
	// the user asked for the top-floating noice.nvim placement.
	dialog.InstallPlacement(com.Config().Options.TUI.Placement())

	// Editor components
	ta := textarea.New()
	ta.SetStyles(com.Styles.Editor.Textarea)
	ta.ShowLineNumbers = false
	ta.CharLimit = -1
	// The caret is drawn as part of the frame (bubbles' virtual cursor)
	// rather than driven through the terminal's hide/show cursor
	// protocol: streaming repaints hide and re-show a protocol cursor on
	// every frame, which resets its blink phase and reads as the caret
	// vanishing from a focused editor. A drawn caret is immune to that
	// churn; its blink ticks reach the textarea through Update.
	ta.SetVirtualCursor(true)
	ta.DynamicHeight = true
	ta.MinHeight = com.Config().Options.TUI.MinTextareaHeight()
	ta.MaxHeight = TextareaMaxHeight
	bindEditorKeys(&ta, keyMap)
	ta.Focus()

	// The transcript's configuration (compact mode, diff layout, glyph,
	// animation and colour settings) is resolved once here and carried by
	// the chat and the items it builds, so no consumer reads the raw
	// option and drifts from the rest.
	chatOpts := ChatOptionsFor(com.Config())
	images := common.NewImageStore(uint8(rand.Intn(256)))
	ch := NewChat(com, chatOpts, images)
	ch.SetItemKeymap(chat.ItemKeymap{
		Copy:        keyMap.Chat.Copy,
		ScrollLeft:  keyMap.Chat.ScrollLeft,
		ScrollRight: keyMap.Chat.ScrollRight,
	})

	taskSpinner := spinner.New(
		spinner.WithSpinner(spinner.MiniDot),
		// The running status borrows the tool group's "Running" verb
		// style, so a spinning subagent reads like a spinning tool call.
		spinner.WithStyle(com.Styles.Tool.NamePending),
	)

	header := newHeader(com)

	ui := &UI{
		com:                 com,
		dialog:              dialog.NewOverlay(),
		keyMap:              keyMap,
		debugFrame:          os.Getenv(envvars.UIDebug) == "true",
		textarea:            ta,
		chat:                ch,
		images:              images,
		header:              header,
		taskSpinner:         taskSpinner,
		frames:              newFrameCache(frameCacheTTL, frameCacheMaxEntries),
		lspStates:           make(map[string]lsp.ClientInfo),
		mcpStates:           make(map[string]mcp.ClientInfo),
		notifyBackend:       notification.NoopBackend{},
		notifyWindowFocused: true,
		taskHoverY:          -1,
		initialSessionID:    initialSessionID,
		continueLastSession: continueLast,
		skillStates:         skills.GetLatestStates(),
	}

	// Cache active subagents once — they are static for the session.
	ui.activeSubagentItems, ui.activeSubagentNames = buildSubagentCaches(com.Workspace.ActiveSubagents())

	status := NewStatus(com, ui)

	// Seed the active theme key from the large model provider so the
	// first model selection can correctly skip a redundant theme swap.
	// A configured theme (options.tui.theme) pins the theme for the
	// whole session; the key carries a "config:" prefix so provider
	// switches can never match it.
	if cfg := com.Config(); cfg != nil {
		if name := common.ThemeNameFromConfig(cfg); name != "" {
			ui.themeKey = "config:" + strings.ToLower(name)
		} else {
			ui.themeKey = styles.ThemeKeyForProvider(cfg.Models[config.SelectedModelTypeLarge].Provider)
		}
	}

	// Seed the memoized agent ready/model state the same way so the first
	// frame renders the model info; the busy probe keeps it fresh
	// afterwards.
	seedCtx, cancelSeed := common.WorkspaceCallContext()
	defer cancelSeed()
	if com.Workspace.AgentIsReady(seedCtx) {
		if model, err := com.Workspace.AgentModel(seedCtx); err != nil {
			slog.Warn("Failed to fetch agent model", "error", err)
		} else {
			ui.agentReady = true
			ui.agentModel = model
		}
	}
	ui.setEditorPrompt()
	ui.randomizePlaceholders()
	ui.textarea.Placeholder = ui.readyPlaceholderText()
	ui.status = status

	// set initial state
	ui.setState(uiLanding, uiFocusEditor)

	opts := com.Config().Options

	// Suppress thinking-block rendering in the transcript when
	// configured. Set before any message items are built; reasoning is
	// still requested, streamed and stored.
	chat.HideThinking = !opts.TUI.ShouldShowThinking()

	// disable indeterminate progress bar
	ui.progressBarEnabled = opts.ProgressEnabled()
	// enable mouse support (default on)
	ui.mouseEnabled = opts.TUI.MouseEnabled()

	return ui
}

// Init initializes the UI model.
func (m *UI) Init() tea.Cmd {
	var cmds []tea.Cmd
	// load the user commands async
	cmds = append(cmds, m.loadCustomCommands())
	// load prompt history async
	cmds = append(cmds, m.loadPromptHistory())
	// Prime the memoized LSP state off-thread.
	if cmd := m.requestLSPRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// load initial session if specified
	if cmd := m.loadInitialSession(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// Prime the memoized busy/permission state off-thread.
	if cmd := m.dispatchBusyRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// Subscribe to git watcher changes so the header repaints itself
	// when a background refresh produces a different summary.
	cmds = append(cmds, waitGitStatusChanged)
	cmds = append(cmds, m.checkPendingMCPAuth())
	cmds = append(cmds, m.loadRecentSessions())
	return tea.Batch(cmds...)
}

// loadInitialSession loads the initial session if one was specified on startup.
func (m *UI) loadInitialSession() tea.Cmd {
	switch {
	case m.state != uiLanding:
		// Only load in the landing state, before any session is open.
		return nil
	case m.initialSessionID != "":
		return m.loadSession(m.initialSessionID)
	case m.continueLastSession:
		ws := m.com.Workspace
		return func() tea.Msg {
			sessions, err := ws.ListSessions(context.Background())
			if err != nil || len(sessions) == 0 {
				return nil
			}
			return continueSessionMsg{sessionID: sessions[0].ID}
		}
	default:
		return nil
	}
}

// sendNotification returns a command that sends a notification if allowed by policy.
func (m *UI) sendNotification(n notification.Notification) tea.Cmd {
	if m.notifyBackend == nil {
		// No backend until the first capability report; the router's
		// delivery policy lives behind it, so there is nothing to ask.
		return nil
	}
	return m.notifyBackend.Send(n)
}

// selectNotificationBackend chooses the appropriate notification backend based
// on terminal capabilities, environment, and user configuration. This is a pure
// function that should be called once during initialization or when capabilities
// change.
func selectNotificationBackend(caps common.Capabilities, cfg *config.Config) notification.Backend {
	// Check for explicit user preference first.
	if cfg != nil && cfg.Options != nil && cfg.Options.Notifications != "" {
		switch cfg.Options.Notifications {
		case config.NotificationsNative:
			if !notification.NativeSupported {
				slog.Debug("Native notifications unavailable on this platform; using OSC backend", "osc99_supported", caps.OSC99Notifications)
				return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
			}
			slog.Debug("Using native backend (user preference)")
			return notification.NewNativeBackend(notification.Icon)
		case config.NotificationsOSC:
			slog.Debug("Using OSC backend (user preference)", "osc99_supported", caps.OSC99Notifications)
			return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
		case config.NotificationsBell:
			slog.Debug("Using bell backend (user preference)")
			return notification.NewBellBackend()
		case config.NotificationsDisabled:
			slog.Debug("Notifications disabled (user preference)")
			return notification.NoopBackend{}
		case config.NotificationsAuto:
			// Fall through to auto-detection below.
		default:
			slog.Warn("Unknown notification style, using auto", "style", cfg.Options.Notifications)
		}
	}

	// Auto-detect based on environment and capabilities.
	_, isSSH := caps.Env.LookupEnv("SSH_TTY")

	// SSH sessions use terminal-based notifications (OSC 99 or 777).
	if isSSH {
		slog.Debug("Selected OSCBackend for SSH session", "osc99_supported", caps.OSC99Notifications)
		return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
	}

	// Local sessions: prefer OSC on macOS because the native backend (beeep)
	// uses terminal-notifier or AppleScript, which is slow and doesn't display
	// icons properly. Also prefer OSC where native notifications are unavailable
	// (illumos/solaris). OSC 99 provides a polished experience with icon support.
	if runtime.GOOS == "darwin" || !notification.NativeSupported {
		slog.Debug("Selected OSCBackend for local session", "osc99_supported", caps.OSC99Notifications, "native_supported", notification.NativeSupported)
		return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
	}

	// Non-macOS local sessions use native OS notifications if focus events are supported.
	// Without focus events, we can't suppress notifications when focused, so
	// we disable them entirely to avoid spamming the user.
	if caps.ReportFocusEvents {
		slog.Debug("Selected NativeBackend for local session")
		return notification.NewNativeBackend(notification.Icon)
	}

	slog.Debug("Selected NoopBackend (focus events not supported)")
	return notification.NoopBackend{}
}

func (m *UI) updateNotificationBackend() {
	cfg := m.com.Config()
	m.notifyBackend = m.notificationRouter(selectNotificationBackend(m.caps, cfg))
}

// notificationRouter wraps a backend with the delivery policy and the
// sticky error lane: an error the terminal cannot surface still reaches
// the user, so no call site has to decide what to do when a notification
// cannot be delivered.
func (m *UI) notificationRouter(backend notification.Backend) notification.Backend {
	return notification.NewRouter(backend, m.shouldSendNotification, m.reportUndelivered)
}

// reportUndelivered lands a notification that cannot be delivered in the
// status bar's error lane.
func (m *UI) reportUndelivered(n notification.Notification) {
	m.status.SetError(util.InfoMsg{Type: util.InfoTypeError, Msg: n.Text()})
}

// shouldSendNotification returns true if notifications should be sent based on
// current state. Focus reporting must be supported, window must not be
// focused, and notifications must not be disabled in config.
func (m *UI) shouldSendNotification() bool {
	cfg := m.com.Config()
	if cfg != nil && cfg.Options != nil && cfg.Options.Notifications == "disabled" {
		return false
	}
	return m.caps.ReportFocusEvents && !m.notifyWindowFocused
}

// setState changes the UI state and focus.
func (m *UI) setState(state uiState, focus uiFocusState) {
	m.state = state
	m.focus = focus
	// Changing the state may change layout, so update it.
	m.updateLayoutAndSize()
}

// focusEditor moves keyboard focus to the editor, textarea or inline
// form, and returns the command that restarts the caret's blink
// cycle. textarea.Focus produces that command and dropping it freezes
// the caret in whatever blink phase it was in, including invisible,
// until the next refocus, so every path into the editor flows through
// here and threads the command back to Update.
func (m *UI) focusEditor() tea.Cmd {
	m.focus = uiFocusEditor
	m.chat.Blur()
	if m.activeInline != nil {
		m.textarea.Blur()
		m.activeInline.SetFocused(true)
		return nil
	}
	return m.textarea.Focus()
}

// setEditorCaretTerminalBlurred restyles the editor caret while the
// terminal window itself has lost focus: the caret holds steady instead
// of blinking, so with Harness and another window side by side the
// unblinking caret marks the editor as not receiving keystrokes. It
// applies only while the textarea owns the caret; a terminal without
// focus reporting never sends Blur and keeps today's caret. Returning
// to focus restarts the blink cycle, whose tick chain dies in the
// steady mode the blur leaves behind.
func (m *UI) setEditorCaretTerminalBlurred(blurred bool) []tea.Cmd {
	if !m.caps.ReportFocusEvents || m.state != uiChat ||
		m.focus != uiFocusEditor || m.activeInline != nil {
		return nil
	}
	styled := m.com.Styles.Editor.Textarea
	styled.Cursor.Blink = styled.Cursor.Blink && !blurred
	m.textarea.SetStyles(styled)
	if blurred {
		return nil
	}
	// updateVirtualCursorStyle drops SetMode's command, so the blink
	// chain needs the kick textarea.Focus provides.
	return []tea.Cmd{m.textarea.Focus()}
}

// loadCustomCommands loads the custom commands asynchronously.
func (m *UI) loadCustomCommands() tea.Cmd {
	return func() tea.Msg {
		customCommands := commands.LoadCustomCommands(m.com.Config(), m.com.Workspace.WorkingDir())
		// Append user-invocable skills as commands.
		skillEntries, err := m.com.Workspace.ListSkills(context.Background())
		if err != nil {
			slog.Error("Failed to load skill commands", "error", err)
		}
		customCommands = append(customCommands, commands.FromSkillCatalog(skillEntries)...)
		// Commands registered by Lua extensions. Their content is
		// produced by the extension when the command runs.
		extensionCommands, err := m.com.Workspace.ListExtensionCommands(context.Background())
		if err != nil {
			slog.Error("Failed to load extension commands", "error", err)
		}
		customCommands = append(customCommands, commands.FromExtensions(extensionCommands)...)
		return userCommandsLoadedMsg{Commands: customCommands}
	}
}

// applyChatScroll scrolls the chat by lines and, if the selection is then
// outside the viewport, moves it to the nearest visible edge. The selection
// is moved rather than scrolled to so a large coalesced delta is applied in
// full instead of being rewound to the selected item.
func (m *UI) applyChatScroll(lines int) {
	m.chat.ScrollBy(lines)
	if m.chat.SelectedItemInView() {
		return
	}
	if lines > 0 && m.chat.AtBottom() {
		m.chat.SelectLast()
		return
	}
	m.chat.SelectNearestInView(lines < 0)
}

// loadMCPrompts loads the MCP prompts asynchronously.
func (m *UI) loadMCPrompts() tea.Msg {
	prompts, err := m.com.Workspace.ListMCPPrompts(context.Background())
	if err != nil {
		slog.Error("Failed to load MCP prompts", "error", err)
	}
	if prompts == nil {
		// flag them as loaded even if there is none or an error
		prompts = []commands.MCPPrompt{}
	}
	return mcpPromptsLoadedMsg{Prompts: prompts}
}

// themeSavedMsg reports how writing a chosen theme to the config went.
type themeSavedMsg struct {
	name string
	err  error
}

// Update handles updates to the UI model.
func (m *UI) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	model, cmd := m.update(msg)
	if focusCmd := m.leaveVanishedTasks(); focusCmd != nil {
		cmd = tea.Batch(cmd, focusCmd)
	}
	// The command picker and the image strip follow the editor's text,
	// whatever changed it. Reading the text allocates the whole draft, so
	// the stream deltas and animation ticks that make up most messages
	// skip it unless the draft's length moved or the message is input.
	if m.draftMayHaveChanged(msg) {
		m.refreshCommandPicker()
		m.refreshImageStrip()
	}
	m.syncImages(msg)
	cmd = tea.Batch(cmd, m.imageWork())
	// Settle the layout here, so the frame Draw renders is the state
	// Update left and Draw has nothing to change. Its own check stays only
	// for callers that draw without updating first.
	m.syncLayout()
	return model, cmd
}

func (m *UI) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	m.beginFrameUpdate()
	// Update terminal capabilities
	m.caps.Update(msg)
	switch msg := msg.(type) {
	case tea.EnvMsg:
		// Is this Windows Terminal?
		if !m.sendProgressBar {
			m.sendProgressBar = slices.Contains(msg, "WT_SESSION")
		}
		cmds = append(cmds, common.QueryCmd(uv.Environ(msg)))
	case tea.ModeReportMsg:
		m.updateNotificationBackend()
	case uv.UnknownOscEvent:
		m.updateNotificationBackend()
	case tea.FocusMsg:
		m.notifyWindowFocused = true
		cmds = append(cmds, m.setEditorCaretTerminalBlurred(false)...)
	case tea.BlurMsg:
		m.notifyWindowFocused = false
		cmds = append(cmds, m.setEditorCaretTerminalBlurred(true)...)
	case gitStatusChangedMsg, busyStateMsg, promptQueueMsg, lspStatesMsg, agentModelChangedMsg, sessionFilesUpdatesMsg, pubsub.Event[history.File], pubsub.Event[lsp.Event], workspace.ConnectionEvent:
		cmds = append(cmds, m.handleWorkspaceMsg(msg)...)
	case pubsub.Event[notify.Notification]:
		if cmd := m.handleAgentNotification(msg.Payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case goalSetMsg:
		cmds = append(cmds, m.applyGoalSet(msg))
	case modelSelectedMsg:
		cmds = append(cmds, m.applyModelSelected(msg))
	case copilotImportedMsg:
		cmds = append(cmds, m.applyCopilotImported(msg))
	case providerTargetLoadedMsg:
		cmds = append(cmds, m.applyProviderTargetLoaded(msg))
	case providerSavedMsg:
		cmds = append(cmds, m.applyProviderSaved(msg))
	case providerRemovedMsg:
		cmds = append(cmds, m.applyProviderRemoved(msg))
	case reasoningEffortSavedMsg:
		cmds = append(cmds, m.applyReasoningEffortSaved(msg))
	case sessionModelRestoredMsg:
		cmds = append(cmds, m.applySessionModelRestored(msg))
	case submitCheckedMsg:
		cmds = append(cmds, m.applySubmitChecked(msg))
	case promptReadyMsg:
		cmds = append(cmds, m.applyPromptReady(msg))
	case newSessionCreatedMsg:
		cmds = append(cmds, m.applyNewSessionCreated(msg))
	case agentRunSubmittedMsg:
		// A prompt was just accepted (run started or enqueued): fetch the
		// authoritative busy/queue state to confirm the optimistic values
		// sendMessage wrote.
		m.invalidateBusyCaches()
		m.invalidatePromptQueue()
		if cmd := m.dispatchBusyRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case recentSessionsMsg:
		if msg.err == nil {
			m.landingRecent.Set(msg.sessions)
		}
	case continueSessionMsg, parentTitleMsg, promptHistoryLoadedMsg, pubsub.Event[session.Session], pubsub.Event[message.Message], agentTranscriptMsg:
		cmds = append(cmds, m.handleSessionMsg(msg)...)
	case loadSessionMsg:
		cmds = append(cmds, m.handleSessionLoad(msg)...)
	case sendMessageMsg:
		content := msg.Content
		if msg.Name != "" {
			content = message.FormatPromptInvocation(msg.Name, content)
		}
		cmds = append(cmds, m.sendMessage(prompt{content: content, attachments: msg.Attachments}))
	case extensionCommandExpandedMsg:
		cmds = append(cmds, util.CmdHandler(sendMessageMsg{Name: msg.Name, Content: msg.Prompt}))
	case userCommandsLoadedMsg:
		m.customCommands = msg.Commands
		dia := m.dialog.Dialog(dialog.CommandsID)
		if dia == nil {
			break
		}

		commands, ok := dia.(*dialog.Commands)
		if ok {
			commands.SetCustomCommands(m.customCommands)
		}
	case mcpStateChangedMsg:
		m.mcpStates = msg.states
		if servers, ok := m.dialog.Dialog(dialog.MCPServersID).(*dialog.MCPServers); ok {
			servers.SetStates(msg.states)
		}
		// Auto-open the MCP auth dialog if any servers need authentication.
		if cmd := m.openMCPAuthDialog(msg.pendingAuth); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case mcpPendingAuthMsg:
		if cmd := m.openMCPAuthDialog(msg.pending); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case mcpPromptsLoadedMsg:
		m.mcpPrompts = msg.Prompts
		dia := m.dialog.Dialog(dialog.CommandsID)
		if dia == nil {
			break
		}

		commands, ok := dia.(*dialog.Commands)
		if ok {
			commands.SetMCPPrompts(m.mcpPrompts)
		}
	case clearChatMouseMsg:
		m.chat.ClearMouse()
	case searchScanMsg:
		cmds = append(cmds, m.installSearchScan(msg))
	case themeSavedMsg:
		if msg.err != nil {
			// Nothing was saved, so put the previous theme back rather
			// than leaving the UI in a state the config doesn't describe.
			m.revertThemePreview()
			cmds = append(cmds, util.ReportError(msg.err))
			break
		}
		m.commitThemePreview()
		cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Theme set to: "+msg.name)))
	case pubsub.Event[skills.Event]:
		m.skillStates = msg.Payload.States
	case pubsub.Event[subagents.RuntimeEvent], runningSubagentsMsg, runningJobsMsg, pubsub.Event[subagents.Event]:
		cmds = append(cmds, m.handleTaskMsg(msg)...)
	case pubsub.Event[mcp.Event]:
		switch msg.Payload.Type {
		case mcp.EventStateChanged:
			return m, tea.Batch(
				m.handleStateChanged(),
				m.loadMCPrompts,
			)
		case mcp.EventPromptsListChanged:
			return m, handleMCPPromptsEvent(m.com.Workspace, msg.Payload.Name)
		case mcp.EventToolsListChanged:
			return m, handleMCPToolsEvent(m.com.Workspace, msg.Payload.Name)
		case mcp.EventResourcesListChanged:
			return m, handleMCPResourcesEvent(m.com.Workspace, msg.Payload.Name)
		default:
		}
	case pubsub.Event[question.Request]:
		if cmd := m.openBatchFormDialog(msg.Payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.chat.ScrollToBottom()
		if cmd := m.sendNotification(notification.Notification{
			Title:   "Agent is waiting...",
			Message: fmt.Sprintf("%d questions need your input", len(msg.Payload.Questions)),
		}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case pubsub.Event[question.Notification]:
		cmds = append(cmds, m.handleQuestionNotification(msg.Payload))
	case escWindowExpiredMsg:
		m.esc.expire(msg.gen)
	case quitTimerExpiredMsg:
		m.quitArm.expire(msg.gen)
	case tea.TerminalVersionMsg:
		termVersion := strings.ToLower(msg.Name)
		// Only enable progress bar for the following terminals.
		if !m.sendProgressBar {
			m.sendProgressBar = xstrings.ContainsAnyOf(termVersion, "ghostty", "iterm2", "rio")
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		cmds = append(cmds, common.CellSizeQueryCmd())
		// Suppress the chat's full-height scan during the resize so a drag
		// only reflows visible items; it settles (and recomputes) shortly
		// after the last resize event.
		if m.state == uiChat {
			cmds = append(cmds, m.chat.BeginResize())
		}
		m.updateLayoutAndSize()
		if m.state == uiChat && m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
	case tea.KeyboardEnhancementsMsg:
		m.keyenh = msg
		if msg.SupportsKeyDisambiguation() {
			// Prefer the disambiguated key in the help text, but only
			// while the binding still carries it — options.tui.keybinds
			// may have rebound the action elsewhere. The newline hint
			// always names shift+enter; no swap needed there.
			if slices.Contains(m.keyMap.Models.Keys(), "ctrl+m") {
				m.keyMap.Models.SetHelp("ctrl+m", "models")
			}
		}
	case copyChatHighlightMsg:
		cmds = append(cmds, m.copyChatHighlight())
	case DelayedClickMsg, tea.MouseClickMsg, tea.MouseMotionMsg, tea.MouseReleaseMsg, common.CoalescedWheelMsg:
		// A dialog, an inline editor or the editor may take the
		// event outright, which ends the update here as those
		// branches used to return from it.
		mouseCmds, consumed := m.handleMouseMsg(msg)
		cmds = append(cmds, mouseCmds...)
		if consumed {
			return m, tea.Batch(cmds...)
		}
	case frameGCMsg:
		m.handleFrameGC()
	case animTickMsg:
		if cmd := m.handleAnimTick(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case scrollbarHideMsg:
		if m.state == uiChat {
			m.chat.HideScrollbar(msg.seq)
		}
	case chatWarmMsg:
		// A resize has settled; warm the message cache one batch at a time
		// so the scrollbar recompute never blocks the UI thread.
		if m.state == uiChat {
			cmd, done := m.chat.WarmStep(msg.seq)
			if cmd != nil {
				cmds = append(cmds, cmd)
			} else if done {
				// Heights are cached now, so the final layout pass (scrollbar
				// reservation) is cheap.
				m.updateLayoutAndSize()
			}
		}
	case spinner.TickMsg:
		if m.dialog.HasDialogs() {
			// route to dialog
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if m.state == uiChat && m.tasksSpinning() {
			var cmd tea.Cmd
			m.taskSpinner, cmd = m.taskSpinner.Update(msg)
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			// The spinner keeps the strip animated; the frame that
			// follows this tick renders its elapsed column.
			// Backstop: settle tasks whose terminal RuntimeEvent was lost
			// in flight, so no spinner outlives its subagent.
			if cmd := m.maybeReconcileSpinningTasks(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	case tea.KeyPressMsg:
		if cmd := m.handleKeyPressMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tea.PasteMsg:
		if m.activeInline != nil && m.focus == uiFocusEditor {
			if p, ok := m.activeInline.(dialog.PasteableEditor); ok {
				if cmd := p.HandlePaste(msg); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return m, tea.Batch(cmds...)
			}
		}
		if cmd := m.handlePasteMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case inlineAttachmentMsg:
		// An inline attachment landed: a paste gains a placeholder
		// token in the editor, a mention rides the text it inserted
		// (see paste.go).
		m.insertInlineAttachment(msg)
	case openEditorMsg:
		prevHeight := m.textarea.Height()
		text, prefixed := m.cutShellPrefix(msg.Text)
		m.textarea.SetValue(text)
		m.textarea.MoveToEnd()
		m.setShellMode(prefixed || msg.Shell)
		cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
	case cursor.BlinkMsg:
		// The editor caret's blink tick. The centralized model is the only
		// thing that can hand it back to the textarea, whose Update arms
		// the next tick; dropping it would freeze the drawn caret in one
		// phase. While it is blurred the textarea ignores the tick.
		cmds = append(cmds, m.updateTextarea(msg))
	case shellStreamMsg:
		if item := m.chat.MessageItem(msg.PendingID); item != nil {
			if shellItem, ok := item.(*chat.ShellItem); ok {
				shellItem.AppendOutput(msg.Chunk)
				m.chat.ScrollToBottom()
			}
		}
		// Continue draining the stream channel.
		if msg.streamCh != nil {
			ch := msg.streamCh
			pid := msg.PendingID
			cmds = append(cmds, func() tea.Msg {
				chunk, ok := <-ch
				if !ok {
					return nil
				}
				return shellStreamMsg{PendingID: pid, Chunk: chunk, streamCh: ch}
			})
		}
	case shellResultMsg:
		m.finishBangRun(msg.PendingID)
		if msg.Err != nil {
			if shellItem, ok := m.chat.MessageItem(msg.PendingID).(*chat.ShellItem); ok {
				shellItem.Fail(msg.Err.Error())
			}
			cmds = append(cmds, util.ReportError(fmt.Errorf("shell: %w", msg.Err)))
			break
		}
		m.showShellResult(msg)
		cmds = append(cmds, m.loadPromptHistory())
	case util.InfoMsg:
		if msg.Type == util.InfoTypeError {
			slog.Error("Error reported", "error", msg.Msg)
		}
		cmds = append(cmds, m.status.ShowInfoMsg(msg))
	case update.AvailableMsg:
		text := fmt.Sprintf("Harness update available: v%s → v%s.", msg.CurrentVersion, msg.LatestVersion)
		if msg.IsDevelopment {
			text = fmt.Sprintf("This is a development version of Harness. The latest version is v%s.", msg.LatestVersion)
		}
		ttl := 10 * time.Second
		cmds = append(cmds, m.status.ShowInfoMsg(util.InfoMsg{
			Type: util.InfoTypeUpdate,
			Msg:  text,
			TTL:  ttl,
		}))
	case util.ClearStatusMsg:
		m.status.ExpireInfoMsg(msg.Generation)
	case dialog.ActionMCPAuthStarted:
		cmds = append(cmds, m.authenticateMCP(msg.Ctx, msg.Name))
	case dialog.ActionMCPAuthComplete, dialog.ActionMCPAuthErrored:
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	default:
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}

	// This logic gets triggered on any message type, but should it?
	prevPlaceholder := m.textarea.Placeholder
	switch m.focus {
	case uiFocusMain:
	case uiFocusEditor:
		// Textarea placeholder logic
		if m.bangMode {
			m.textarea.Placeholder = "Run a shell command"
		} else if m.isAgentBusy() {
			m.textarea.Placeholder = m.workingPlaceholder
		} else {
			m.textarea.Placeholder = m.readyPlaceholderText()
		}
	default:
	}
	if m.textarea.Placeholder != prevPlaceholder {
		m.invalidateFrames()
	}

	// TTL backstop: schedule an off-thread re-probe for any memoized
	// workspace state that has gone stale. Never does IO on this
	// goroutine.
	cmds = append(cmds, m.staleWorkspaceRefreshCmds()...)

	// Any update may have put a spinner on screen (new message, tool update,
	// scroll, session load); make sure the clock is running. This is the
	// sole place the clock is armed so a tick never sits inside a caller's
	// tea.Sequence.
	if m.state == uiChat {
		if cmd := m.chat.EnsureAnimating(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if cmd := m.endFrameUpdate(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

// handleSessionLoad brings a freshly loaded session on screen: its
// draft, the state the UI memoizes per session, and the subscriptions
// and fetches the new session needs. Everything held for the session
// being left is dropped first (see resetSessionScope).
func (m *UI) handleSessionLoad(msg loadSessionMsg) []tea.Cmd {
	var cmds []tea.Cmd
	if msg.session.ID != m.sessionLoadRequested {
		return nil
	}
	// The draft follows its session, the way the chat's view state
	// does: the one being left keeps what was typed in it, and the
	// one being opened gets its own back.
	m.saveDraft()
	m.resetSessionScope()
	m.setState(uiChat, m.focus)
	m.session = msg.session
	cmds = append(cmds, m.applyDraft(m.drafts.take(m.session.ID)))
	m.sessionFiles = msg.files
	m.agentBusyCache.set(msg.busy)
	// The memoized busy state and queued prompts were dropped with
	// the previous session; re-fetch them off-thread so the queue
	// indicator and esc behavior track the new one.
	m.promptQueueCheckedAt = time.Time{}
	if cmd := m.dispatchBusyRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// runningSubagents is otherwise only refreshed by a live
	// RuntimeEvent for the current session's parent, so fetch the new
	// session's list rather than wait for one that may never come.
	cmds = append(cmds, m.refreshRunningSubagents(m.session.ID))
	// Jobs keep running across a switch and push nothing, so their
	// rows are seeded the same way.
	cmds = append(cmds, m.refreshRunningJobs(m.session.ID))
	cmds = append(cmds, m.startLSPs(msg.lspFilePaths()))
	// Restored diagnostics items render their live overlay from the
	// memoized per-file state; fetch it for the new session instead of
	// waiting for an event that may never come.
	if cmd := m.requestLSPRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if cmd := m.setSessionMessages(msg.msgs); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// The transcript was listed off-thread before this session became
	// current, so its own events that landed in between were not
	// applied; one retrace folds them in.
	cmds = append(cmds, m.fetchAgentTranscript(m.session.ID, "", true))
	if cmd := m.restoreModelFromSession(msg.msgs); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// If a bang command was issued before the session finished
	// loading, start it now that the chat list is stable.
	if m.pendingBangCommand != "" {
		cmds = append(cmds, m.runShellCommandInternal(m.pendingBangCommand, true))
		m.pendingBangCommand = ""
	}
	// Reload prompt history for the new session.
	m.historyReset()
	cmds = append(cmds, m.loadPromptHistory())
	if m.session.ParentSessionID != "" {
		cmds = append(cmds, m.fetchParentMeta(m.session.ParentSessionID, m.session.ID))
	}
	m.updateLayoutAndSize()
	return cmds
}

// handleSessionMsg applies the messages that belong to the session on
// screen: its lifecycle, the title its children are given, its prompt
// history and its transcript. The router names every case, so the type
// switch here always matches.
func (m *UI) handleSessionMsg(msg tea.Msg) []tea.Cmd {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case continueSessionMsg:
		if m.state == uiLanding && m.sessionLoadRequested == "" && len(m.newSessionStarts) == 0 {
			cmds = append(cmds, m.loadSession(msg.sessionID))
		}
	case parentTitleMsg:
		// Discard a fetch that raced a session switch: the user navigated
		// away from forSession before it resolved, so applying it here would
		// show a breadcrumb that belongs to a different (departed) session.
		if msg.forSession == m.currentSessionID() {
			m.parentTitle = msg.title
			m.subagentColor = msg.color
		}
	case promptHistoryLoadedMsg:
		if msg.forSession != m.currentSessionID() {
			break
		}
		m.promptHistory.messages = msg.messages
		m.historyReset()
	case pubsub.Event[session.Session]:
		// A session can appear or vanish without a key press: a message
		// from another agent session starts one, and a rewind removes
		// one. Refresh the landing list so it never disagrees with the
		// workspace about what exists.
		if msg.Type == pubsub.CreatedEvent || msg.Type == pubsub.DeletedEvent {
			cmds = append(cmds, m.loadRecentSessions())
		}
		if msg.Type == pubsub.DeletedEvent {
			if m.session != nil && m.session.ID == msg.Payload.ID {
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			m.chat.ForgetTranscript(msg.Payload.ID)
			break
		}
		if m.session != nil && msg.Payload.ID == m.session.ID {
			m.session = &msg.Payload
		}
		// A child session's generated title becomes its strip row's
		// description: what the agent is doing is the signal the row
		// exists to show.
		if m.applyTaskTitle(msg.Payload.ID, msg.Payload.Title) {
			m.updateLayoutAndSize()
		}
	case pubsub.Event[message.Message]:
		// Any tool result may have written to the tree - edit, write,
		// bash, even an MCP tool - so ask the git segment to re-check
		// itself. The poke is debounced into at most one git invocation
		// per gitWatchDebounce window.
		if hasToolResult(msg.Payload) {
			gitWatch.pokeSoon()
		}
		// Check if this is a child session message for an agent tool.
		if m.session == nil {
			break
		}
		// A child's message, viewed or not, says what its agent is doing.
		m.applyTaskActivity(msg.Payload)
		isMain := msg.Payload.SessionID == m.session.ID
		isViewed := m.agentView.shown != "" && msg.Payload.SessionID == m.agentView.shown
		// Any message traffic on the session whose request is backing off
		// means that run moved past the backoff: drop the retry notice. A
		// sub-agent's retry is cleared by its own session's traffic, which
		// otherwise takes the early return below and left the note pinned
		// forever.
		m.clearRetryNoticeFor(msg.Payload.SessionID)
		// Any message traffic on the session whose request is backing off
		// means that run moved past the backoff: drop the retry notice. A
		// sub-agent's retry is cleared by its own session's traffic, which
		// never reaches the transcript below and so used to leave the note
		// pinned forever.
		m.clearRetryNoticeFor(msg.Payload.SessionID)
		if !isMain && !isViewed {
			// Other sessions' traffic (unviewed subagents, unrelated
			// sessions) never touches the transcript; child traffic
			// keeps the strip's animation and reconcile clocks alive.
			if cmd := m.handleChildSessionMessage(msg.Payload); cmd != nil {
				cmds = append(cmds, cmd)
			}
			break
		}
		// The chat renders exactly one session: main when no agent is
		// viewed, that agent's session otherwise. Other traffic of the
		// pair still runs its side effects (busy caches, queue, retry
		// notice) — it just does not paint into the wrong transcript.
		showInTranscript := isViewed || (isMain && m.agentView.shown == "")
		switch msg.Type {
		case pubsub.CreatedEvent:
			if showInTranscript {
				cmds = append(cmds, m.appendSessionMessage(msg.Payload))
			} else if isMain && msg.Payload.Role == message.User {
				m.materializeQueuedPrompt(msg.Payload.Content().Text)
			}
			if isMain {
				// A new message is a run boundary — a user prompt starting
				// a turn or the agent replying/dequeueing. Drop the
				// memoized busy state and re-fetch it and the queue
				// off-thread. Per-chunk UpdatedEvents deliberately do NOT
				// trigger this: during streaming that would put workspace
				// probes on every token.
				m.invalidateBusyCaches()
				m.invalidatePromptQueue()
				if cmd := m.dispatchBusyRefresh(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		case pubsub.UpdatedEvent:
			if showInTranscript {
				cmds = append(cmds, m.updateSessionMessage(msg.Payload))
			}
		case pubsub.DeletedEvent:
			if showInTranscript {
				m.chat.RemoveMessage(msg.Payload.ID)
			}
		}
	case agentTranscriptMsg:
		cmds = append(cmds, m.handleAgentTranscriptMsg(msg))
	}
	return cmds
}

// handleWorkspaceMsg applies what the workspace reports about the open
// session: busy and queue state, LSP state, the files it touched, git
// and the connection to the server. The router names every case, so the
// type switch here always matches.
func (m *UI) handleWorkspaceMsg(msg tea.Msg) []tea.Cmd {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case gitStatusChangedMsg:
		// A background git refresh produced a different summary;
		// re-arm the subscription and let the repaint read the cache.
		cmds = append(cmds, waitGitStatusChanged)
	case busyStateMsg:
		cmds = append(cmds, m.applyBusyState(msg)...)
	case promptQueueMsg:
		cmds = append(cmds, m.applyPromptQueue(msg)...)
	case lspStatesMsg:
		if servers, ok := m.dialog.Dialog(dialog.LSPServersID).(*dialog.LSPServers); ok {
			servers.SetStates(msg.states, msg.diagnostics)
		}
		if cmd := m.applyLSPStates(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case agentModelChangedMsg:
		// The coordinator model changed (selection, thinking, reasoning):
		// re-fetch the memoized ready/model state off-thread.
		m.invalidateBusyCaches()
		if cmd := m.dispatchBusyRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case sessionFilesUpdatesMsg:
		if msg.forSession == m.sessionFilesLoading {
			m.sessionFilesLoading = ""
			if m.sessionFilesStale {
				m.sessionFilesStale = false
				cmds = append(cmds, m.loadSessionFilesCmd())
			}
		}
		if msg.forSession != m.currentSessionID() {
			break
		}
		if msg.err != nil {
			cmds = append(cmds, util.ReportError(msg.err))
			break
		}
		// Only files new to the list need their servers started: the
		// rest were started for when they first appeared, and the tools
		// that touch a file start its servers themselves.
		known := make(map[string]struct{}, len(m.sessionFiles))
		for _, f := range m.sessionFiles {
			known[f.LatestVersion.Path] = struct{}{}
		}
		var paths []string
		for _, f := range msg.sessionFiles {
			if _, ok := known[f.LatestVersion.Path]; !ok {
				paths = append(paths, f.LatestVersion.Path)
			}
		}
		m.sessionFiles = msg.sessionFiles
		cmds = append(cmds, m.startLSPs(paths))
	case pubsub.Event[history.File]:
		cmds = append(cmds, m.handleFileEvent(msg.Payload))
	case pubsub.Event[lsp.Event]:
		// Refresh the memoized LSP state off-thread: LSPGetStates is a
		// synchronous HTTP round-trip in client/server mode and diagnostics
		// events can arrive per edited file.
		if cmd := m.requestLSPRefresh(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case workspace.ConnectionEvent:
		cmds = append(cmds, m.handleConnectionEvent(msg)...)
	}
	return cmds
}

// handleTaskMsg applies the background work strip's own feeds: live
// subagent runtime events, the refetched lists of running agents and
// jobs, and discovery of the subagents a task can dispatch. The router
// names every case, so the type switch here always matches.
func (m *UI) handleTaskMsg(msg tea.Msg) []tea.Cmd {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case pubsub.Event[subagents.RuntimeEvent]:
		switch {
		case m.session == nil:
			m.runningSubagents = nil
			m.knownChildSessionIDs = nil
		case msg.Payload.ParentSessionID == m.session.ID:
			// Only the current session's children populate the strip; ignore
			// events for other parents to avoid spurious DB refreshes.
			cmds = append(cmds, m.refreshRunningSubagents(m.session.ID))
			if m.knownChildSessionIDs == nil {
				m.knownChildSessionIDs = make(map[string]bool)
			}
			for _, e := range msg.Payload.Entries {
				m.knownChildSessionIDs[e.ChildSessionID] = true
				m.applyRunningSubagentInfo(childSessionInfo{
					ChildSessionID: e.ChildSessionID,
					Name:           e.Name,
					Status:         e.Status,
					StartedAt:      e.StartedAt,
				})
			}
			if f := msg.Payload.Finished; f != nil {
				m.knownChildSessionIDs[f.ChildSessionID] = true
				m.applyRunningSubagentInfo(childSessionInfo{
					ChildSessionID: f.ChildSessionID,
					Name:           f.Name,
					Status:         f.Status,
					StartedAt:      f.StartedAt,
				})
				// A run that ended while backing off takes its retry notice
				// with it: no later message of a failed child arrives to
				// clear it.
				m.clearRetryNoticeFor(f.ChildSessionID)
			}
		}
		m.updateLayoutAndSize()
		cmds = append(cmds, m.tickTaskSpinner())
		if f := msg.Payload.Finished; f != nil && m.session != nil && f.ParentSessionID == m.session.ID {
			cmds = append(cmds, util.ReportInfo(fmt.Sprintf("Subagent %s %s", f.Name, f.Status)))
		}
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	case runningSubagentsMsg:
		// Discard a fetch that raced a session switch: the user navigated
		// away from forSession before it resolved, so applying it here would
		// clobber the newly-loaded session's (possibly already-refreshed)
		// list with a stale one.
		if msg.forSession == m.currentSessionID() {
			m.runningSubagents = msg.list
			for _, info := range msg.list {
				m.applyRunningSubagentInfo(childSessionInfo{
					ChildSessionID: info.ChildSessionID,
					Name:           info.Name,
					Status:         info.Status,
					StartedAt:      info.StartedAt,
				})
			}
			// Seed the child-session set from the fetch as well. On a session
			// switch loadSessionMsg clears knownChildSessionIDs, and the only
			// other place it is filled is the RuntimeEvent case — so a subagent
			// that was already running before the switch would have its
			// history.File events rejected by handleFileEvent until it next
			// published an event, losing its edits from the Modified Files
			// panel in the meantime.
			for _, info := range msg.list {
				if m.knownChildSessionIDs == nil {
					m.knownChildSessionIDs = make(map[string]bool)
				}
				m.knownChildSessionIDs[info.ChildSessionID] = true
			}
			// The fetched list is authoritative for what is actually
			// still running: settle background dispatches whose Finished
			// event was missed (e.g. raced a session switch).
			m.reconcileBackgroundTasks(msg.list)
		}
	case runningJobsMsg:
		if msg.forSession == m.currentSessionID() {
			m.applyRunningJobs(msg.list)
			m.updateLayoutAndSize()
			// A job row is the strip's only animation source, so the
			// spinner must be ticking for the backstop to reap it.
			cmds = append(cmds, m.tickTaskSpinner())
		}
	case pubsub.Event[subagents.Event]:
		// Library discovery changed (e.g. a delete) — rebuild the @-mention
		// caches so removed subagents stop being offered without a restart.
		m.rebuildSubagentCaches()
	}
	return cmds
}

// handleMouseMsg routes one mouse message. A dialog, an inline editor,
// the textarea or the transcript may consume an event outright, and that
// used to end the update then and there; consumed reports it so the
// router can return before the rest of update runs.
func (m *UI) handleMouseMsg(msg tea.Msg) ([]tea.Cmd, bool) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case DelayedClickMsg:
		if img, ok := m.chat.ClickedImage(msg); ok {
			m.openLightbox(m.chat.Images(), img)
			break
		}
		// Handle delayed single-click action (e.g., expansion).
		m.chat.HandleDelayedClick(msg)
	case tea.MouseClickMsg:
		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return cmds, true
		}

		// Route clicks to inline editors that support mouse interaction.
		if m.activeInline != nil {
			if clickable, ok := m.activeInline.(dialog.MouseClickableEditor); ok {
				if done, handled := clickable.HandleMouseClick(msg.X, msg.Y); handled {
					if done {
						cmds = append(cmds, m.closeInlineEditor())
					}
					return cmds, true
				}
			}
		}

		// Focus first: handleClickFocus owns the whole target decision,
		// including a background task row, so a click is acted on once.
		if handled, cmd := m.handleClickFocus(msg); handled {
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			return cmds, true
		}

		// Forward clicks within the textarea region to the textarea so it
		// can position the cursor and start a selection.
		if m.activeInline == nil {
			if m.clickImageStrip(msg) || m.forwardMouseToTextarea(msg) {
				return cmds, true
			}
		}

		switch m.state {
		case uiChat:
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			if handled, cmd := m.chat.HandleMouseDown(x, y); handled {
				m.lastClickTime = time.Now()
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		default:
		}
	case tea.MouseMotionMsg:
		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.clearHover()
			m.dialog.Update(msg)
			return cmds, true
		}

		// Track hover position for inline editors.
		if m.activeInline != nil {
			if m.hoverX != msg.X || m.hoverY != msg.Y {
				m.hoverX = msg.X
				m.hoverY = msg.Y
				if clickable, ok := m.activeInline.(dialog.MouseClickableEditor); ok {
					clickable.SetHover(msg.X, msg.Y)
				}
			}
		}

		// While a mouse selection is in progress in the textarea, forward
		// motion events to it and skip chat drag handling.
		if m.activeInline == nil && m.textareaMouseSelecting {
			m.forwardMouseToTextarea(msg)
			return cmds, true
		}

		switch m.state {
		case uiChat:
			if changed := m.updateHover(msg); m.activeInline == nil && !changed {
				// A pointer that moved without changing a hover mark has
				// changed nothing on screen; the memoized frame still fits.
				m.markScrollOnly()
			}
			// Skip chat edge-scrolling when an inline editor is
			// active to prevent accidental scrolling while hovering
			// over question forms or other inline components.
			if m.activeInline != nil && m.focus == uiFocusEditor {
				break
			}
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			// Edge auto-scroll is judged in the chat's own space, and only
			// inside it: the pointer over the editor or the status bar is
			// past the transcript's bottom edge, not at it, and the
			// transcript's top edge is layout.main.Min.Y, not row zero.
			if image.Pt(msg.X, msg.Y).In(m.layout.main) {
				if y <= 0 {
					m.scrollAndSelect(-1)
				} else if y >= m.layout.main.Dy()-1 {
					m.scrollAndSelect(1)
				}
			}
			m.chat.HandleMouseDrag(x, y)
		default:
			m.clearHover()
		}
	case tea.MouseReleaseMsg:
		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return cmds, true
		}

		// End any in-progress textarea mouse selection.
		if m.textareaMouseSelecting {
			m.forwardMouseToTextarea(msg)
			return cmds, true
		}

		switch m.state {
		case uiChat:
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			if m.chat.HandleMouseUp(x, y) && m.chat.HasHighlight() {
				cmds = append(cmds, tea.Tick(doubleClickThreshold, func(t time.Time) tea.Msg {
					if time.Since(m.lastClickTime) >= doubleClickThreshold {
						return copyChatHighlightMsg{}
					}
					return nil
				}))
			}
		default:
		}
	case common.CoalescedWheelMsg:
		// Route wheel events to active inline editor only when the
		// mouse is over the editor area, so scrolling over the chat
		// still scrolls the chat.
		if m.activeInline != nil && image.Pt(msg.Mouse.X, msg.Mouse.Y).In(m.layout.editor) {
			if we, ok := m.activeInline.(common.WheelScrollable); ok {
				we.HandleWheel(msg.DeltaX, msg.DeltaY)
				return cmds, true
			}
		}

		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return cmds, true
		}

		// Otherwise handle mouse wheel for chat. Use the coalesced delta
		// directly as the line count. Terminals like Ghostty send DeltaY=3
		// per physical wheel tick (matching their native scrollback), while
		// others send DeltaY=1.
		switch m.state {
		case uiChat:
			if msg.DeltaX != 0 {
				m.chat.ScrollSelectedShellHorizontal(int(msg.DeltaX))
			}
			lines := int(msg.DeltaY)
			if lines == 0 {
				break
			}
			m.markScrollOnly()
			m.applyChatScroll(lines)
		default:
		}
	}
	return cmds, false
}

// handleAnimTick advances every visible spinner by one frame. A tick that
// changed nothing visible is scroll-only so the frame cache survives; one
// that did keeps the view pinned to the bottom while following, since
// animated items can change height.
func (m *UI) handleAnimTick(msg animTickMsg) tea.Cmd {
	if m.state != uiChat {
		m.chat.stopAnimating(msg)
		m.markScrollOnly()
		return nil
	}
	changed, cmd := m.chat.Tick(msg)
	if !changed {
		m.markScrollOnly()
		return cmd
	}
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
	return cmd
}

// setSessionMessages sets the messages for the current session in the chat
func (m *UI) setSessionMessages(msgs []message.Message) tea.Cmd {
	var cmds []tea.Cmd
	// Build tool result map to link tool calls with their results
	msgPtrs := make([]*message.Message, len(msgs))
	for i := range msgs {
		msgPtrs[i] = &msgs[i]
	}
	toolResultMap := chat.BuildToolResultMap(msgPtrs)
	if len(msgPtrs) > 0 {
		m.lastUserMessageTime = msgPtrs[0].CreatedAt
	}

	// Add messages to chat with linked tool results, plus the per-turn
	// info rows only a main-session load carries.
	items := make([]chat.MessageItem, 0, len(msgs)*2)
	for _, msg := range msgPtrs {
		switch msg.Role {
		case message.User:
			m.lastUserMessageTime = msg.CreatedAt
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.itemEnv())...)
		case message.Assistant:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.itemEnv())...)
			if chat.ShouldShowAssistantInfo(msg) {
				infoItem := chat.NewAssistantInfoItem(m.com.Styles, msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
				items = append(items, infoItem)
			}
		default:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.itemEnv())...)
		}
	}

	// Rebuild the background task list (subagents) from the same
	// messages; they do not render in the transcript. A session load
	// also leaves any agent view: the transcript shows the new session.
	m.agentView = agentViewRef{}
	m.loadAgentTasks(msgPtrs, toolResultMap)
	cmds = append(cmds, m.tickTaskSpinner())

	// The rebuilt list drops the placeholder item; the prompts survive
	// only when the rebuild is the same session coming back on screen.
	m.resetQueuedPromptsUnlessFor(m.currentSessionID())

	// If the user switches between sessions while the agent is working we
	// want to make sure the animations are shown. Gate on the agent actually
	// being busy: a session that was killed mid-generation can persist an
	// assistant message with no Finish part, which still reports Spinning()
	// even though nothing is running. Allowing the clock for it here would
	// leave a ghost "working" spinner (and a second one alongside any tool
	// spinner) after the session is reloaded. Messages arriving for the
	// session re-enable the clock.
	m.chat.SetAnimationsAllowed(m.isAgentBusy())

	var sessionID string
	if m.session != nil {
		sessionID = m.session.ID
	}
	if cmd := m.chat.SetMessages(sessionID, items...); cmd != nil {
		cmds = append(cmds, cmd)
	}
	m.syncQueuedPromptItem()
	return tea.Sequence(cmds...)
}

// handleConnectionEvent reports the health of the client-server link and,
// once it recovers, reloads the open session. A reload is always needed
// after a degraded episode: events published while the stream was down are
// gone, and if the workspace itself was re-created any run died with it.
func (m *UI) handleConnectionEvent(msg workspace.ConnectionEvent) []tea.Cmd {
	info := util.InfoMsg{
		Type: util.InfoTypeWarn,
		Msg:  "Lost connection to the Harness server — reconnecting…",
		TTL:  30 * time.Second,
	}
	switch msg.State {
	case workspace.ConnectionDegraded:
		slog.Warn("Server connection degraded", "error", msg.Err, "stuck", msg.Stuck)
		if msg.Stuck {
			info.Type = util.InfoTypeError
			info.Msg = "Can't restore the connection to the Harness server. Restart Harness to recover."
			info.TTL = time.Minute
		}
	case workspace.ConnectionRecovered:
		info = util.InfoMsg{
			Type: util.InfoTypeSuccess,
			Msg:  "Reconnected to the Harness server.",
			TTL:  DefaultStatusTTL,
		}
	}
	cmds := []tea.Cmd{m.status.ShowInfoMsg(info)}
	if msg.State == workspace.ConnectionRecovered && m.session != nil {
		cmds = append(cmds, m.loadSession(m.session.ID))
	}
	return cmds
}

// appendSessionMessage appends a new message to the current session in the chat
// if the message is a tool result it will update the corresponding tool call message
func (m *UI) appendSessionMessage(msg message.Message) tea.Cmd {
	var cmds []tea.Cmd

	existing := m.chat.MessageItem(msg.ID)
	if existing != nil {
		// message already exists, skip
		return nil
	}

	switch msg.Role {
	case message.User:
		// A background sub-agent's report-back is LLM-to-LLM mail and
		// never renders in the transcript.
		if msg.SubagentNotesOnly() {
			return nil
		}
		// A harness context note is history for the model only.
		if msg.ContextNotesOnly() {
			return nil
		}
		// Shell commands are rendered live via shellResultMsg; skip
		// the persisted duplicate.
		if message.HasPart[message.ShellCommand](&msg) {
			return nil
		}
		m.lastUserMessageTime = msg.CreatedAt
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil)
		m.chat.AppendMessages(items...)
		m.chat.ScrollToBottom()
		// A queued prompt became a real message: drop its placeholder in
		// the same pass so the swap is invisible.
		m.materializeQueuedPrompt(msg.Content().Text)
	case message.Assistant:
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil, m.itemEnv())
		m.chat.AppendMessages(items...)
		if m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
		if chat.ShouldShowAssistantInfo(&msg) {
			infoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			m.chat.AppendMessages(infoItem)
			if m.chat.Follow() {
				m.chat.ScrollToBottom()
			}
		}
	case message.Tool:
		for _, tr := range msg.ToolResults() {
			// A subagent's final answer closes its strip entry.
			if m.resolveAgentTaskResult(tr) {
				m.updateLayoutAndSize()
				continue
			}
			// A started background job gets a strip row from here on;
			// nothing else announces it.
			if jobStarted(tr) && m.session != nil {
				cmds = append(cmds, m.refreshRunningJobs(m.session.ID))
			}
			m.chat.UpdateToolItem(tr.ToolCallID, func(toolItem chat.ToolMessageItem) {
				toolItem.SetResult(&tr)
			})
			if m.chat.Follow() {
				m.chat.ScrollToBottom()
			}
		}
	default:
	}
	return tea.Sequence(cmds...)
}

// handleClickFocus moves focus to whatever surface was clicked and
// reports whether it already acted on the click: a background task row
// is activated here and nowhere else, so one click cannot issue two
// transcript fetches.
func (m *UI) handleClickFocus(msg tea.MouseClickMsg) (handled bool, cmd tea.Cmd) {
	switch {
	case m.state != uiChat:
		return false, nil
	case m.taskRowCount() > 0 && image.Pt(msg.X, msg.Y).In(m.layout.tasks):
		m.focusTasks()
		return m.handleTaskClick(msg.X, msg.Y-m.layout.tasks.Min.Y)
	case m.focus != uiFocusEditor && image.Pt(msg.X, msg.Y).In(m.layout.editor):
		return false, m.focusEditor()
	case m.focus != uiFocusMain && image.Pt(msg.X, msg.Y).In(m.layout.main):
		m.focus = uiFocusMain
		m.textarea.Blur()
		m.chat.Focus()
	}
	return false, nil
}

// updateSessionMessage updates an existing message in the current session in
// the chat when an assistant message is updated it may include updated tool
// calls as well that is why we need to handle creating/updating each tool call
// message too.
func (m *UI) updateSessionMessage(msg message.Message) tea.Cmd {
	// A message update means work is active; the animation clock may have
	// been frozen by a non-busy session reload (ghost-spinner guard).
	m.chat.SetAnimationsAllowed(true)
	var cmds []tea.Cmd
	existingItem := m.chat.MessageItem(msg.ID)

	if existingItem != nil {
		if assistantItem, ok := existingItem.(*chat.AssistantMessageItem); ok {
			assistantItem.SetMessage(&msg)
		}
	}

	shouldRenderAssistant := chat.ShouldRenderAssistantMessage(&msg)
	// A message whose item has nothing left to render is removed again:
	// an empty shell would sit in the transcript as an invisible slot.
	// The removal is not limited to tool-call messages — a message that
	// finishes without content is just as empty.
	if existingItem != nil && !shouldRenderAssistant {
		m.chat.RemoveMessage(msg.ID)
	}

	// The info item shows for every turn with a Prism-routed model, and
	// for the final turn of the prompt. It is removed again when the
	// turn no longer qualifies (e.g. a retry reset the stream).
	if infoItem := m.chat.MessageItem(chat.AssistantInfoID(msg.ID)); chat.ShouldShowAssistantInfo(&msg) {
		if infoItem == nil {
			newInfoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			m.chat.AppendMessages(newInfoItem)
		}
	} else if infoItem != nil {
		m.chat.RemoveMessage(chat.AssistantInfoID(msg.ID))
	}

	var items []chat.MessageItem
	for _, tc := range msg.ToolCalls() {
		if !chat.RendersInTranscript(tc) {
			// Subagent dispatches live in the background tasks strip;
			// context plumbing (skill_search, tool_search) is noise in
			// the transcript. One predicate with extraction and export.
			if chat.IsSubagentTool(tc.Name) {
				if cmd := m.upsertAgentTask(&msg, tc); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			continue
		}
		if toolItem := m.chat.ToolItem(tc.ID); toolItem != nil {
			existingToolCall := toolItem.ToolCall()
			// only update if finished state changed or input changed
			// to avoid clearing the cache
			if (tc.Finished && !existingToolCall.Finished) || tc.Input != existingToolCall.Input {
				m.chat.UpdateToolItem(tc.ID, func(item chat.ToolMessageItem) {
					item.SetToolCall(tc)
				})
			}
			continue
		}
		items = append(items, chat.NewToolMessageItem(m.com.Styles, msg.ID, tc, nil, false, m.itemEnv()))
	}

	m.chat.AppendMessages(items...)
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
		if !m.chat.HasManualSelection() {
			m.chat.SelectLast()
		}
	}

	return tea.Sequence(cmds...)
}

// handleChildSessionMessage handles messages from child sessions
// (agent tools) that are not currently viewed: their work is not shown
// in the transcript, so they only keep the strip's animation and
// reconcile clocks alive.
func (m *UI) handleChildSessionMessage(event message.Message) tea.Cmd {
	// Check if this is an agent tool session and parse it.
	if _, _, ok := session.ParseAgentToolSessionID(event.SessionID); !ok {
		return nil
	}
	// Subagent activity means work is running; keep the strip spinner
	// (and with it the reconcile backstop) alive.
	return m.tickTaskSpinner()
}

func (m *UI) handleDialogMsg(msg tea.Msg) tea.Cmd {
	action := m.dialog.Update(msg)
	if action == nil {
		// The dialog consumed the message without asking for anything, so
		// the update changed nothing but what is drawn over the frame:
		// the regions under it can be served from memory.
		m.markScrollOnly()
	}
	return m.handleAction(action)
}

// handleAction carries out what a dialog, or a command invoked from the
// editor, asked for.
func (m *UI) handleAction(action dialog.Action) tea.Cmd {
	var cmds []tea.Cmd
	if action == nil {
		return nil
	}
	if idle, ok := action.(dialog.IdleAction); ok && m.isAgentBusy() {
		return util.ReportAgentBusy(idle.RequiresIdle())
	}

	switch msg := action.(type) {
	// Generic dialog messages
	case dialog.ActionClose:
		// Closing the theme picker without confirming drops the preview.
		if front := m.dialog.DialogLast(); front != nil && front.ID() == dialog.ThemesID {
			m.revertThemePreview()
		}

		m.dialog.CloseFrontDialog()

		if m.focus == uiFocusEditor {
			cmds = append(cmds, m.focusEditor())
		}
	case dialog.ActionOpenImage:
		cmds = append(cmds, openImageExternally(msg.Image))
	case dialog.ActionCmd:
		if msg.Cmd != nil {
			cmds = append(cmds, msg.Cmd)
		}

	// Session dialog messages.
	case dialog.ActionSelectSession:
		m.dialog.CloseDialog(dialog.SessionsID)
		cmds = append(cmds, m.loadSession(msg.Session.ID))

	// Open dialog message.
	case dialog.ActionOpenDialog:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openDialog(msg.DialogID); cmd != nil {
			cmds = append(cmds, cmd)
		}

	// Server manager messages. The dialogs stay open; state events
	// refresh them as the operation takes effect.
	case dialog.ActionMCPReconnect:
		cmds = append(cmds, m.reconnectMCP(msg.Name))
	case dialog.ActionMCPDisableForSession:
		cmds = append(cmds, m.disableMCPForSession(msg.Name))
	case dialog.ActionOpenMCPAuth:
		cmds = append(cmds, fetchMCPPendingAuth(m.com.Workspace))
	case dialog.ActionLSPRestart:
		cmds = append(cmds, m.restartLSP(msg.Name))
	case dialog.ActionLSPSetSessionDisabled:
		cmds = append(cmds, m.setLSPSessionDisabled(msg.Name, msg.Disabled))

	// Command dialog messages.
	case dialog.ActionSelectNotificationStyle:
		if cfg := m.com.Config(); cfg != nil && cfg.Options != nil {
			// Switch the backend now from a copy: the published config is
			// never mutated in place, and the write that updates it may be
			// a server round trip, which the key press does not wait on.
			opts := *cfg.Options
			opts.Notifications = msg.Style
			chosen := *cfg
			chosen.Options = &opts
			m.notifyBackend = m.notificationRouter(selectNotificationBackend(m.caps, &chosen))
			style := msg.Style
			cmds = append(cmds, func() tea.Msg {
				if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.notifications", style); err != nil {
					return util.ReportError(err)()
				}
				return util.NewInfoMsg("Notifications set to: " + style)
			})
		}
		m.dialog.CloseDialog(dialog.NotificationsID)
	case dialog.ActionNewSession:
		if cmd := m.newSession(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionInvoke:
		cmds = append(cmds, m.invoke(msg))
	case dialog.ActionRun:
		m.closeCommandDialogs()
		cmds = append(cmds, m.handleAction(msg.Action))
	case dialog.ActionOpenArguments:
		m.closeCommandDialogs()
		m.dialog.OpenDialog(dialog.NewArguments(m.com, msg.Action, msg.Args))
	case dialog.ActionInsertInvocation:
		if !m.editorReadsInvocations() || m.invocationPrefix() == "" {
			cmds = append(cmds, m.handleAction(dialog.ActionOpenArguments{Action: msg.Action}))
			break
		}
		m.closeCommandDialogs()
		cmds = append(cmds, m.insertInvocation(msg.Name))
	case dialog.ActionCompact:
		focus := msg.Args.Value("focus")
		cmds = append(cmds, func() tea.Msg {
			err := m.com.Workspace.AgentSummarize(context.Background(), msg.SessionID, focus)
			if err != nil {
				return util.ReportError(err)()
			}
			return nil
		})
	case dialog.ActionSetGoal:
		cmds = append(cmds, m.setGoal(msg.Args.Value("condition")))
	case dialog.ActionClearGoal:
		cmds = append(cmds, m.clearGoal())
	case dialog.ActionSaveSummary:
		cmds = append(cmds, m.saveSummaryToFile(msg.SessionID))
	case dialog.ActionExportConversation:
		cmds = append(cmds, m.exportConversationToFile(msg.SessionID))
	case dialog.ActionCopyLastMessage:
		cmds = append(cmds, m.copyLastMessage())
	case dialog.ActionRewindConfirmed:
		m.dialog.CloseDialog(dialog.RewindID)
		cmds = append(cmds, m.rewindSession(msg.SessionID, msg.MessageID, msg.Prompt, msg.Mode))
	case dialog.ActionToggleHelp:
		m.status.ToggleHelp()
		m.updateLayoutAndSize()
	case dialog.ActionExternalEditor:
		editorValue, shell := m.textarea.Value(), false
		if m.bangMode {
			if prefix := m.shellPrefix(); prefix != "" {
				editorValue = prefix + editorValue
			} else {
				shell = true
			}
		}
		cmds = append(cmds, m.openEditor(editorValue, shell))
	case dialog.ActionToggleThinking:
		cmds = append(cmds, m.updateAgentModelCmd(func() tea.Msg {
			cfg := m.com.Config()
			if cfg == nil {
				return util.ReportError(errors.New("configuration not found"))()
			}

			agentCfg, ok := cfg.Agents[config.AgentCoder]
			if !ok {
				return util.ReportError(errors.New("agent configuration not found"))()
			}

			currentModel := cfg.Models[agentCfg.Model]
			currentModel.Think = !currentModel.Think
			if err := m.com.Workspace.UpdatePreferredModel(config.ScopeGlobal, agentCfg.Model, currentModel); err != nil {
				return util.ReportError(err)()
			}
			m.com.Workspace.UpdateAgentModel(context.TODO())
			status := "disabled"
			if currentModel.Think {
				status = "enabled"
			}
			return util.NewInfoMsg("Thinking mode " + status)
		}))
	case dialog.ActionToggleMouseSupport:
		cfg := m.com.Config()
		if cfg == nil {
			cmds = append(cmds, util.ReportError(errors.New("configuration not found")))
			break
		}
		// Flip the field on the main update path so it never races with
		// View() reading m.mouseEnabled from a background command's
		// goroutine; only the (possibly slow) config write is deferred.
		mouseEnabled := cfg.Options == nil || cfg.Options.TUI.MouseEnabled()
		newValue := !mouseEnabled
		m.mouseEnabled = newValue
		cmds = append(cmds, func() tea.Msg {
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.mouse", newValue); err != nil {
				return util.ReportError(err)()
			}

			status := "disabled"
			if newValue {
				status = "enabled"
			}
			return util.NewInfoMsg("Mouse support " + status)
		})
	case dialog.ActionQuit:
		cmds = append(cmds, tea.Quit)
	case dialog.ActionInitializeProject:
		cmds = append(cmds, m.initializeProject())

	case dialog.ActionSelectModel:
		if cmd := m.handleSelectModel(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionSelectReasoningEffort:
		if cmd := m.handleSelectReasoningEffort(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionConfigureProvider:
		m.dialog.CloseDialog(dialog.ModelsID)
		cmds = append(cmds, m.configureProvider(msg.ProviderID))
	case dialog.ActionSaveProvider:
		cmds = append(cmds, m.saveProvider(msg))
	case dialog.ActionRemoveProvider:
		cmds = append(cmds, m.removeProvider(msg.ProviderID))
	case dialog.ActionProviderConfigured:
		cmds = append(cmds, m.providerConfigured(msg.ProviderID))
	case dialog.ActionPreviewTheme:
		m.previewTheme(msg.Name)
		if msg.Cmd != nil {
			cmds = append(cmds, msg.Cmd)
		}
	case dialog.ActionSelectTheme:
		// The chosen theme stays on screen while the write happens off
		// the key path; the preview snapshot is kept until it lands, so a
		// failed write can put the previous theme back.
		m.previewTheme(msg.Name)
		m.dialog.CloseDialog(dialog.ThemesID)
		name := msg.Name
		cmds = append(cmds, func() tea.Msg {
			return themeSavedMsg{name: name, err: m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.theme", name)}
		})

	case dialog.ActionMentionSelected:
		m.dialog.CloseDialog(dialog.MentionPickerID)
		switch value := msg.Value.(type) {
		case completions.FileCompletionValue:
			cmds = append(cmds, m.insertFileCompletion(value.Path))
		case completions.ResourceCompletionValue:
			cmds = append(cmds, m.insertMCPResourceCompletion(value))
		case completions.SubagentCompletionValue:
			cmds = append(cmds, m.insertSubagentCompletion(value.Name))
		}
		// The anchor resets only after the insertion has read it.
		m.closeCompletions()

	case dialog.ActionMentionCancelled:
		m.dialog.CloseDialog(dialog.MentionPickerID)
		// The typed "@" stays in the editor as ordinary text; only the
		// picker closes.
		m.closeCompletions()

	case dialog.ActionRunCustomCommand:
		cmds = append(cmds, m.runCustomCommand(msg.Command, msg.Args))
	case dialog.ActionRunMCPPrompt:
		cmds = append(cmds, m.runMCPPrompt(msg.Prompt.Spec().Title, msg.Prompt.ClientID, msg.Prompt.PromptID, msg.Args.Values))
	default:
		cmds = append(cmds, util.CmdHandler(msg))
	}

	return tea.Batch(cmds...)
}

// applyPendingModelAction applies a model or effort selection queued
// while the agent was mid-turn. Called on the busy-to-idle edge so the
// choice lands between turns.
func (m *UI) applyPendingModelAction() tea.Cmd {
	pending := m.pendingModelAction
	m.pendingModelAction = nil
	switch action := pending.(type) {
	case dialog.ActionSelectModel:
		return m.handleSelectModel(action)
	case dialog.ActionSelectReasoningEffort:
		return m.handleSelectReasoningEffort(action)
	}
	return nil
}

func (m *UI) handleKeyPressMsg(msg tea.KeyPressMsg) tea.Cmd {
	var cmds []tea.Cmd

	if key.Matches(msg, m.keyMap.Quit) {
		// Always handle quit keys first: the first press arms a short
		// window, a second press within it quits without a dialog.
		if cmd := m.quit(); cmd != nil {
			cmds = append(cmds, cmd)
		}

		return tea.Batch(cmds...)
	}

	// Route all messages to dialog if one is open.
	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	// The dismiss key drops a pinned error wherever focus is; with no
	// error showing it falls through to whatever else the key means.
	if key.Matches(msg, m.keyMap.DismissError) && m.status.DismissError() {
		return nil
	}

	// Tab always toggles focus between editor and chat, even when
	// an inline editor is active. This lets users collapse the
	// question form to view chat.
	if m.activeInline != nil && key.Matches(msg, m.keyMap.Tab) {
		if m.focus == uiFocusEditor {
			m.focus = uiFocusMain
			m.activeInline.SetFocused(false)
			cmds = append(cmds, m.focusChat(chatEntryCycled))
		} else {
			cmds = append(cmds, m.focusEditor())
		}
		m.updateLayoutAndSize()
		return tea.Batch(cmds...)
	}

	// Route keys to active inline editor if one is showing.
	if m.activeInline != nil && m.focus == uiFocusEditor {
		if done, cmd := m.activeInline.HandleKey(msg); done {
			cmds = append(cmds, m.closeInlineEditor())
		} else {
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			if m.activeInline.HeightChanged() {
				m.updateLayoutAndSize()
			}
		}
		return tea.Batch(cmds...)
	}

	// A search takes escape for itself: it dismisses the search rather
	// than arming the stop sequence.
	if key.Matches(msg, m.keyMap.Dialog.Close) {
		switch {
		case m.focus == uiFocusEditor && m.historySearch.Active():
			m.closeHistorySearch()
			return tea.Batch(cmds...)
		case m.focus == uiFocusMain && m.transcriptSearch.active():
			return tea.Batch(append(cmds, m.closeTranscriptSearch())...)
		}
	}

	if key.Matches(msg, m.keyMap.Chat.Cancel) {
		// The transcript's own escape meaning goes first: escape closes
		// the level the user opened before the press counts toward the
		// stop, so the expansion a run watched from the chat is closed
		// with the key that was armed to stop it.
		if m.focus == uiFocusMain && m.state == uiChat && m.chat.AscendSelectedItem() {
			m.esc.clear()
			return tea.Batch(cmds...)
		}
		if consumed, cmd := m.handleEscape(); consumed {
			return tea.Batch(append(cmds, cmd)...)
		}
	}

	switch m.state {
	case uiChat, uiLanding:
		switch m.focus {
		case uiFocusEditor:
			return m.handleEditorKeyMsg(msg)
		case uiFocusMain:
			return m.handleChatKeyMsg(msg)
		case uiFocusTasks:
			// The background tasks strip: up/down move the cursor through
			// the rows, enter/space switch the transcript to the row's
			// session, esc or tab leave. Update never leaves focus on
			// a vanished strip, see leaveVanishedTasks.
			if consumed, cmd := m.handleTaskKey(msg); consumed {
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
				break
			}
			globalCmds, _ := m.handleGlobalKeys(msg)
			cmds = append(cmds, globalCmds...)
		default:
			globalCmds, _ := m.handleGlobalKeys(msg)
			cmds = append(cmds, globalCmds...)
		}
	default:
		globalCmds, _ := m.handleGlobalKeys(msg)
		cmds = append(cmds, globalCmds...)
	}

	return tea.Sequence(cmds...)
}

// handleGlobalKeys applies the keys that work wherever focus is: they
// open the dialogs, move between the regions and steer the process.
// The focused component only sees a key none of them took.
func (m *UI) handleGlobalKeys(msg tea.KeyPressMsg) ([]tea.Cmd, bool) {
	var cmds []tea.Cmd
	switch {
	case key.Matches(msg, m.keyMap.Chat.BackgroundTasks):
		if m.focus == uiFocusTasks {
			cmds = append(cmds, m.focusEditorFromTasks())
		} else if m.state == uiChat && m.taskRowCount() > 0 {
			m.focusTasks()
		}
		return cmds, true
	case key.Matches(msg, m.keyMap.Help):
		// One handler per action: the key and the palette entry
		// cannot drift apart.
		if cmd := m.handleAction(dialog.ActionToggleHelp{}); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return cmds, true
	case key.Matches(msg, m.keyMap.Commands):
		if cmd := m.openCommandsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return cmds, true
	case key.Matches(msg, m.keyMap.Models):
		if cmd := m.openModelsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return cmds, true
	case key.Matches(msg, m.keyMap.Sessions):
		if cmd := m.openSessionsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return cmds, true
	case key.Matches(msg, m.keyMap.Themes):
		if cmd := m.openThemesDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return cmds, true
	case key.Matches(msg, m.keyMap.Chat.Details):
		// ctrl+d is the editor's forward-delete while the prompt has
		// focus (see handleDeletionKey); the transcript's details
		// toggle must not steal it.
		if m.focus != uiFocusEditor && m.state == uiChat && m.hasSession() {
			m.toggleDetails()
			return cmds, true
		}
	case key.Matches(msg, m.keyMap.Chat.EndFollow):
		// ctrl+end moves the editor's cursor to the end of the input;
		// jumping the transcript stays a chat-view binding.
		if m.focus != uiFocusEditor && m.state == uiChat && m.hasSession() {
			if cmd := m.chat.ScrollToBottomAndSelectLast(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return cmds, true
		}
	case key.Matches(msg, m.keyMap.Suspend):
		if m.isAnyAgentBusy() {
			cmds = append(cmds, util.ReportAgentBusy("suspending"))
			return cmds, true
		}
		cmds = append(cmds, tea.Suspend)
		return cmds, true
	case key.Matches(msg, m.keyMap.ParentSession):
		if m.session != nil && m.session.ParentSessionID != "" {
			cmds = append(cmds, m.loadSession(m.session.ParentSessionID))
			return cmds, true
		}
	case key.Matches(msg, m.keyMap.ExportConversation):
		if m.hasSession() {
			cmds = append(cmds, m.exportConversationToFile(m.session.ID))
			return cmds, true
		}
	}
	return cmds, false
}

// handleEditorKeyMsg handles a key pressed while the prompt has focus,
// which is where the draft, its history and the shell mode live.
func (m *UI) handleEditorKeyMsg(msg tea.KeyPressMsg) tea.Cmd {
	var cmds []tea.Cmd
	// The history search reads typing into its query: it takes
	// every key the globals do not, so a letter filters instead
	// of editing the draft.
	if m.historySearch.Active() {
		if cmd, handled := m.handleHistorySearchKey(msg); handled {
			cmds = append(cmds, cmd)
		} else {
			globalCmds, _ := m.handleGlobalKeys(msg)
			cmds = append(cmds, globalCmds...)
		}
		return tea.Sequence(cmds...)
	}
	if cmd, handled := m.handleCommandPickerKey(msg); handled {
		cmds = append(cmds, cmd)
		return tea.Sequence(cmds...)
	}
	switch {
	case key.Matches(msg, m.keyMap.Editor.Paste):
		cmds = append(cmds, m.pasteFromClipboard)

	case len(m.strip) > 0 && key.Matches(msg, m.keyMap.Editor.Images):
		m.openLightbox(m.stripImages(), m.strip[0].image)

	case key.Matches(msg, m.keyMap.Editor.SendMessage):
		prevHeight := m.textarea.Height()
		value := m.textarea.Value()
		if before, ok := strings.CutSuffix(value, "\\"); ok {
			// If the last character is a backslash, remove it and add a newline.
			m.textarea.SetValue(before)
			if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
				cmds = append(cmds, cmd)
			}
			break
		}

		draft := strings.TrimSpace(value)

		// Quit words work whatever the agent is doing.
		if draft == "exit" || draft == "quit" {
			m.textarea.Reset()
			return tea.Quit
		}

		// A shell command runs without the agent.
		if m.bangMode && draft != "" {
			m.textarea.Reset()
			if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
				cmds = append(cmds, cmd)
			}
			m.bangMode = false
			m.setEditorPrompt()
			m.randomizePlaceholders()
			m.historyReset()
			return tea.Batch(append(cmds, m.runShellCommand(draft))...)
		}

		// On the landing screen an empty enter resumes the
		// session the cursor is on; anywhere else it clears.
		if draft == "" {
			if m.state == uiLanding && !m.bangMode {
				if sess, ok := m.landingRecent.Selected(); ok {
					m.textarea.Reset()
					cmds = append(cmds, m.handleTextareaHeightChange(prevHeight), m.loadSession(sess.ID))
					return tea.Batch(cmds...)
				}
			}
			m.textarea.Reset()
			cmds = append(cmds, m.handleTextareaHeightChange(prevHeight))
			return tea.Batch(cmds...)
		}

		return m.submitDraft(draft)
	case key.Matches(msg, m.keyMap.Chat.NewSession):
		if !m.hasSession() {
			break
		}
		if cmd := m.handleAction(dialog.ActionNewSession{}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case key.Matches(msg, m.keyMap.Tab):
		if m.state != uiLanding {
			m.setState(m.state, uiFocusMain)
			m.textarea.Blur()
			cmds = append(cmds, m.focusChat(chatEntryCycled))
		}
	case key.Matches(msg, m.keyMap.ShiftTab):
		if cmd := m.focusAboveEditor(chatEntryCycled); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case key.Matches(msg, m.keyMap.Editor.SelectLineUp) && m.isAtEditorTopRow():
		// Shift+up extends a selection upward while there are
		// display rows above. On the top row it first grows the
		// selection to the start of the input, so a selection can
		// be built bottom to top as well as top to bottom; only
		// once there, where it cannot grow, does it leave the
		// editor toward the region above. Unlike the shift+tab
		// cycle it always lands on the transcript's newest entry.
		// Only the arrow key qualifies: a letter alias would be
		// swallowed instead of typed.
		if !m.isAtEditorStart() {
			m.selectToEditorEdge(false)
			break
		}
		if cmd := m.focusAboveEditor(chatEntryFromBelow); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case key.Matches(msg, m.keyMap.Editor.SelectLineDown) && m.isAtEditorBottomRow():
		// On the bottom row shift+down grows the selection to the
		// end of the input; the textarea's own line move stops one
		// rune short of it there.
		m.selectToEditorEdge(true)
	case key.Matches(msg, m.keyMap.Editor.OpenEditor):
		if cmd := m.handleAction(dialog.ActionExternalEditor{}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case key.Matches(msg, m.keyMap.Editor.Newline):
		prevHeight := m.textarea.Height()
		m.textarea.InsertRune('\n')
		m.closeCompletions()
		cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
	case key.Matches(msg, m.keyMap.Editor.CopySelection):
		if m.textarea.HasSelection() {
			cmds = append(cmds, common.CopyToClipboardWithCallback(
				m.textarea.SelectedText(),
				"Selection copied to clipboard",
				nil,
			))
			m.textarea.ClearSelection()
		}
	case key.Matches(msg, m.keyMap.Editor.CutSelection):
		if m.textarea.HasSelection() {
			// The cut copies what the user selected; a token the
			// selection touches is then deleted whole.
			cmds = append(cmds, common.CopyToClipboardWithCallback(
				m.textarea.SelectedText(),
				"Selection cut to clipboard",
				nil,
			))
			prevHeight := m.textarea.Height()
			if !m.deleteSelectionAsUnits() {
				m.textarea.DeleteSelection()
			}
			if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	case key.Matches(msg, m.keyMap.Editor.HistorySearch):
		m.openHistorySearch()
	case m.state == uiLanding && m.textarea.Value() == "" && m.landingRecent.Len() > 0 &&
		key.Matches(msg, m.keyMap.Chat.UpDown):
		// With an empty draft on the landing screen the arrows
		// walk the recent-session list instead of prompt history.
		if key.Matches(msg, m.keyMap.Chat.Up) {
			m.landingRecent.Move(-1)
		} else {
			m.landingRecent.Move(1)
		}
	case key.Matches(msg, m.keyMap.Editor.HistoryPrev):
		cmd := m.handleHistoryUp(msg)
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	case key.Matches(msg, m.keyMap.Editor.HistoryNext):
		cmd := m.handleHistoryDown(msg)
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	case key.Matches(msg, m.keyMap.Editor.Escape):
		cmd := m.handleHistoryEscape(msg)
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	default:
		if globalCmds, handled := m.handleGlobalKeys(msg); handled {
			// Handle global keys first before passing to textarea.
			cmds = append(cmds, globalCmds...)
			break
		}

		// Bang mode: backspace on already-empty prompt exits.
		if m.bangMode && m.bangWasEmpty && msg.Code == tea.KeyBackspace {
			m.bangMode = false
			m.bangWasEmpty = false
			m.setEditorPrompt()
			break
		}

		// Every text deletion goes through the token-unit check
		// first: a deletion whose range touches a paste token
		// takes the token whole, whatever key issued it.
		if handled, cmd := m.handleDeletionKey(msg); handled {
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			break
		}

		// Check for @ trigger before passing to textarea. The anchor
		// is the cursor position, not the end of the text, so a
		// mention picked mid-edit lands where the @ was typed. Only
		// this key reads the draft for it: joining and re-slicing one
		// on every keystroke costs hundreds of microseconds on a long
		// prompt.
		if key.Matches(msg, m.keyMap.Editor.MentionFile) && !m.dialog.ContainsDialog(dialog.MentionPickerID) {
			curValue := m.textarea.Value()
			curRunes := []rune(curValue)
			curIdx := absoluteOffset(curValue, m.textarea.Line(), m.textarea.Column())
			// Only show if beginning of prompt or after whitespace,
			// judged at the cursor.
			if curIdx == 0 || unicode.IsSpace(curRunes[curIdx-1]) {
				m.completionsStartIndex = curIdx
				cmds = append(cmds, m.openMentionPicker())
			}
		}

		// The draft as the key found it: the shell-mode logic compares
		// it against the draft the key leaves behind, and editing while
		// the history is being browsed saves it as the current draft.
		// Nothing else needs it, so a plain insert - the common case -
		// joins no draft at all.
		shellKey := !m.bangMode && key.Matches(msg, m.keyMap.Editor.ShellMode)
		historyBrowsing := m.promptHistory.pos > 0
		var prevDraft string
		if shellKey || m.bangMode || historyBrowsing {
			prevDraft = m.textarea.Value()
		}

		prevHeight := m.textarea.Height()
		cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
		if snap, ok := m.movementSnap(msg); ok {
			m.snapCursorOutOfRef(snap)
		}

		// Bang mode: enter when the shell-mode key is typed
		// at the start of the prompt, optionally preceded by
		// whitespace (either on an empty/whitespace-only prompt or
		// prepended to existing text). Exit on backspace clearing
		// the last character.
		if shellKey {
			newVal := m.textarea.Value()
			trimmedNew := strings.TrimLeftFunc(newVal, unicode.IsSpace)
			trimmedCur := strings.TrimLeftFunc(prevDraft, unicode.IsSpace)
			stripped, typedShell := m.cutShellPrefix(trimmedNew)
			_, hadShell := m.cutShellPrefix(trimmedCur)
			if typedShell && !hadShell {
				m.bangMode = true
				m.bangWasEmpty = len(strings.TrimSpace(prevDraft)) == 0
				m.stripShellPrefixAtCursor(newVal, stripped)
				m.setEditorPrompt()
			}
		} else if m.bangMode {
			if newVal := m.textarea.Value(); newVal == "" && prevDraft != "" {
				// Just cleared last character; mark empty, stay in bang mode.
				m.bangWasEmpty = true
			} else if newVal != "" {
				m.bangWasEmpty = false
			}
		}

		// Any text modification becomes the current draft. With the
		// history at rest that is a no-op - the draft is snapshotted
		// when browsing starts - so the whole-draft join it would cost
		// is skipped, leaving a plain insert free of draft copies.
		if historyBrowsing {
			m.updateHistoryDraft(prevDraft)
		}
	}
	return tea.Sequence(cmds...)
}

// handleChatKeyMsg handles a key pressed while the transcript has focus:
// its search, its selection and the scrolling that walks it.
func (m *UI) handleChatKeyMsg(msg tea.KeyPressMsg) tea.Cmd {
	var cmds []tea.Cmd
	// The search prompt reads typing itself: a letter filters the
	// transcript instead of scrolling it.
	if m.transcriptSearch.query.Active() {
		if cmd, handled := m.handleTranscriptSearchKey(msg); handled {
			cmds = append(cmds, cmd)
		} else {
			globalCmds, _ := m.handleGlobalKeys(msg)
			cmds = append(cmds, globalCmds...)
		}
		return tea.Sequence(cmds...)
	}
	switch {
	case key.Matches(msg, m.keyMap.Chat.Search):
		m.openTranscriptSearch()
	case key.Matches(msg, m.keyMap.Chat.SearchNext):
		cmds = append(cmds, m.stepTranscriptSearch(1))
	case key.Matches(msg, m.keyMap.Chat.SearchPrev):
		cmds = append(cmds, m.stepTranscriptSearch(-1))
	case key.Matches(msg, m.keyMap.Tab):
		// Tab cycles chat -> background tasks (when present) -> editor.
		if m.state == uiChat && m.taskRowCount() > 0 {
			m.chat.Blur()
			m.focusTasks()
		} else {
			cmds = append(cmds, m.focusEditor())
		}
	case key.Matches(msg, m.keyMap.ShiftTab):
		cmds = append(cmds, m.focusEditor())
	case key.Matches(msg, m.keyMap.Chat.NewSession):
		if !m.hasSession() {
			break
		}
		if m.isAgentBusy() {
			cmds = append(cmds, m.handleAction(dialog.ActionNewSession{}))
			break
		}
		cmds = append(cmds, m.focusEditor(), m.handleAction(dialog.ActionNewSession{}))
	case key.Matches(msg, m.keyMap.Chat.Expand):
		m.chat.ToggleExpandedSelectedItem()
	case key.Matches(msg, m.keyMap.Chat.DigIn):
		if img, ok := m.chat.SelectedImage(); ok {
			m.openLightbox(m.chat.Images(), img)
			break
		}
		m.chat.EnterSelectedItem()
	case key.Matches(msg, m.keyMap.Chat.ClearHighlight):
		// Escape goes out one level: a fully rendered call
		// collapses, then the open group. At the top level it
		// keeps its existing meaning.
		m.chat.AscendSelectedItem()
	case key.Matches(msg, m.keyMap.Chat.Up):
		if m.chat.SubCursorUp() {
			break
		}
		m.markScrollOnly()
		m.scrollAndSelect(-1)
	case key.Matches(msg, m.keyMap.Chat.Down):
		if m.chat.SubCursorDown() {
			break
		}
		m.markScrollOnly()
		m.scrollAndSelect(1)
	case key.Matches(msg, m.keyMap.Chat.UpOneItem):
		if m.chat.SubCursorUp() {
			break
		}
		m.chat.SelectPrev()
		m.chat.ScrollToSelected()
	case key.Matches(msg, m.keyMap.Chat.DownOneItem):
		if m.chat.SubCursorDown() {
			break
		}
		if m.chat.SelectNext() {
			m.chat.ScrollToSelected()
			break
		}
		// At the newest item: continue into the region below the
		// transcript.
		if cmd := m.focusBelowChat(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case key.Matches(msg, m.keyMap.Chat.HalfPageUp):
		m.markScrollOnly()
		m.chat.ScrollBy(-m.chat.Height() / 2)
		m.chat.SelectFirstInView()
	case key.Matches(msg, m.keyMap.Chat.HalfPageDown):
		m.markScrollOnly()
		m.chat.ScrollBy(m.chat.Height() / 2)
		m.chat.SelectLastInView()
	case key.Matches(msg, m.keyMap.Chat.PageUp):
		m.markScrollOnly()
		m.chat.ScrollBy(-m.chat.Height())
		m.chat.SelectFirstInView()
	case key.Matches(msg, m.keyMap.Chat.PageDown):
		m.markScrollOnly()
		m.chat.ScrollBy(m.chat.Height())
		m.chat.SelectLastInView()
	case key.Matches(msg, m.keyMap.Chat.Home):
		m.chat.ScrollToTop()
		m.chat.SelectFirst()
	case key.Matches(msg, m.keyMap.Chat.End):
		m.chat.ScrollToBottomAndSelectLast()
	default:
		if ok, cmd := m.chat.HandleKeyMsg(msg); ok {
			cmds = append(cmds, cmd)
		} else {
			globalCmds, _ := m.handleGlobalKeys(msg)
			cmds = append(cmds, globalCmds...)
		}
	}
	return tea.Sequence(cmds...)
}

// scrollAndSelect moves the transcript by delta rows and keeps the
// selection on screen, walking it one item on when the selected one
// scrolled out of view. Callers that changed nothing visible but the
// scroll mark that themselves, so this stays shared by the pointer that
// drags the transcript and the keys that walk it.
func (m *UI) scrollAndSelect(delta int) {
	m.chat.ScrollBy(delta)
	if m.chat.SelectedItemInView() {
		return
	}
	if delta < 0 {
		m.chat.SelectPrev()
	} else {
		m.chat.SelectNext()
	}
	m.chat.ScrollToSelected()
}

func (m *UI) drawHeader(scr uv.Screen, area uv.Rectangle) {
	if m.header == nil {
		return
	}
	m.header.drawHeaderView(scr, area, m.headerView(area.Dx()))
}

// Draw implements [uv.Drawable] and draws the UI model.
func (m *UI) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	m.syncFrameLayout(area)

	// Clear the screen first
	screen.Clear(scr)

	m.drawStable(scr)

	// One clock reading per painted frame: the strip's elapsed column reads
	// it here, and the transcript's durations are carried by item versions.
	cursor, dialogOpen := m.drawOverlays(scr, time.Now())
	if dialogOpen {
		return cursor
	}
	return m.frameCursor()
}

// syncFrameLayout recomputes the layout for area and resizes the components
// when it moved. Update has normally settled this already (see syncLayout);
// doing it here as well catches a drive-by resize and marks the frame dirty,
// so a frame drawn under a stale key is never memoized.
func (m *UI) syncFrameLayout(area uv.Rectangle) {
	layout := m.generateLayout(area.Dx(), area.Dy())
	if m.layout != layout {
		m.layout = layout
		m.updateSize()
	}
}

// drawStable draws the region the frame cache memoizes: the transcript in a
// chat, or the landing view. Everything else is drawn by drawOverlays on top,
// so the cached rows and the rows a keystroke touches cannot drift apart.
func (m *UI) drawStable(scr uv.Screen) {
	switch m.state {
	case uiLanding:
		uv.NewStyledString(m.landingView()).Draw(scr, m.layout.main)
	case uiChat:
		m.chat.Draw(scr, m.layout.main)
	}
}

// drawOverlays draws every region above or beside the stable region: the
// header, the tasks strip, the editor, the command and history overlays and
// the status bar, then the dialog stack. It returns the cursor the stack asks
// for and whether a stack is open. A memoized frame re-flattens exactly the
// rows these draws land on, so every non-stable region must be drawn here.
func (m *UI) drawOverlays(scr uv.Screen, now time.Time) (*tea.Cursor, bool) {
	layout := m.layout
	m.drawHeader(scr, layout.header)

	if m.state == uiChat && layout.tasks.Dy() > 0 {
		m.refreshTasksViewAt(now)
		if m.tasksView != "" {
			uv.NewStyledString(m.tasksView).Draw(scr, layout.tasks)
		}
	}

	m.drawEditorArea(scr, layout.editor)

	// The command picker sits on top of whatever is above the editor and its
	// status line.
	above := layout.editor
	if layout.header.Dy() > 0 {
		above = layout.header
	}
	m.drawCommandPicker(scr, above)
	m.drawHistorySearch(scr, above)

	// Add status and help layer
	m.status.Draw(scr, layout.status)

	// Debugging rendering (visually see when the tui rerenders)
	if m.debugFrame {
		debugView := lipgloss.NewStyle().Background(lipgloss.ANSIColor(rand.Intn(256))).Width(4).Height(2)
		debug := uv.NewStyledString(debugView.String())
		debug.Draw(scr, image.Rectangle{
			Min: image.Pt(4, 1),
			Max: image.Pt(8, 3),
		})
	}

	// This needs to come last to overlay on top of everything. We always pass
	// the full screen bounds because the dialogs will position themselves
	// accordingly.
	if m.dialog.HasDialogs() {
		return m.dialog.Draw(scr, scr.Bounds()), true
	}
	return nil, false
}

// frameCursor is the cursor to place when no dialog owns it.
func (m *UI) frameCursor() *tea.Cursor {
	if m.focus != uiFocusEditor {
		return nil
	}
	if m.layout.editor.Dy() <= 0 {
		// Don't show cursor if editor is not visible.
		return nil
	}
	if m.activeInline != nil {
		// Editor may not start at the screen edge; the inline editor draws
		// from the content origin, below the top frame line.
		origin := m.editorContentOrigin()
		return common.OffsetCursor(m.inlineCursor, origin.X, origin.Y, 0, 0)
	}
	// The textarea draws its own caret inside the frame (virtual cursor), so
	// no protocol cursor is placed for it here: the terminal caret stays out
	// of the way.
	return nil
}

// mouseMode determines the Bubble Tea mouse reporting mode to request
// for the current frame. When mouse support is disabled via
// configuration, no mouse mode is requested so the terminal emulator
// (or tmux) can handle text selection, copy/paste, and scrolling
// natively. Otherwise all motion is reported: both the hover
// affordances on clickable transcript items and the inline editors'
// hover/drag need motion events with no button pressed.
func mouseMode(enabled bool) tea.MouseMode {
	if !enabled {
		return tea.MouseModeNone
	}
	return tea.MouseModeAllMotion
}

// View renders the UI model's view.
func (m *UI) View() tea.View {
	var v tea.View
	v.AltScreen = true
	// The background is always transparent: the terminal's own
	// background shows through.
	v.MouseMode = mouseMode(m.mouseEnabled)
	v.ReportFocus = m.caps.ReportFocusEvents
	v.WindowTitle = home.Short(m.com.Workspace.WorkingDir())

	v.Content, v.Cursor = m.frameContent()
	// options.tui.color never: the frame is the one place every colour
	// leaves the UI, so stripping it here cannot be bypassed by a
	// component that renders its own styled text.
	if m.chat.opts.Display.Plain {
		v.Content = ansi.Strip(v.Content)
	}
	m.applyProgressBar(&v)
	return v
}

// applyProgressBar attaches the terminal progress bar while the agent is
// busy. Kept outside the frame cache so the randomized value stays fresh.
func (m *UI) applyProgressBar(v *tea.View) {
	if m.progressBarEnabled && m.sendProgressBar && m.isAgentBusy() {
		// HACK: use a random percentage to prevent ghostty from hiding it
		// after a timeout.
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, rand.Intn(100))
	}
}

func (m *UI) commandHints() []key.Binding {
	var binds []key.Binding
	if m.shellModeKeyLive() {
		binds = append(binds, m.keyMap.Editor.ShellMode)
	}
	if m.editorPalettesLive() {
		return append(binds, m.keyMap.Editor.Commands)
	}
	return append(binds, m.keyMap.Commands)
}

func (m *UI) editorPalettesLive() bool {
	return m.invocationsLive() && m.textarea.Value() == ""
}

func (m *UI) shellModeKeyLive() bool {
	return m.focus == uiFocusEditor && m.editorTakesPrefixes() && m.textarea.Value() == "" && len(m.shellPrefixes()) > 0
}

// ShortHelp implements [help.KeyMap].
func (m *UI) ShortHelp() []key.Binding {
	var binds []key.Binding
	k := &m.keyMap

	// A dialog owns the keyboard while it is open, so the hints are its
	// own; the bottom-anchored panels leave that status line visible.
	if m.dialog.HasDialogs() {
		return m.dialog.ShortHelp()
	}

	// When an inline editor owns the editor area, its hints describe the
	// keys it handles — and it only handles keys while it is focused, so
	// show the chat's own hints once focus moves away.
	if m.activeInline != nil && m.focus == uiFocusEditor {
		return m.activeInline.ShortHelp()
	}

	// The command picker owns its keys while it shows.
	if m.commandPicker.visible() {
		return m.commandPickerHelp()
	}

	// So does each search, while its keys are the ones routed.
	if m.historySearch.Active() {
		return m.historySearchHelp()
	}
	if m.transcriptSearch.query.Active() {
		return m.transcriptSearchHelp()
	}

	tab := k.Tab

	switch m.state {
	case uiChat:
		if b, ok := m.escHintBinding(); ok {
			binds = append(binds, b)
		}

		switch m.focus {
		case uiFocusEditor:
			tab.SetHelp(keys.HelpKeys(tab), "focus chat")
		default:
			tab.SetHelp(keys.HelpKeys(tab), "focus editor")
		}

		binds = append(binds, tab)
		binds = append(binds, m.commandHints()...)
		binds = append(binds, k.Models)
		// ctrl+s routes wherever a dialog is not open, the prompt
		// included, so the way to another session shows on the one hint
		// row the user actually reads.
		binds = append(binds, k.Sessions)
		// Details only routes while the chat owns the keyboard: with the
		// prompt focused, ctrl+d is forward-delete. The details dialog
		// itself declares the close/toggle hints while open.
		if m.hasSession() && m.focus != uiFocusEditor {
			binds = append(binds, k.Chat.Details)
		}

		switch m.focus {
		case uiFocusEditor:
			binds = append(
				binds,
				k.Editor.Newline,
				k.Editor.HistorySearch,
			)
		case uiFocusMain:
			binds = append(
				binds,
				k.Chat.UpDown,
				k.Chat.UpDownOneItem,
				k.Chat.PageUp,
				k.Chat.PageDown,
				k.Chat.Copy,
				k.Chat.Search,
			)
			if m.transcriptSearch.submitted != "" {
				binds = append(binds, k.Chat.SearchNext, k.Chat.SearchPrev)
			}
		case uiFocusTasks:
			binds = append(
				binds,
				k.Chat.UpDown,
				k.Chat.Expand,
				k.Chat.ResumeAgent,
				k.Chat.DismissFinished,
				k.Chat.ClearHighlight,
			)
		default:
		}
	default:
		// TODO: other states
		// if m.session == nil {
		// no session selected
		binds = append(
			binds,
			append(
				m.commandHints(),
				k.Models,
				k.Sessions,
			)...,
		)
		if m.focus == uiFocusEditor {
			binds = append(binds, k.Editor.Newline)
		}
	}

	binds = append(
		binds,
		m.quitHint(),
		k.Help,
	)

	return binds
}

// FullHelp implements [help.KeyMap].
func (m *UI) FullHelp() [][]key.Binding {
	// A dialog owns the keyboard while it is open, so the hints are its
	// own; the bottom-anchored panels leave that status line visible.
	if m.dialog.HasDialogs() {
		return m.dialog.FullHelp()
	}

	// When an inline editor owns the editor area, its hints describe the
	// keys it handles — and it only handles keys while it is focused.
	if m.activeInline != nil && m.focus == uiFocusEditor {
		return [][]key.Binding{m.activeInline.ShortHelp()}
	}

	// The command picker owns its keys while it shows.
	if m.commandPicker.visible() {
		return [][]key.Binding{m.commandPickerHelp()}
	}

	if m.historySearch.Active() {
		return [][]key.Binding{m.historySearchHelp()}
	}
	if m.transcriptSearch.query.Active() {
		return [][]key.Binding{m.transcriptSearchHelp()}
	}

	var binds [][]key.Binding
	k := &m.keyMap
	help := k.Help
	help.SetHelp(keys.HelpKeys(help), "less")
	hasSession := m.hasSession()

	switch m.state {
	case uiChat:
		if b, ok := m.escHintBinding(); ok {
			binds = append(binds, []key.Binding{b})
		}

		mainBinds := []key.Binding{}
		tab := k.Tab
		switch m.focus {
		case uiFocusEditor:
			tab.SetHelp(keys.HelpKeys(tab), "focus chat")
		default:
			tab.SetHelp(keys.HelpKeys(tab), "focus editor")
		}

		mainBinds = append(mainBinds, tab)
		mainBinds = append(mainBinds, m.commandHints()...)
		mainBinds = append(
			mainBinds,
			k.Models,
			k.Sessions,
			k.Themes,
		)
		if hasSession {
			mainBinds = append(mainBinds, k.Chat.NewSession, k.Chat.EndFollow, k.ExportConversation, k.Chat.Details)
		}

		binds = append(binds, mainBinds)

		switch m.focus {
		case uiFocusEditor:
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.HistorySearch,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
				k.Editor.SelectAll,
				k.Editor.SelectLineUp,
				k.Editor.SelectLineDown,
				k.Editor.CopySelection,
				k.Editor.CutSelection,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.Paste)
			}
			if len(m.strip) > 0 {
				editorBinds = append(editorBinds, k.Editor.Images)
			}
			binds = append(binds, editorBinds)
		case uiFocusMain:
			binds = append(
				binds,
				[]key.Binding{
					k.Chat.UpDown,
					k.Chat.UpDownOneItem,
					k.Chat.PageUp,
					k.Chat.PageDown,
					k.Chat.Search,
				},
				[]key.Binding{
					k.Chat.HalfPageUp,
					k.Chat.HalfPageDown,
					k.Chat.Home,
					k.Chat.End,
					k.Chat.EndFollow,
				},
				[]key.Binding{
					k.Chat.Copy,
					k.Chat.ClearHighlight,
				},
			)
			if m.transcriptSearch.submitted != "" {
				binds = append(binds, []key.Binding{k.Chat.SearchNext, k.Chat.SearchPrev})
			}
		case uiFocusTasks:
			binds = append(
				binds,
				[]key.Binding{
					k.Chat.UpDown,
					k.Chat.Expand,
					k.Chat.ResumeAgent,
					k.Chat.DismissFinished,
				},
				[]key.Binding{
					k.Chat.ClearHighlight,
					k.Chat.BackgroundTasks,
				},
			)
		default:
		}
	default:
		if m.session == nil {
			// no session selected
			binds = append(
				binds,
				append(
					m.commandHints(),
					k.Models,
					k.Sessions,
					k.Themes,
				),
			)
			if m.landingRecent.Len() > 0 {
				binds = append(binds, []key.Binding{k.Chat.UpDown, k.Dialog.Select})
			}
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
				k.Editor.SelectAll,
				k.Editor.SelectLineUp,
				k.Editor.SelectLineDown,
				k.Editor.CopySelection,
				k.Editor.CutSelection,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.Paste)
			}
			if len(m.strip) > 0 {
				editorBinds = append(editorBinds, k.Editor.Images)
			}
			binds = append(binds, editorBinds)
		}
	}

	binds = append(
		binds,
		[]key.Binding{
			help,
			m.quitHint(),
		},
	)

	return binds
}

func (m *UI) currentModelSupportsImages() bool {
	cfg := m.com.Config()
	if cfg == nil {
		return false
	}
	agentCfg, ok := cfg.Agents[config.AgentCoder]
	if !ok {
		return false
	}
	model := cfg.GetModelByType(agentCfg.Model)
	return model != nil && model.SupportsImages
}

// syncLayout recomputes the layout for the current window and resizes the
// components when it moved.
func (m *UI) syncLayout() {
	if m.width == 0 || m.height == 0 {
		return
	}
	if layout := m.generateLayout(m.width, m.height); layout != m.layout {
		m.layout = layout
		m.updateSize()
	}
}

// updateLayoutAndSize updates the layout and sizes of UI components.
func (m *UI) updateLayoutAndSize() {
	// First pass sizes components from the current textarea height.
	m.layout = m.generateLayout(m.width, m.height)
	prevHeight := m.textarea.Height()
	m.updateSize()

	// SetWidth can change textarea height due to soft-wrap recalculation.
	// If that happens, run one reconciliation pass with the new height.
	if m.textarea.Height() != prevHeight {
		m.layout = m.generateLayout(m.width, m.height)
		m.updateSize()
	}
}

// handleTextareaHeightChange checks whether the textarea height changed and,
// if so, recalculates the layout. When the chat is in follow mode it keeps
// the view scrolled to the bottom. The returned command, if non-nil, must be
// batched by the caller.
func (m *UI) handleTextareaHeightChange(prevHeight int) tea.Cmd {
	if m.textarea.Height() == prevHeight {
		return nil
	}
	// The editor band is clamped to what the frame can spare, so a
	// textarea growing under that clamp changes its own height without
	// moving anything on screen. Only a layout that actually moved pays
	// the SetWidth and relayout.
	if m.width > 0 && m.height > 0 && m.generateLayout(m.width, m.height) == m.layout {
		return nil
	}
	m.updateLayoutAndSize()
	if m.state == uiChat && m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
	return nil
}

// updateTextarea updates the textarea for msg and then reconciles layout if
// the textarea height changed as a result.
func (m *UI) updateTextarea(msg tea.Msg) tea.Cmd {
	return m.updateTextareaWithPrevHeight(msg, m.textarea.Height())
}

// editorContentOrigin returns the top-left cell of the editor's
// content - the textarea - directly below the top frame line. It is
// the single source for everything that translates between screen
// space and the editor's local space (cursor positioning, mouse
// forwarding, the completions popup), so none of them can drift from
// what drawEditorArea draws.
func (m *UI) editorContentOrigin() image.Point {
	return image.Pt(m.layout.editor.Min.X, m.layout.editor.Min.Y+1+m.stripRows()) // +1: top frame line
}

// forwardMouseToTextarea forwards a mouse event to the textarea with
// coordinates translated into the textarea's local space. It reports whether
// the event landed within the textarea's rendered region and was forwarded.
func (m *UI) forwardMouseToTextarea(msg tea.MouseMsg) bool {
	mouse := msg.Mouse()

	// The textarea is rendered inside layout.editor.
	origin := m.editorContentOrigin()

	// The textarea occupies its own height starting at the origin.
	area := image.Rectangle{Min: origin, Max: origin.Add(image.Pt(m.layout.editor.Dx(), m.textarea.Height()))}
	point := image.Pt(mouse.X, mouse.Y)
	if !point.In(area) {
		if _, click := msg.(tea.MouseClickMsg); click || !m.textareaMouseSelecting {
			return false
		}
		point = clampToRect(point, area)
	}

	rel := tea.Mouse{
		X:      point.X - origin.X,
		Y:      point.Y - origin.Y,
		Button: mouse.Button,
		Mod:    mouse.Mod,
	}

	switch msg.(type) {
	case tea.MouseClickMsg:
		if rel.Button != uv.MouseLeft {
			return false
		}
		m.textareaMouseSelecting = true
		m.textarea.BeginSelection(rel.X, rel.Y)
		return true
	case tea.MouseMotionMsg:
		if !m.textareaMouseSelecting {
			return true
		}
		m.textarea.ExtendSelection(rel.X, rel.Y)
		return true
	case tea.MouseReleaseMsg:
		// The release carries the final point: a drag that outran the
		// motion throttle ends where the button came up, not where the
		// last accepted motion sample did.
		m.textarea.ExtendSelection(rel.X, rel.Y)
		m.textarea.EndSelection()
		m.textareaMouseSelecting = false
		if !m.textarea.HasSelection() {
			m.snapCursorOutOfRef(snapToStart)
		}
		return true
	default:
		return false
	}
}

// updateTextareaWithPrevHeight is for cases when the height of the layout may
// have changed.
//
// Particularly, it's for cases where the textarea changes before
// textarea.Update is called (for example, SetValue, Reset, and InsertRune). We
// pass the height from before those changes took place so we can compare
// "before" vs "after" sizing and recalculate the layout if the textarea grew
// or shrank.
func (m *UI) updateTextareaWithPrevHeight(msg tea.Msg, prevHeight int) tea.Cmd {
	ta, cmd := m.textarea.Update(msg)
	m.textarea = ta
	return tea.Batch(cmd, m.handleTextareaHeightChange(prevHeight))
}

// updateSize updates the sizes of UI components based on the current layout.
func (m *UI) updateSize() {
	m.invalidateFrames()

	// Set status width
	m.status.SetWidth(m.layout.status.Dx())

	m.chat.SetSize(m.layout.main.Dx(), m.layout.main.Dy())
	// The textarea asks for no more rows than the frame can spare, so a
	// long draft on a short terminal never grows the editor past the
	// layout's own clamp (see layoutSpec).
	m.textarea.MaxHeight = min(TextareaMaxHeight, max(TextareaMinHeight, m.layout.editorLimit-editorFrameRows-m.stripRows()))
	m.textarea.SetWidth(m.layout.editor.Dx())
}

// splitOffEditor slices the compact status line and the prompt textarea off
// the bottom of area: one row for the status line with editorHeight rows of
// editor directly beneath it, so the two can never drift apart. It then
// expands both by sideMargin cells so they run flush to the screen edges -
// it must cancel exactly the side inset the caller's state applied to area
// (via its ancestor appRect), not a hardcoded guess, or the two drift apart
// exactly as they did when uiLanding's extra padding went uncancelled.
// Shared by every state with an editor so they can't diverge again.
func splitOffEditor(area image.Rectangle, editorHeight, sideMargin int) (rest, header, editor image.Rectangle) {
	layout.Vertical(
		layout.Len(area.Dy()-editorHeight-1),
		layout.Len(1),
		layout.Fill(1),
	).Split(area).Assign(&rest, &header, &editor)
	for _, r := range []*image.Rectangle{&header, &editor} {
		r.Min.X -= sideMargin
		r.Max.X += sideMargin
	}
	return rest, header, editor
}

// layoutSpec is the whole input [buildLayout] works from: the terminal
// size and the row counts the model resolves for the bands. Keeping it a
// value is what makes the layout a pure function of its inputs, so it can
// be memoized and Update and Draw can never disagree about it.
type layoutSpec struct {
	width  int
	height int
	state  uiState
	// editorRows is the editor's height, its frame rules included,
	// already clamped to what the terminal can spare.
	editorRows int
	// editorLimit is the most rows the editor may occupy at this size;
	// updateSize bounds the textarea's own height with it.
	editorLimit int
	helpRows    int
	tasksRows   int
}

// layoutSpec derives the spec for terminal size (w, h) from the model's
// current state.
func (m *UI) layoutSpec(w, h int) layoutSpec {
	spec := layoutSpec{width: w, height: h, state: m.state, helpRows: 1}
	if m.status != nil {
		// The error lane draws above the hint row, so the layout must
		// reserve what it needs before the frame is composed.
		spec.helpRows += m.status.ExtraRows(w)
	}
	if m.status != nil && m.status.ShowingAll() {
		var helpKeyMap help.KeyMap = m
		for _, row := range helpKeyMap.FullHelp() {
			spec.helpRows = max(spec.helpRows, len(row))
		}
	}
	if m.state == uiChat {
		spec.tasksRows = m.tasksAreaHeight()
	}

	// The editor never takes rows the transcript needs: the status line,
	// a minimum transcript and the tasks strip are fixed costs of the
	// frame, so whatever they leave is the editor's whole budget. A long
	// draft on a short terminal then costs the transcript nothing
	// instead of pushing it off screen.
	appRows := appAreaRows(h, spec.helpRows)
	spare := appRows - statusRows - minChatRows
	spec.tasksRows = min(spec.tasksRows, max(0, spare))
	spec.editorLimit = max(0, spare-spec.tasksRows)
	spec.editorRows = min(m.editorContentHeight()+editorFrameRows, spec.editorLimit)
	return spec
}

// editorContentHeight is the rows the editor's content asks for: the
// textarea's height, or the active inline editor's.
func (m *UI) editorContentHeight() int {
	if m.activeInline == nil {
		return m.textarea.Height() + m.stripRows()
	}
	// The editor content width depends only on terminal width and layout
	// (not on editor height), so passing the current frame's width to
	// Height() keeps layout in sync with the width Draw will use,
	// preventing flicker during fast resize.
	editorWidth := m.editorContentWidth()
	if m.focus != uiFocusEditor {
		if qf, ok := m.activeInline.(*dialog.QuestionForm); ok && m.shouldCollapseQuestion(qf) {
			return qf.CollapsedHeight() + 1
		}
	}
	return m.activeInline.Height(editorWidth)
}

// appAreaRows is the height of the app area for a terminal of height h
// with a help block of helpRows: the one row the app's top margin gives
// up is already subtracted.
func appAreaRows(h, helpRows int) int {
	return max(0, h-helpRows-1)
}

// generateLayout calculates the layout rectangles for all UI components based
// on the current UI state and terminal dimensions. It is memoized on the
// spec it derives, so a frame that changed nothing computes it once.
func (m *UI) generateLayout(w, h int) uiLayout {
	spec := m.layoutSpec(w, h)
	if m.layoutMemo.valid && m.layoutMemo.spec == spec {
		return m.layoutMemo.layout
	}
	built := buildLayout(spec)
	m.layoutMemo = layoutMemo{spec: spec, layout: built, valid: true, builds: m.layoutMemo.builds + 1}
	return built
}

// buildLayout lays out the bands for the given spec. It reads no model
// state, so an unchanged spec always yields the same layout.
func buildLayout(spec layoutSpec) uiLayout {
	// The screen area we're working with
	area := image.Rect(0, 0, spec.width, spec.height)

	// Add app margins. The app area runs all the way down to the help
	// row: the editor and task strip sit directly above the hints, and
	// the transcript gets the row a separator would have wasted.
	var appRect, helpRect image.Rectangle
	layout.Vertical(
		layout.Len(max(0, spec.height-spec.helpRows)),
		layout.Fill(1),
	).Split(area).Assign(&appRect, &helpRect)
	appRect.Min.Y += 1
	appRect.Min.X += 1
	appRect.Max.X -= 1

	// sideMargin tracks how many cells of left/right inset appRect now
	// carries, so splitOffEditor can cancel exactly that much rather than
	// a hardcoded amount that silently goes stale when a state's padding
	// changes here.
	sideMargin := 1
	if spec.state == uiLanding {
		// extra padding on left and right for the landing state
		appRect.Min.X += 1
		appRect.Max.X -= 1
		sideMargin = 2
	}

	out := uiLayout{
		area:        area,
		status:      helpRect,
		editorLimit: spec.editorLimit,
	}

	// Handle different app states
	switch spec.state {
	case uiLanding:
		// Layout
		//
		// main
		// ------
		// header (compact status line)
		// editor
		// ------
		// help
		mainRect, headerRect, editorRect := splitOffEditor(appRect, spec.editorRows, sideMargin)
		out.header = headerRect
		out.main = mainRect
		out.editor = editorRect

	case uiChat:
		// Layout
		//
		// main
		// ----
		// tasks (background tasks strip)
		// ------
		// header (compact status line)
		// editor
		// ------
		// help
		mainRect, headerRect, editorRect := splitOffEditor(appRect, spec.editorRows, sideMargin)
		mainRect.Max.X -= 1 // Add padding right
		out.header = headerRect
		// The spec leaves the tasks strip and the minimum transcript
		// room, so the split cannot starve either.
		if spec.tasksRows > 0 {
			var chatRect, tasksRect image.Rectangle
			layout.Vertical(
				layout.Len(mainRect.Dy()-spec.tasksRows),
				layout.Fill(1),
			).Split(mainRect).Assign(&chatRect, &tasksRect)
			out.tasks = tasksRect
			mainRect = chatRect
		}
		out.main = mainRect
		// Add bottom margin to main
		out.main.Max.Y -= 1
		out.editor = editorRect
	}

	return out.normalized()
}

// uiLayout defines the positioning of UI elements.
type uiLayout struct {
	// area is the overall available area.
	area uv.Rectangle

	// header is the compact status line, one row directly above the
	// editor in every state that has one. It is carved together with the
	// editor rect (splitOffEditor) so the two cannot drift apart.
	header uv.Rectangle

	// main is the area for the main pane. (e.g. chat, landing)
	main uv.Rectangle

	// editor is the area for the editor pane.
	editor uv.Rectangle

	// tasks is the area for the background tasks strip (subagents).
	tasks uv.Rectangle

	// status is the area for the status view.
	status uv.Rectangle

	// editorLimit is the most rows the editor may occupy at this size,
	// frame included (see layoutSpec). updateSize bounds the textarea's
	// own height with it.
	editorLimit int
}

// normalized returns the layout with every rect confined to the screen
// area. The band arithmetic subtracts fixed costs (the status line, the
// minimum transcript, main's bottom margin) that a terminal too small to
// hold them cannot pay for; clamping once here is what makes "every rect
// is drawable" an invariant of uiLayout instead of a condition each
// band's maths has to remember.
func (l uiLayout) normalized() uiLayout {
	l.header = l.header.Intersect(l.area)
	l.main = l.main.Intersect(l.area)
	l.editor = l.editor.Intersect(l.area)
	l.tasks = l.tasks.Intersect(l.area)
	l.status = l.status.Intersect(l.area)
	return l
}

// layoutMemo caches the last layout built. The spec is a complete identity
// for the result, and builds counts the misses so tests can assert a frame
// computes the layout at most once.
type layoutMemo struct {
	spec   layoutSpec
	layout uiLayout
	valid  bool
	builds int
}

func (m *UI) openEditor(value string, shell bool) tea.Cmd {
	tmpfile, err := os.CreateTemp("", "msg_*.md")
	if err != nil {
		return util.ReportError(err)
	}
	tmpPath := tmpfile.Name()
	defer tmpfile.Close() //nolint:errcheck
	if _, err := tmpfile.WriteString(value); err != nil {
		return util.ReportError(err)
	}
	cmd, err := editor.Command(
		"harness",
		tmpPath,
		editor.AtPosition(
			m.textarea.Line()+1,
			m.textarea.Column()+1,
		),
	)
	if err != nil {
		return util.ReportError(err)
	}
	// The editor's stderr is the terminal its stdout is. Left unset it
	// would be os.Stderr, which while the TUI runs is the tee that keeps
	// a panic's stack trace (see cmd.teeStderr) - a pipe, not a tty.
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stdout
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		defer func() {
			_ = os.Remove(tmpPath)
		}()

		if err != nil {
			return util.ReportError(err)
		}
		content, err := os.ReadFile(tmpPath)
		if err != nil {
			return util.ReportError(err)
		}
		if len(content) == 0 {
			return util.ReportWarn("Message is empty")
		}
		return openEditorMsg{
			Text:  strings.TrimSpace(string(content)),
			Shell: shell,
		}
	})
}

// editorPromptCells is the label the editor's prompt occupies before the
// text, which is the width the textarea is told its prompt has. It is
// named here because the textarea never gives it back, and the selection
// speaks in cells that include it.
const editorPromptCells = 4

// setEditorPrompt configures the textarea prompt function based on whether
// bang mode is enabled.
func (m *UI) setEditorPrompt() {
	if m.bangMode {
		m.textarea.SetPromptFunc(editorPromptCells, m.bangPromptFunc)
		return
	}
	m.textarea.SetPromptFunc(editorPromptCells, m.normalPromptFunc)
}

// editorGutter is how many cells the prompt and any line numbers take
// before the text starts: the offset between a column of the draft and
// the cell the textarea's selection names it by. The textarea never
// reports it, so it is measured: the first cell that carries a column is
// the gutter plus that column's width, and a plain ASCII cell is one
// column wide, which is the only draft this is asked about.
func (m *UI) editorGutter() int {
	top := -m.textarea.ScrollYOffset()
	for row := range strings.SplitSeq(m.textarea.Value(), "\n") {
		runes := []rune(row)
		if len(runes) == 0 {
			// An empty row is one display line whatever the width.
			top++
			continue
		}
		for x := 0; x <= 2*len(runes)+8; x++ {
			pos := m.textarea.PositionAt(x, top)
			if pos.Col > 0 {
				return max(x-pos.Col, 0)
			}
		}
		return 0
	}
	return editorPromptCells
}

// normalPromptFunc returns the normal editor prompt style ("  ❯ " on first
// line, "::: " on subsequent lines).
func (m *UI) normalPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if info.Focused {
			return "  ❯ "
		}
		return "::: "
	}
	if info.Focused {
		return t.Editor.PromptNormalFocused.Render()
	}
	return t.Editor.PromptNormalBlurred.Render()
}

// bangPromptFunc returns the bang mode editor prompt style with Turtle-colored
// icon and dots.
func (m *UI) bangPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if info.Focused {
			return t.Editor.PromptBangIconFocused.Render()
		}
		return t.Editor.PromptBangIconBlurred.Render()
	}
	if info.Focused {
		return t.Editor.PromptBangDotsFocused.Render()
	}
	return t.Editor.PromptBangDotsBlurred.Render()
}

// closeCompletions resets the mention-insertion state; the picker
// dialog itself closes through the overlay.
func (m *UI) closeCompletions() {
	m.completionsStartIndex = 0
}

// insertCompletionText replaces the '@' that opened the mention picker
// with the given text followed by one space, and leaves the cursor right
// after the insertion so typing resumes where the mention went in. The
// picker's query never reaches the editor, so the '@' rune is all there
// is to replace. Returns false if the replacement cannot be performed.
func (m *UI) insertCompletionText(text string) bool {
	runes := []rune(m.textarea.Value())
	start := m.completionsStartIndex
	if start > len(runes) {
		return false
	}
	end := start
	if start < len(runes) && runes[start] == '@' {
		end = start + 1
	}
	inserted := text + " "
	m.textarea.SetValue(string(runes[:start]) + inserted + string(runes[end:]))
	m.moveCursorToOffset(start + len([]rune(inserted)))
	return true
}

// moveCursorToOffset parks the textarea cursor at the given absolute
// rune offset of its value.
func (m *UI) moveCursorToOffset(offset int) {
	row, col := rowColOfOffset([]rune(m.textarea.Value()), offset)
	m.textarea.MoveToBegin()
	for range row {
		m.textarea.CursorDown()
	}
	m.textarea.SetCursorColumn(col)
}

// insertFileCompletion inserts the selected file path into the textarea,
// replacing the @ that opened the picker. The file's content rides the path
// as an inline
// attachment: it ships with the next send while the path text stays in
// the prompt, and deleting the path drops the content.
func (m *UI) insertFileCompletion(path string) tea.Cmd {
	prevHeight := m.textarea.Height()
	if !m.insertCompletionText(path) {
		return nil
	}
	heightCmd := m.handleTextareaHeightChange(prevHeight)

	absPath, _ := filepath.Abs(path)
	sessionID := m.currentSessionID()
	alreadyRead := slices.Contains(m.sessionFileReads, absPath)
	if !alreadyRead {
		m.sessionFileReads = append(m.sessionFileReads, absPath)
	}
	supportsImages := m.currentModelSupportsImages()

	fileCmd := func() tea.Msg {
		if !supportsImages && common.IsImagePath(path) {
			return util.NewWarnMsg("The current model does not support image attachments")
		}

		if sessionID != "" {
			// Skip attachment if file was already read and hasn't been modified.
			lastRead, err := m.com.Workspace.FileTrackerLastReadTime(context.Background(), sessionID, absPath)
			if err != nil {
				return util.NewErrorMsg(err)
			}
			if !lastRead.IsZero() {
				if info, err := os.Stat(path); err == nil && !info.ModTime().After(lastRead) {
					return nil
				}
			}
		} else if alreadyRead {
			return nil
		}

		// Add the file's content as an inline attachment riding the
		// inserted path text.
		content, err := os.ReadFile(path)
		if err != nil {
			// If it fails, let the LLM handle it later.
			return nil
		}

		return inlineAttachmentMsg{
			reference: path,
			attachment: message.Attachment{
				FilePath: path,
				FileName: filepath.Base(path),
				MimeType: mimeOf(content),
				Content:  content,
			},
		}
	}
	return tea.Batch(heightCmd, fileCmd)
}

// insertSubagentCompletion inserts @name into the textarea, replacing the @
// that opened the picker.
func (m *UI) insertSubagentCompletion(name string) tea.Cmd {
	prevHeight := m.textarea.Height()
	if !m.insertCompletionText("@" + name) {
		return nil
	}
	return m.handleTextareaHeightChange(prevHeight)
}

// insertMCPResourceCompletion inserts the selected resource into the textarea,
// replacing the @ that opened the picker. The resource's content rides the
// inserted text as
// an inline attachment.
func (m *UI) insertMCPResourceCompletion(item completions.ResourceCompletionValue) tea.Cmd {
	displayText := cmp.Or(item.Title, item.URI)

	prevHeight := m.textarea.Height()
	if !m.insertCompletionText(displayText) {
		return nil
	}
	heightCmd := m.handleTextareaHeightChange(prevHeight)

	resourceCmd := func() tea.Msg {
		contents, err := m.com.Workspace.ReadMCPResource(
			context.Background(),
			item.MCPName,
			item.URI,
		)
		if err != nil {
			slog.Warn("Failed to read MCP resource", "uri", item.URI, "error", err)
			return nil
		}
		if len(contents) == 0 {
			return nil
		}

		content := contents[0]
		var data []byte
		if content.Text != "" {
			data = []byte(content.Text)
		} else if len(content.Blob) > 0 {
			data = content.Blob
		}
		if len(data) == 0 {
			return nil
		}

		mimeType := item.MIMEType
		if mimeType == "" && content.MIMEType != "" {
			mimeType = content.MIMEType
		}
		if mimeType == "" {
			mimeType = "text/plain"
		}

		if !m.currentModelSupportsImages() && strings.HasPrefix(mimeType, "image/") {
			return util.NewWarnMsg("The current model does not support image attachments")
		}

		return inlineAttachmentMsg{
			reference: displayText,
			attachment: message.Attachment{
				FilePath: item.URI,
				FileName: displayText,
				MimeType: mimeType,
				Content:  data,
			},
		}
	}
	return tea.Batch(heightCmd, resourceCmd)
}

// isAgentBusy reports whether the current session is busy: a request of
// its own in flight or a bang command running in it. Another session's
// run does not count, so an idle session opened beside a running one
// takes prompts, stops and idle-only actions as idle. It only reads the
// memoized state (it runs in per-message paths like the textarea
// placeholder, where a workspace probe would be an HTTP round-trip per
// keystroke in client/server mode); the value is refreshed off-thread,
// see workspace_cache.go.
func (m *UI) isAgentBusy() bool {
	if m.bangRunning() {
		return true
	}
	return m.agentBusyCache.val
}

// isAnyAgentBusy reports whether any session is busy. It is for what acts
// on the whole process rather than on the current session: suspending
// it freezes every run, and the coordinator's model is shared by all of
// them.
func (m *UI) isAnyAgentBusy() bool {
	return m.anyAgentBusy || len(m.bangRuns) > 0 || m.agentBusyCache.val
}

// hasSession returns true if there is an active session with a valid ID.
func (m *UI) hasSession() bool {
	return m.session != nil && m.session.ID != ""
}

// CurrentSession returns the active session, or nil when there is none.
// It is safe to call after the TUI has exited.
func (m *UI) CurrentSession() *session.Session {
	return m.session
}

// mimeOf detects the MIME type of the given content.
func mimeOf(content []byte) string {
	mimeBufferSize := min(512, len(content))
	return http.DetectContentType(content[:mimeBufferSize])
}

var readyPlaceholders = [...]string{
	"Ready!",
	"Ready...",
	"Ready?",
	"Ready for instructions",
}

var workingPlaceholders = [...]string{
	"Working!",
	"Working...",
	"Brrrrr...",
	"Prrrrrrrr...",
	"Processing...",
	"Thinking...",
}

// randomizePlaceholders selects random placeholder text for the textarea's
// ready and working states.
func (m *UI) randomizePlaceholders() {
	m.workingPlaceholder = workingPlaceholders[rand.Intn(len(workingPlaceholders))]
	m.readyPlaceholder = readyPlaceholders[rand.Intn(len(readyPlaceholders))]
}

// drawEditorArea draws whatever occupies the editor region - the
// active inline editor (or its collapsed form, when focus has moved
// away and it asks to collapse) if one is present, otherwise the
// prompt textarea and its attachments - framed by a rule line above
// and below. Shared by every state with an editor region so they draw
// it identically and can't drift apart; generateLayout reserves the
// frame rows (editorFrameRows) and editorContentOrigin derives the
// content's top from the same knowledge.
func (m *UI) drawEditorArea(scr uv.Screen, editorRect uv.Rectangle) {
	if editorRect.Dy() > editorFrameRows {
		frame := uv.NewStyledString(m.com.Styles.Editor.Frame.Render(
			strings.Repeat("─", editorRect.Dx())))
		frame.Draw(scr, image.Rect(editorRect.Min.X, editorRect.Min.Y, editorRect.Max.X, editorRect.Min.Y+1))
		frame.Draw(scr, image.Rect(editorRect.Min.X, editorRect.Max.Y-1, editorRect.Max.X, editorRect.Max.Y))
		content := editorRect
		content.Min.Y++
		content.Max.Y--
		editorRect = content
	}
	if m.activeInline != nil {
		m.activeInline.SetFocused(m.focus == uiFocusEditor)
		if m.focus == uiFocusEditor {
			m.inlineCursor = m.activeInline.Draw(scr, editorRect)
		} else if qf, ok := m.activeInline.(*dialog.QuestionForm); ok && m.shouldCollapseQuestion(qf) {
			qf.DrawCollapsed(scr, editorRect)
			m.inlineCursor = nil
		} else {
			m.inlineCursor = m.activeInline.Draw(scr, editorRect)
		}
		return
	}
	editorRect = m.drawImageStrip(scr, editorRect)
	editor := uv.NewStyledString(m.textarea.View())
	editor.Draw(scr, editorRect)
	m.styleEditorChips(scr, editorRect)
	m.inlineCursor = nil
}

// applyThemeForProvider swaps the active theme to the one associated with
// the given provider, but only when that theme differs from the one
// already applied. Most providers share a single theme, so re-selecting a
// model from the same theme family would otherwise pay the full cost of
// invalidating the markdown renderer cache and re-rendering the entire
// transcript for no visible change.
func (m *UI) applyThemeForProvider(providerID catalog.InferenceProvider) {
	// A theme configured via options.tui.theme wins over the
	// provider-based mapping; switching providers must not swap it.
	if name := common.ThemeNameFromConfig(m.com.Config()); name != "" {
		m.themeKey = "config:" + strings.ToLower(name)
		return
	}
	key := styles.ThemeKeyForProvider(providerID)
	if key == m.themeKey {
		return
	}
	m.themeKey = key
	m.applyTheme(styles.ThemeForProvider(providerID))
}

// previewTheme applies a theme by name without persisting it, so the theme
// picker can show what an entry actually looks like across the whole UI.
// The first preview snapshots the current styles so [revertThemePreview]
// can put them back.
func (m *UI) previewTheme(name string) {
	m.themePreview.begin(*m.com.Styles, m.themeKey)
	if !m.themePreview.set(name) {
		return
	}
	m.themeKey = "config:" + strings.ToLower(name)
	m.applyTheme(styles.ThemeFromConfig(name))
}

// revertThemePreview restores the theme that was active before the theme
// picker started previewing. It is a no-op when nothing was previewed.
func (m *UI) revertThemePreview() {
	restore, restoreKey, ok := m.themePreview.take()
	if !ok {
		return
	}
	m.themeKey = restoreKey
	m.applyTheme(restore)
}

// commitThemePreview keeps the previewed theme, dropping the snapshot so a
// later close doesn't revert it.
func (m *UI) commitThemePreview() {
	m.themePreview.clear()
}

// applyTheme replaces the active styles with the given theme, drops the
// shared markdown renderer cache, and refreshes every component that
// caches style data.
func (m *UI) applyTheme(s styles.Styles) {
	// The display is a property of the terminal, not of the theme: carry
	// it onto the new styles or a theme switch would put the nerd glyphs
	// back on an ASCII terminal.
	s.SetDisplay(m.com.Styles.Display)
	*m.com.Styles = s
	common.InvalidateMarkdownRendererCache()
	m.refreshStyles()
}

// refreshStyles pushes the current *m.com.Styles into every subcomponent
// that copies or pre-renders style-dependent values at construction time.
func (m *UI) refreshStyles() {
	t := m.com.Styles
	m.header.refresh()
	m.textarea.SetStyles(t.Editor.Textarea)
	m.taskSpinner.Style = t.Tool.NamePending
	m.status.help.Styles = t.Help
	m.chat.InvalidateRenderCaches()
}

// runSkill loads a skill's body by ID and sends it as an invocation
// with args, the text typed after its name. The content keeps its
// <loaded_skill> wrapper, which the transcript renders compactly. The
// name parameter is used as a fallback when the server does not return
// one.
func (m *UI) runSkill(skillID, name, args string) tea.Cmd {
	return func() tea.Msg {
		content, result, err := m.com.Workspace.ReadSkill(context.Background(), skillID)
		if err != nil {
			return util.NewErrorMsg(err)
		}
		skill, err := skills.ParseContent(content)
		if err != nil {
			return util.NewErrorMsg(fmt.Errorf("parse skill %q: %w", name, err))
		}
		skill.Name = cmp.Or(result.Name, skill.Name)
		skill.SkillFilePath = skillID
		if skill.Description == "" {
			skill.Description = result.Description
		}
		return sendMessageMsg{Content: skill.FormatInvocationWithArgs(args)}
	}
}

// sendReadyMessage sends a prompt to the current session for a caller
// that already checked the agent is ready. With no session open the
// prompt waits for the one startInNewSession creates.
func (m *UI) sendReadyMessage(content string, attachments ...message.Attachment) tea.Cmd {
	if !m.hasSession() {
		return m.startInNewSession(promptStart{content: content, attachments: attachments})
	}

	content = rewriteSubagentPrompt(content, m.activeSubagentNames)

	// Start the turn timer.
	common.StartTurn()

	var cmds []tea.Cmd
	ctx := context.Background()
	readsSessionID := m.session.ID
	reads := slices.Clone(m.sessionFileReads)
	cmds = append(cmds, func() tea.Msg {
		for _, path := range reads {
			if err := m.com.Workspace.FileTrackerRecordRead(ctx, readsSessionID, path); err != nil {
				return util.NewErrorMsg(err)
			}
			if err := m.com.Workspace.LSPStart(ctx, path); err != nil {
				return util.NewErrorMsg(err)
			}
		}
		return nil
	})

	// Capture session ID to avoid race with main goroutine updating m.session.
	sessionID := m.session.ID
	// Capture the pre-send state: a prompt submitted while the agent is
	// busy (or behind an existing queue) is enqueued server-side, so show
	// it in the transcript right away as a queued placeholder.
	willQueue := m.isAgentBusy() || len(m.promptQueueItems) > 0
	// Optimistically mark the agent busy: the prompt we are about to submit
	// either starts a run or is enqueued behind one. This keeps esc pressed
	// right after enter routing to the stop instead of reading a stale
	// idle value; the authoritative state arrives via agentRunSubmittedMsg.
	// Bump the busy/queue generations so any probe started before this
	// optimistic write is discarded rather than reverting us to idle.
	m.agentBusyCache.set(true)
	m.busyFetchGen++
	m.stopping = false
	m.invalidatePromptQueue()
	if willQueue {
		m.appendQueuedPrompt(content)
	}
	// A new turn supersedes any lingering retry notice, and the last
	// turn's error is stale once the user acts on it.
	m.clearRetryNotice()
	m.status.ClearError()
	stopDone := m.stopDone
	cmds = append(cmds, func() tea.Msg {
		awaitStop(stopDone)
		// AgentRun is fire-and-forget: it returns once the prompt has
		// been accepted (HTTP 202) or synchronously with a validation
		// or transport error. Run failures and cancellation surface
		// through SSE-derived events, not this return value.
		err := m.com.Workspace.AgentRun(context.Background(), sessionID, content, attachments...)
		if err != nil && !errors.Is(err, context.Canceled) {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("%v", err),
			}
		}
		return agentRunSubmittedMsg{}
	})
	return tea.Batch(cmds...)
}

// steerAgent delivers an editor prompt to the subagent whose session the
// transcript is showing. The workspace persists it to the child session
// and injects it into the agent's next step; the resulting message
// events arrive through the normal stream, so the viewed transcript
// picks the message up without extra plumbing. Errors when the agent is
// not running — a finished run cannot be steered.
func (m *UI) steerAgent(text string) tea.Cmd {
	childSessionID := m.agentView.shown
	return func() tea.Msg {
		if err := m.com.Workspace.SteerAgent(context.Background(), childSessionID, text); err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("Could not steer agent: %v", err),
			}
		}
		return nil
	}
}

// runShellCommand executes a shell command server-side without triggering
// the LLM. The result is displayed as a tool-style item in the chat.
func (m *UI) runShellCommand(command string) tea.Cmd {
	return m.runShellCommandInternal(command, false)
}

// runShellCommandInternal is the shared implementation for bang-mode shell
// execution. isFirstMessage indicates the command is the first user message
// in a newly created session, which triggers title generation.
func (m *UI) runShellCommandInternal(command string, isFirstMessage bool) tea.Cmd {
	if !m.hasSession() {
		return m.startInNewSession(bangStart{command: command})
	}

	var cmds []tea.Cmd

	sessionID := m.session.ID
	contentWidth := min(m.layout.main.Dx()-2, 120)

	// Append a pending shell item immediately so the user sees feedback.
	pendingItem := chat.NewPendingShellItem(m.com.Styles, m.chat.opts.Display, command)
	// Bang mode runs without the agent, so re-enable the animation clock
	// that a non-busy session reload may have frozen.
	m.chat.SetAnimationsAllowed(true)
	m.chat.AppendMessages(pendingItem)
	m.chat.ScrollToBottom()

	// Stream output via channel. The progress callback writes chunks
	// to streamCh; a reader cmd converts them to shellStreamMsg values.
	streamCh := make(chan string, 64)
	pendingID := pendingItem.ID()

	onProgress := func(chunk string) {
		select {
		case streamCh <- chunk:
		default:
			// Drop if UI can't keep up.
		}
	}

	// Reader cmd: drains streamCh into shellStreamMsg until closed.
	cmds = append(cmds, func() tea.Msg {
		chunk, ok := <-streamCh
		if !ok {
			return nil
		}
		return shellStreamMsg{PendingID: pendingID, Chunk: chunk, streamCh: streamCh}
	})

	ctx, cancel := context.WithCancel(context.Background())
	m.startBangRun(pendingID, sessionID, cancel)

	cmds = append(cmds, func() tea.Msg {
		resp, err := m.com.Workspace.AgentRunShellCommand(ctx, sessionID, command, contentWidth, onProgress, isFirstMessage)
		close(streamCh)
		if err != nil && !errors.Is(err, context.Canceled) {
			return shellResultMsg{PendingID: pendingID, SessionID: sessionID, Command: command, Err: err}
		}
		exitCode := resp.ExitCode
		if errors.Is(err, context.Canceled) {
			exitCode = 130 // conventional SIGINT exit code
		}
		return shellResultMsg{
			PendingID: pendingID,
			SessionID: sessionID,
			Command:   command,
			Output:    resp.Output,
			ExitCode:  exitCode,
		}
	})
	return tea.Batch(cmds...)
}

// quitStep is what the quit key does on its next press. The press and
// the hint read it from here, so the row can never advertise a quit the
// key would not perform.
type quitStep uint8

const (
	// quitArms: an empty, idle editor arms the double-press window.
	quitArms quitStep = iota
	// quitNow: the window is armed, so the press quits.
	quitNow
	// quitDiscardsDraft: the press empties the editor instead of quitting.
	quitDiscardsDraft
	// quitBlocked: work in flight would be dropped by quitting, so the
	// press is refused and names what to stop first.
	quitBlocked
)

// quitStep reports what the next press of the quit key does.
func (m *UI) quitStep() quitStep {
	switch {
	// The press spends itself on the draft, so it stays available while
	// a run is in flight: discarding the draft drops nothing queued.
	case m.textarea.Value() != "":
		return quitDiscardsDraft
	// A run or a queued prompt would be cut off or dropped by quitting.
	// Taking the gate here also closes an armed window, so a press made
	// while idle cannot quit once a run has started behind it.
	case m.canStop():
		return quitBlocked
	case m.quitArm.state:
		return quitNow
	}
	return quitArms
}

// quit handles the quit key press. Claude-style: with a drafted prompt
// the first press only discards the draft; with an empty input the first
// press arms a short window and hints the user, and a second press
// within the window quits without a confirmation dialog. Quitting is
// refused while a run or a queued prompt would go with it.
func (m *UI) quit() tea.Cmd {
	switch m.quitStep() {
	case quitNow:
		m.quitArm.clear()
		return tea.Quit
	case quitDiscardsDraft:
		return tea.Batch(
			util.ReportWarn("Draft discarded · press "+m.keyMap.Quit.Help().Key+" twice to quit"),
			m.clearEditorDraft(),
		)
	case quitBlocked:
		m.quitArm.clear()
		return util.ReportWarn("A run is in progress · press " + m.keyMap.Chat.Cancel.Help().Key +
			" twice to stop it, then quit")
	default:
		return tea.Batch(
			util.ReportWarn("Press "+m.keyMap.Quit.Help().Key+" again to quit"),
			m.armQuit(),
		)
	}
}

// quitHint returns the quit binding labelled with what its next press
// does: discarding a draft and stopping a run are not quit, so they do
// not read as one.
func (m *UI) quitHint() key.Binding {
	quit := m.keyMap.Quit
	switch m.quitStep() {
	case quitNow:
		quit.SetHelp(keys.HelpKeys(quit), "press again to quit")
	case quitDiscardsDraft:
		quit.SetHelp(keys.HelpKeys(quit), "discard draft")
	case quitBlocked:
		quit.SetHelp(keys.HelpKeys(quit), "stop the run first")
	default:
	}
	return quit
}

// openDialog opens a dialog by its ID.
// dialogOpeners maps each dialog an ActionOpenDialog can name to its
// opener. TestEveryOpenableDialogHasAnOpener holds the command catalog to
// it, so a palette entry cannot name a dialog nothing opens.
var dialogOpeners = map[dialog.ID]func(*UI) tea.Cmd{
	dialog.SessionsID:      (*UI).openSessionsDialog,
	dialog.ModelsID:        (*UI).openModelsDialog,
	dialog.CommandsID:      (*UI).openCommandsDialog,
	dialog.ReasoningID:     (*UI).openReasoningDialog,
	dialog.ProvidersID:     (*UI).openProvidersDialog,
	dialog.ThemesID:        (*UI).openThemesDialog,
	dialog.RewindID:        (*UI).openRewindDialog,
	dialog.NotificationsID: (*UI).openNotificationsDialog,
	dialog.MentionPickerID: (*UI).openMentionPicker,
	dialog.MCPServersID:    (*UI).openMCPServersDialog,
	dialog.LSPServersID:    (*UI).openLSPServersDialog,
}

// openDialog opens the dialog with id, or brings it to the front.
func (m *UI) openDialog(id dialog.ID) tea.Cmd {
	open, ok := dialogOpeners[id]
	if !ok {
		slog.Warn("No opener for dialog", "id", id)
		return nil
	}
	return open(m)
}

// openRewindDialog opens the rewind picker over the session's user
// turns. Rewinding mid-run would race the tools still writing, so a
// busy agent refuses entry.
func (m *UI) openRewindDialog() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.RewindID) {
		return nil
	}
	if m.session == nil {
		return nil
	}
	if m.isAgentBusy() {
		return util.ReportAgentBusy("rewinding")
	}
	rewind, load := dialog.NewRewind(m.com, m.session.ID)
	m.dialog.OpenDialog(rewind)
	return load
}

// openModelsDialog opens the models dialog.
func (m *UI) openModelsDialog() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.ModelsID) {
		return nil
	}

	modelsDialog, err := dialog.NewModels(m.com)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(modelsDialog)

	return nil
}

// openCommandsDialog opens the commands dialog.
func (m *UI) openCommandsDialog() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.CommandsID) {
		return nil
	}

	commands, err := dialog.NewCommands(m.com, m.commandCatalog())
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(commands)

	return commands.InitialCmd()
}

// openReasoningDialog opens the reasoning effort dialog.
func (m *UI) openReasoningDialog() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.ReasoningID) {
		return nil
	}

	reasoningDialog, err := dialog.NewReasoning(m.com)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(reasoningDialog)
	return nil
}

// openThemesDialog opens the color theme picker.
func (m *UI) openThemesDialog() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.ThemesID) {
		return nil
	}

	m.dialog.OpenDialog(dialog.NewThemes(m.com))
	return nil
}

// openNotificationsDialog opens the notification style picker dialog.
func (m *UI) openNotificationsDialog() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.NotificationsID) {
		return nil
	}

	notificationsDialog := dialog.NewNotifications(m.com)
	m.dialog.OpenDialog(notificationsDialog)
	return nil
}

// openSessionsDialog opens the sessions dialog. If the dialog is already open,
// it brings it to the front. Otherwise, it will list all the sessions and open
// the dialog.
func (m *UI) openSessionsDialog() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.SessionsID) {
		return nil
	}

	selectedSessionID := ""
	if m.session != nil {
		selectedSessionID = m.session.ID
	}

	sessions, load := dialog.NewSessions(m.com, selectedSessionID)
	m.dialog.OpenDialog(sessions)
	return load
}

// openMentionPicker opens the @-mention picker: the shared dialog
// surface over the completions sources (files, MCP resources,
// subagents). Replaces the cursor-anchored completions popup; picking
// inserts through the same insert*Completion paths as before.
func (m *UI) openMentionPicker() tea.Cmd {
	if m.dialog.FocusIfOpen(dialog.MentionPickerID) {
		return nil
	}

	depth, limit := m.com.Config().Options.TUI.CompletionLimits()
	picker, cmd := dialog.NewMentionPicker(m.com, m.activeSubagentItems, depth, limit)
	m.dialog.OpenDialog(picker)
	return cmd
}

// openBatchFormDialog activates a tabbed multi-question form in
// the editor area. Single questions render without tabs or confirm.
// Returns the command focusing the editor produces.
func (m *UI) openBatchFormDialog(batch question.Request) tea.Cmd {
	// Close any existing question form first to prevent stacking.
	if qf, ok := m.activeInline.(*dialog.QuestionForm); ok && qf != nil {
		m.activeInline = nil
	}

	m.activeInline = dialog.NewQuestionForm(m.com.Styles, batch)
	cmd := m.focusEditor()
	m.updateLayoutAndSize()
	return cmd
}

// closeInlineEditor closes the inline editor the user finished with and
// hands the editor back. A question form's outcome is delivered to the
// workspace off the Update goroutine: answering or cancelling is a round
// trip to the server in client/server mode.
func (m *UI) closeInlineEditor() tea.Cmd {
	var resolve tea.Cmd
	if qf, ok := m.activeInline.(*dialog.QuestionForm); ok {
		if outcome, ok := qf.Outcome(); ok {
			resolve = resolveQuestion(m.com.Workspace, outcome)
		}
	}
	m.activeInline = nil
	cmd := m.focusEditor()
	m.updateLayoutAndSize()
	return tea.Batch(cmd, resolve)
}

func resolveQuestion(ws workspace.Workspace, outcome dialog.QuestionOutcome) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := common.WorkspaceCallContext()
		defer cancel()
		if outcome.Cancelled {
			ws.QuestionCancel(ctx)
			return nil
		}
		ws.QuestionAnswer(ctx, outcome.Responses)
		return nil
	}
}

// handleQuestionNotification dismisses an open question form when
// any client resolved the pending batch. Only one question can be
// pending at a time, so any notification means the current form
// is stale regardless of BatchID. Returns the command that restarts
// the editor caret's blink cycle.
func (m *UI) handleQuestionNotification(_ question.Notification) tea.Cmd {
	if _, ok := m.activeInline.(*dialog.QuestionForm); ok {
		m.activeInline = nil
		cmd := m.focusEditor()
		m.updateLayoutAndSize()
		return cmd
	}
	return nil
}

// editorContentWidth returns the content width available to the
// editor area for the current state. It depends only on terminal
// width and layout (not on editor height), so it can be computed
// before the editor's height is known. This is the single source
// of truth for the inline editor width used by both layout sizing
// and Height() queries.
func (m *UI) editorContentWidth() int {
	return m.width - 2 // appRect horizontal margins
}

// shouldCollapseQuestion reports whether a question form should render
// in its collapsed one-line view. This is true only when the form is
// unfocused and would consume more than half the terminal height.
func (m *UI) shouldCollapseQuestion(qf *dialog.QuestionForm) bool {
	return m.focus != uiFocusEditor && m.height > 0 && qf.Height(m.editorContentWidth()) > m.height*2/5
}

// handleAgentNotification translates domain agent events into desktop
// notifications using the UI notification backend.
// clearRetryNotice drops a lingering provider-retry status note, if
// any. Callers are progress points (message traffic, new turn,
// session switch) proving the backoff is over.
func (m *UI) clearRetryNotice() {
	if !m.retryNotice {
		return
	}
	m.retryNotice = false
	m.retryNoticeSession = ""
	m.status.ClearInfoMsg()
}

// clearRetryNoticeFor drops the retry notice when it belongs to sessionID:
// that run made progress or ended, so its backoff is over. Other sessions'
// traffic says nothing about it.
func (m *UI) clearRetryNoticeFor(sessionID string) {
	if m.retryNoticeSession == sessionID {
		m.clearRetryNotice()
	}
}

func (m *UI) handleAgentNotification(n notify.Notification) tea.Cmd {
	var cmds []tea.Cmd
	switch n.Type {
	case notify.TypeAgentFinished:
		common.StopTurn()
		m.status.ClearError()
		cmds = append(cmds, m.sendNotification(notification.Notification{
			Title:   "Agent is waiting...",
			Message: fmt.Sprintf("Agent's turn completed in \"%s\"", n.SessionTitle),
		}))
	case notify.TypeAgentError:
		// Terminal edge like TypeAgentFinished; fall through to the
		// busy/queue refresh below. The toast is the single
		// user-visible signal for a failed turn (retries, if any,
		// were status-bar only), so an away user learns the run
		// actually failed instead of finding a silent error later.
		cmds = append(cmds, m.sendNotification(notification.Notification{
			Title:   "Agent run failed",
			Message: n.Message,
			Urgency: notification.UrgencyCritical,
		}))
	case notify.TypeAgentRetrying:
		// Transient edge, not terminal: the run is still in flight
		// through its backoff. Pin a persistent status-bar note and
		// never touch the busy or queue caches, or ESC would observe
		// a phantom idle turn. Deliberately no toast here: retries
		// are routine and would spam the desktop; the single toast
		// fires on terminal failure (TypeAgentError) instead.
		m.retryNotice = true
		m.retryNoticeSession = n.SessionID
		m.status.SetInfoMsg(util.InfoMsg{
			Type: util.InfoTypeWarn,
			Msg:  "Retrying provider request: " + n.Message,
		})
		return nil
	case notify.TypeReAuthenticate:
		return m.handleReAuthenticate(n.ProviderID)
	case notify.TypeAWSSSOAuth:
		return m.handleAWSSSOAuth(n.AWSSOCommand, n.AWSSOURL)
	case notify.TypeAWSSSOAuthResult:
		return m.handleAWSSSOAuthResult(n.Message)
	case notify.TypePeerSessionStarted:
		return util.CmdHandler(continueSessionMsg{sessionID: n.SessionID})
	default:
		return nil
	}
	// TypeAgentFinished / TypeAgentError are the busy→idle edge: the agent
	// clears its active request before publishing precisely so observers
	// can re-probe. Drop the memoized busy state and re-fetch it and the
	// prompt queue off-thread.
	m.clearRetryNoticeFor(n.SessionID)
	m.invalidateBusyCaches()
	m.invalidatePromptQueue()
	if cmd := m.dispatchBusyRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

// handleAWSSSOAuth opens the AWS SSO progress dialog (or updates the SSO URL
// on an already-open one). The refresh command runs in the coordinator; this
// dialog is a display surface driven by agent notifications.
func (m *UI) handleAWSSSOAuth(command, url string) tea.Cmd {
	// Update the URL on an already-open dialog.
	if existing := m.dialog.Dialog(dialog.AWSSSOID); existing != nil {
		if awsDlg, ok := existing.(*dialog.AWSSSO); ok && url != "" {
			awsDlg.SetURL(url)
		}
		m.dialog.BringToFront(dialog.AWSSSOID)
		return nil
	}
	if command == "" {
		return nil
	}
	dlg, cmd := dialog.NewAWSSSO(m.com, command)
	if url != "" {
		dlg.SetURL(url)
	}
	m.dialog.OpenDialogWithGrace(dlg)
	return cmd
}

// handleAWSSSOAuthResult finishes the AWS SSO dialog once the refresh command
// exits: it closes on success or shows the error so the user can dismiss it.
func (m *UI) handleAWSSSOAuthResult(errMsg string) tea.Cmd {
	existing := m.dialog.Dialog(dialog.AWSSSOID)
	if existing == nil {
		return nil
	}
	awsDlg, ok := existing.(*dialog.AWSSSO)
	if !ok {
		return nil
	}
	if errMsg == "" {
		// Success: the turn retries transparently, so no need to linger.
		m.dialog.CloseDialog(dialog.AWSSSOID)
		return nil
	}
	awsDlg.Finish(errMsg)
	return nil
}

// newSession clears the current session state and prepares for a new session.
// The actual session creation happens when the user sends their first message.
// Returns a command to reload prompt history.
// resetSessionScope drops everything the UI holds about the session it
// is leaving: a switch to another session and a fresh one both start from
// here, so a field added to one path cannot be forgotten on the other.
// Leaving any of it set would keep rendering the previous session's parent
// breadcrumb, "Active subagents" panel, queue or retry notice.
func (m *UI) resetSessionScope() {
	m.clearRetryNotice()
	m.knownChildSessionIDs = nil
	m.runningSubagents = nil
	m.resetTasks()
	m.parentTitle = ""
	m.subagentColor = ""
	m.pendingModelAction = nil
	m.promptQueueItems = nil
	m.promptQueueConfirmed = 0
	m.stopping = false
	m.agentBusyCache = ttlCache{}
	m.invalidateBusyCaches()
	m.invalidatePromptQueue()
}

// maxSessionDrafts bounds how many sessions' drafts the UI keeps, for
// the same reason maxChatViewStates bounds the transcripts' view
// states: one kept for every session ever opened grows without limit
// over a long-lived process. A session evicted past that reopens on an
// empty editor, the way a fresh one does.
const maxSessionDrafts = 16

// editorDraft is a prompt as the editor holds it: the text with the
// inline references it carries, the mode it was written in, and the
// attachments those references point at. Saving it per session and
// restoring one a rejected send gave up both need the whole thing, so a
// restored draft is exactly the prompt that was written.
type editorDraft struct {
	text   string
	shell  bool
	inline map[string]inlineEntry
}

// sessionDraftEntry is one remembered session's draft.
type sessionDraftEntry struct {
	sessionID string
	draft     editorDraft
}

// sessionDrafts remembers the drafts of the sessions the user left,
// least recently left first. The session on screen is not in it: its
// draft is stashed when it is left and taken back when it is opened
// again.
type sessionDrafts struct {
	entries []sessionDraftEntry
}

// put remembers a left session's draft as the most recently left,
// evicting the least recently left beyond maxSessionDrafts.
func (s *sessionDrafts) put(sessionID string, d editorDraft) {
	s.forget(sessionID)
	s.entries = append(s.entries, sessionDraftEntry{sessionID: sessionID, draft: d})
	if over := len(s.entries) - maxSessionDrafts; over > 0 {
		s.entries = slices.Delete(s.entries, 0, over)
	}
}

// take removes and returns a session's remembered draft, the zero draft
// (an empty editor) when there is none.
func (s *sessionDrafts) take(sessionID string) editorDraft {
	i := s.index(sessionID)
	if i < 0 {
		return editorDraft{}
	}
	d := s.entries[i].draft
	s.entries = slices.Delete(s.entries, i, i+1)
	return d
}

func (s *sessionDrafts) forget(sessionID string) {
	if i := s.index(sessionID); i >= 0 {
		s.entries = slices.Delete(s.entries, i, i+1)
	}
}

func (s *sessionDrafts) index(sessionID string) int {
	return slices.IndexFunc(s.entries, func(e sessionDraftEntry) bool { return e.sessionID == sessionID })
}

// captureDraft records the editor as it stands.
func (m *UI) captureDraft() editorDraft {
	return editorDraft{text: m.textarea.Value(), shell: m.bangMode, inline: maps.Clone(m.inlineAttachments)}
}

// saveDraft stashes the editor's draft under the session it belongs to,
// so a switch away does not carry it into another session.
func (m *UI) saveDraft() {
	m.drafts.put(m.currentSessionID(), m.captureDraft())
}

// applyDraft makes a remembered draft the editor's, attachments and
// mode included. The zero draft empties the editor: a session that has
// no draft of its own opens on a pristine prompt, not on the one left
// behind in another session.
func (m *UI) applyDraft(d editorDraft) tea.Cmd {
	prevHeight := m.textarea.Height()
	m.textarea.Reset()
	m.textarea.InsertString(d.text)
	m.textarea.MoveToEnd()
	m.inlineAttachments = maps.Clone(d.inline)
	heightCmd := m.handleTextareaHeightChange(prevHeight)
	m.setShellMode(d.shell)
	m.historyReset()
	return heightCmd
}

// restoreDraft puts a prompt a send gave up back in front of the user,
// on top of whatever has been typed since, with the attachments its
// references point at. One written for a session the user has left
// waits in that session's slot instead of landing in another session's
// editor, and returns when they go back to it.
func (m *UI) restoreDraft(d editorDraft, forSession string) tea.Cmd {
	if d.text == "" {
		return nil
	}
	if forSession != m.currentSessionID() {
		m.drafts.put(forSession, d)
		return nil
	}
	if m.inlineAttachments == nil {
		m.inlineAttachments = make(map[string]inlineEntry, len(d.inline))
	}
	maps.Copy(m.inlineAttachments, d.inline)
	empty := m.textarea.Value() == ""
	cmd := m.restorePrompts([]string{d.text})
	if empty {
		// The restored prompt was a shell command, and nothing else is
		// in the editor to disagree about the mode.
		m.setShellMode(d.shell)
	}
	return cmd
}

func (m *UI) newSession() tea.Cmd {
	if !m.hasSession() {
		return nil
	}

	m.resetSessionScope()
	// The draft belongs to the session being left, not to the fresh one.
	m.saveDraft()
	m.session = nil
	m.sessionLoadRequested = ""
	m.sessionFiles = nil
	// Reads recorded for the next prompt belong to the session being
	// left. A load keeps them: it also reloads the same session (on
	// reconnect, or right after the first prompt created it).
	m.sessionFileReads = nil
	m.setState(uiLanding, uiFocusEditor)
	cmd := m.focusEditor()
	m.chat.ClearMessages()
	m.landingRecent.Set(nil)
	// A new session has no queue to fetch.
	m.promptQueueCheckedAt = time.Now()
	m.historyReset()
	agenttools.ResetCache()
	return tea.Batch(
		func() tea.Msg {
			return util.ErrorMsgOrNil(m.com.Workspace.LSPStopAll(context.Background()))
		},
		m.loadPromptHistory(),
		m.loadRecentSessions(),
		m.reportCurrentSession(""),
		cmd,
		// The landing editor is its own slot: going back to a session
		// restores that session's draft, and coming here brings back
		// whatever was typed before a session existed.
		m.applyDraft(m.drafts.take("")),
	)
}

// saveSummaryToFile writes the session's latest summary message to a
// markdown file inside the data directory so it can be reused later,
// e.g. as the initial context of a new session, and copies it to the
// clipboard.
func (m *UI) saveSummaryToFile(sessionID string) tea.Cmd {
	return func() tea.Msg {
		sess, err := m.com.Workspace.GetSession(context.Background(), sessionID)
		if err != nil {
			return util.ReportError(err)()
		}
		msgs, err := m.com.Workspace.ListMessages(context.Background(), sessionID)
		if err != nil {
			return util.ReportError(err)()
		}
		path, content, err := saveSummaryExport(m.com.Config().Options.DataDirectory, sess, msgs)
		if err != nil {
			return util.ReportError(err)()
		}
		return reportExportCopied("Summary saved to", path, content)
	}
}

// reportExportCopied copies an export's text to the clipboard and reports
// where the file landed. The file is the export and the clipboard copy comes
// on top of it, so a clipboard that accepts the write and then does not hold
// the text still leaves the path on screen.
func reportExportCopied(label, path, content string) tea.Msg {
	return tea.Sequence(
		tea.SetClipboard(content),
		func() tea.Msg {
			msg := label + " " + path
			if err := clipboard.WriteText(content); errors.Is(err, clipboard.ErrWriteFailed) {
				msg += " (clipboard copy failed)"
			} else {
				msg += " and copied to clipboard"
			}
			return util.CmdHandler(util.InfoMsg{
				Type: util.InfoTypeSuccess,
				Msg:  msg,
			})()
		},
	)()
}

// exportConversationToFile writes the full transcript of the given session
// to a markdown file inside the data directory and copies the same markdown
// to the clipboard.
func (m *UI) exportConversationToFile(sessionID string) tea.Cmd {
	return func() tea.Msg {
		sess, err := m.com.Workspace.GetSession(context.Background(), sessionID)
		if err != nil {
			return util.ReportError(err)()
		}
		msgs, err := m.com.Workspace.ListMessages(context.Background(), sessionID)
		if err != nil {
			return util.ReportError(err)()
		}
		path, content, err := saveConversationExport(m.com.Config().Options.DataDirectory, sess, msgs)
		if err != nil {
			return util.ReportError(err)()
		}
		return reportExportCopied("Conversation exported to", path, content)
	}
}

// checkBangModeAfterPaste engages bang mode when pasted text starts with
// optional whitespace followed by a shell prefix. It strips the prefix
// and adjusts the cursor, mirroring the keypress bang-mode entry logic.
func (m *UI) checkBangModeAfterPaste() {
	if m.bangMode {
		return
	}
	val := m.textarea.Value()
	trimmed := strings.TrimLeftFunc(val, unicode.IsSpace)
	stripped, ok := m.cutShellPrefix(trimmed)
	if !ok {
		return
	}
	m.bangMode = true
	m.bangWasEmpty = true
	m.stripShellPrefixAtCursor(val, stripped)
	m.setEditorPrompt()
}

// stripShellPrefixAtCursor replaces the editor's text with stripped and
// moves the cursor back over the prefix that went away, so it stays next
// to the command text. A column is a rune index, so the removed prefix is
// counted in runes: its byte length would overshoot on a non-ASCII
// prefix or on multi-byte text ahead of the cursor.
func (m *UI) stripShellPrefixAtCursor(before, stripped string) {
	removed := utf8.RuneCountInString(before) - utf8.RuneCountInString(stripped)
	col := m.textarea.Column()
	m.textarea.SetValue(stripped)
	m.textarea.SetCursorColumn(max(0, col-removed))
}

// handlePasteMsg handles a paste message.
func (m *UI) handlePasteMsg(msg tea.PasteMsg) tea.Cmd {
	// Normalize \r\n before the textarea sanitizer sees it.
	msg.Content = strings.ReplaceAll(msg.Content, "\r\n", "\n")

	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	if m.focus != uiFocusEditor {
		return nil
	}

	if hasPasteExceededThreshold(msg) {
		return func() tea.Msg {
			content := []byte(msg.Content)
			if warning, tooLarge := attachmentTooLarge("Paste", int64(len(content))); tooLarge {
				return util.ReportWarn(warning)
			}
			name := fmt.Sprintf("paste_%d.txt", m.pasteIdx())
			mimeBufferSize := min(512, len(content))
			mimeType := http.DetectContentType(content[:mimeBufferSize])
			return inlineAttachmentMsg{
				attachment: message.Attachment{
					FileName: name,
					FilePath: name,
					MimeType: mimeType,
					Content:  content,
				},
				lines: strings.Count(msg.Content, "\n") + 1,
			}
		}
	}

	// Attempt to parse pasted content as file paths. If possible to parse,
	// all files exist and are valid, add as attachments.
	// Otherwise, paste as text.
	paths := fsext.ParsePastedFiles(msg.Content)
	allExistsAndValid := func() bool {
		if len(paths) == 0 {
			return false
		}
		for _, path := range paths {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				return false
			}
			if !common.IsImagePath(path) {
				return false
			}
		}
		return true
	}
	if !allExistsAndValid() {
		prevHeight := m.textarea.Height()
		cmd := m.updateTextareaWithPrevHeight(msg, prevHeight)
		m.checkBangModeAfterPaste()
		return cmd
	}
	if !m.currentModelSupportsImages() {
		return util.ReportWarn("The current model does not support image attachments")
	}

	var cmds []tea.Cmd
	for _, path := range paths {
		cmds = append(cmds, m.handleFilePathPaste(path))
	}
	return tea.Batch(cmds...)
}

func hasPasteExceededThreshold(msg tea.PasteMsg) bool {
	var (
		lineCount = 0
		colCount  = 0
	)
	for line := range strings.SplitSeq(msg.Content, "\n") {
		lineCount++
		// The threshold is in display columns, which a byte or rune
		// count would overshoot on wide characters.
		colCount = max(colCount, ansi.StringWidth(line))

		if lineCount > message.PasteLinesThreshold || colCount > message.PasteColsThreshold {
			return true
		}
	}
	return false
}

// handleFilePathPaste handles a pasted file path.
func (m *UI) handleFilePathPaste(path string) tea.Cmd {
	return func() tea.Msg {
		fileInfo, err := os.Stat(path)
		if err != nil {
			return util.ReportError(err)
		}
		if fileInfo.IsDir() {
			return util.ReportWarn("Cannot attach a directory")
		}
		if warning, tooLarge := attachmentTooLarge(filepath.Base(path), fileInfo.Size()); tooLarge {
			return util.ReportWarn(warning)
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return util.ReportError(err)
		}

		mimeBufferSize := min(512, len(content))
		mimeType := http.DetectContentType(content[:mimeBufferSize])
		fileName := filepath.Base(path)
		return inlineAttachmentMsg{
			attachment: message.Attachment{
				FilePath: path,
				FileName: fileName,
				MimeType: mimeType,
				Content:  content,
			},
		}
	}
}

// pasteTextFromClipboard reads text from the system clipboard and returns a
// tea.PasteMsg so it flows through the same paste logic as bracketed paste.
func (m *UI) pasteTextFromClipboard() tea.Msg {
	textData, err := clipboard.Read(clipboard.FormatText)
	if err != nil || len(textData) == 0 {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "Clipboard is empty or does not contain text",
		}
	}
	return tea.PasteMsg{Content: string(textData)}
}

// pasteImageFromClipboard reads image data from the system clipboard and
// creates an attachment. If no image data is found, it falls back to
// interpreting clipboard text as a file path.
func (m *UI) pasteImageFromClipboard() tea.Msg {
	if !m.currentModelSupportsImages() {
		return util.NewWarnMsg("The current model does not support image attachments")
	}
	imageData, err := clipboard.Read(clipboard.FormatImage)
	if warning, tooLarge := attachmentTooLarge("Pasted image", int64(len(imageData))); tooLarge {
		return util.InfoMsg{Type: util.InfoTypeError, Msg: warning}
	}
	name := fmt.Sprintf("paste_%d.png", m.pasteIdx())
	if err == nil {
		return inlineAttachmentMsg{
			attachment: message.Attachment{
				FilePath: name,
				FileName: name,
				MimeType: mimeOf(imageData),
				Content:  imageData,
			},
		}
	}

	textData, textErr := clipboard.Read(clipboard.FormatText)
	if textErr != nil || len(textData) == 0 {
		return nil // Clipboard is empty or does not contain an image
	}

	path := strings.TrimSpace(string(textData))
	path = strings.ReplaceAll(path, "\\ ", " ")
	if _, statErr := os.Stat(path); statErr != nil {
		return nil // Clipboard does not contain an image or valid file path
	}

	if !common.IsImagePath(path) {
		return util.NewInfoMsg("File type is not a supported image format")
	}

	fileInfo, statErr := os.Stat(path)
	if statErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", statErr),
		}
	}
	if warning, tooLarge := attachmentTooLarge(filepath.Base(path), fileInfo.Size()); tooLarge {
		return util.InfoMsg{Type: util.InfoTypeError, Msg: warning}
	}

	content, readErr := os.ReadFile(path)
	if readErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", readErr),
		}
	}

	return inlineAttachmentMsg{
		attachment: message.Attachment{
			FilePath: path,
			FileName: filepath.Base(path),
			MimeType: mimeOf(content),
			Content:  content,
		},
	}
}

var pasteRE = regexp.MustCompile(`paste_(\d+)`)

// pasteFromClipboard pastes whatever the clipboard holds, just like
// text paste: an image becomes an inline [Image #N] token, clipboard
// text naming an image file attaches that file, and anything else
// re-enters the text paste pipeline (which itself turns big pastes
// into inline tokens).
func (m *UI) pasteFromClipboard() tea.Msg {
	if m.currentModelSupportsImages() {
		if msg := m.pasteImageFromClipboard(); msg != nil {
			return msg
		}
	}
	return m.pasteTextFromClipboard()
}

func (m *UI) pasteIdx() int {
	result := 0
	note := func(fileName string) {
		found := pasteRE.FindStringSubmatch(fileName)
		if len(found) == 0 {
			return
		}
		if idx, err := strconv.Atoi(found[1]); err == nil {
			result = max(result, idx)
		}
	}
	// Pastes live inline in the editor; scan the token store so
	// numbering never collides.
	for _, at := range m.inlineAttachments {
		note(at.attachment.FileName)
	}
	return result + 1
}

func (m *UI) runMCPPrompt(name, clientID, promptID string, arguments map[string]string) tea.Cmd {
	return func() tea.Msg {
		prompt, err := m.com.Workspace.GetMCPPrompt(clientID, promptID, arguments)
		if err != nil {
			// TODO: make this better
			return util.ReportError(err)()
		}

		if prompt == "" {
			return nil
		}
		return sendMessageMsg{
			Name:    name,
			Content: prompt,
		}
	}
}

func (m *UI) handleStateChanged() tea.Cmd {
	return m.updateAgentModelCmd(func() tea.Msg {
		if err := m.com.Workspace.UpdateAgentModel(context.Background()); err != nil {
			return util.NewErrorMsg(err)
		}
		return mcpStatesMsg(m.com.Workspace)
	})
}

func handleMCPPromptsEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		return util.ErrorMsgOrNil(ws.MCPRefreshPrompts(context.Background(), name))
	}
}

func handleMCPToolsEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		return util.ErrorMsgOrNil(ws.RefreshMCPTools(context.Background(), name))
	}
}

func handleMCPResourcesEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		return util.ErrorMsgOrNil(ws.MCPRefreshResources(context.Background(), name))
	}
}

// copyLastMessage copies the newest assistant answer without switching
// focus to the transcript first.
func (m *UI) copyLastMessage() tea.Cmd {
	for i := m.chat.Len() - 1; i >= 0; i-- {
		copyable, ok := m.chat.list.ItemAt(i).(interface{ CopyText() (string, bool) })
		if !ok {
			continue
		}
		if text, ok := copyable.CopyText(); ok {
			return common.CopyToClipboard(text, "Response copied to clipboard")
		}
	}
	return util.CmdHandler(util.InfoMsg{Type: util.InfoTypeWarn, Msg: "No response to copy yet"})
}

func (m *UI) copyChatHighlight() tea.Cmd {
	text := m.chat.HighlightContent()
	return common.CopyToClipboardWithCallback(
		text,
		"Selected text copied to clipboard",
		func() tea.Msg { return clearChatMouseMsg{} },
	)
}

// runExtensionCommand expands a Lua extension's command into a prompt
// and sends it. The handler runs in the extension's VM, so it is done in
// a command rather than inline in Update.
func (m *UI) runExtensionCommand(name, commandID string, args map[string]string) tea.Cmd {
	return func() tea.Msg {
		prompt, err := m.com.Workspace.RunExtensionCommand(context.Background(), commandID, args)
		if err != nil {
			slog.Error("Failed to run extension command", "command", commandID, "error", err)
			return util.ReportError(err)()
		}
		if strings.TrimSpace(prompt) == "" {
			return nil
		}
		return extensionCommandExpandedMsg{Name: name, Prompt: prompt}
	}
}

// extensionCommandExpandedMsg carries the prompt an extension command
// produced back to the UI loop, which sends it as the user's message.
type extensionCommandExpandedMsg struct {
	Name   string
	Prompt string
}

func clampToRect(p image.Point, r image.Rectangle) image.Point {
	return image.Pt(min(max(p.X, r.Min.X), r.Max.X-1), min(max(p.Y, r.Min.Y), r.Max.Y-1))
}
