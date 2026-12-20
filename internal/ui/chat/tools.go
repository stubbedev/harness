package chat

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/agent"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/hooks"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/stringext"
	"github.com/stubbedev/harness/internal/toolname"
	"github.com/stubbedev/harness/internal/ui/anim"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// responseContextHeight limits the number of lines displayed in tool output.
const responseContextHeight = 10

// ToolStatus represents the current state of a tool call.
type ToolStatus int

const (
	ToolStatusRunning ToolStatus = iota
	ToolStatusSuccess
	ToolStatusError
	ToolStatusCanceled
)

// ToolMessageItem represents a tool call message in the chat UI.
type ToolMessageItem interface {
	MessageItem
	Expandable

	// BodyRender renders the call's full view at exactly the given
	// body width, with no left chrome of its own; callers derive the
	// width from ToolBodyWidth for the call's nesting level.
	BodyRender(bodyWidth int) string

	ToolCall() message.ToolCall
	SetToolCall(tc message.ToolCall)
	SetResult(res *message.ToolResult)
	Result() *message.ToolResult
	MessageID() string
	SetMessageID(id string)
	// EffectiveStatus is the call's status as every view shows it: the
	// result decides once there is one, otherwise it is canceled or
	// still running.
	EffectiveStatus() ToolStatus
	// StartedAt is when the call began rendering live. It is the zero
	// time for history-restored items whose start is unknown.
	StartedAt() time.Time
	// Elapsed is how long the call ran (or has been running). Zero when
	// the start time is unknown, as for a transcript rebuilt from
	// history.
	Elapsed() time.Duration
	// WorkingDir is the workspace root the call's paths are displayed
	// relative to. Empty means only home-shortening applies.
	WorkingDir() string
	// DiffMode is how the call's file diffs render (options.tui.diff_mode).
	DiffMode() config.DiffMode
	// DisplayName is the call's label as every view shows it: the full
	// render's header, a collapsed one-liner and the clipboard heading.
	DisplayName() string
}

// Compactable is an interface for tool items that can render in a compacted mode.
// When compact mode is enabled, tools render as a compact single-line header.
type Compactable interface {
	SetCompact(compact bool)
	IsCompact() bool
}

// SetCompact applies the transcript's compact mode (options.tui.compact_mode)
// to every item in msgs that can render one. Groups forward it to their
// children, so one call installs the mode on a whole run; both install
// paths (model.Chat.SetMessages and model.Chat.AppendMessages) go through
// it, so no call site can forget it and leave a row in the other layout.
func SetCompact(msgs []MessageItem, compact bool) {
	for _, msg := range msgs {
		if c, ok := msg.(Compactable); ok {
			c.SetCompact(compact)
		}
	}
}

// LiveDiagnosticsSetter is implemented by tool items whose view depends on
// the language servers' current state. The UI model pushes the freshest
// per-file counts whenever an LSP event or the TTL backstop refreshes its
// memoized state, and the item invalidates its cached render, so a report
// shown in the transcript never claims a problem still stands after the
// servers have said it is gone.
type LiveDiagnosticsSetter interface {
	SetLiveDiagnostics(live map[string]lsp.DiagnosticCounts)
}

// ItemEnv carries the live bindings message items need to render
// session state that lives outside the message history. A nil env (or
// nil field) is valid: history rebuilds render static fallbacks.
type ItemEnv struct {
	// WaitingAgents reports how many subagents are still running in the
	// session an agent-wait call belongs to. It is read at render time,
	// so the count tracks agents finishing while the call is pending.
	WaitingAgents func() int
	// WorkingDir is the workspace root tool paths are displayed
	// relative to, so a transcript row shows `internal/foo.go` rather
	// than the absolute path it was called with. Empty for a transcript
	// without a workspace, which falls back to home-shortening.
	WorkingDir string
	// Display is the glyph, animation and colour vocabulary the item
	// draws with, resolved once from options.tui (see [styles.DisplayFor]).
	// The zero value is the default display.
	Display styles.Display
	// DiffMode is how file diffs render (options.tui.diff_mode).
	DiffMode config.DiffMode
}

// ToolRenderOpts contains the data needed to render a tool call.
type ToolRenderOpts struct {
	ToolCall message.ToolCall
	// Name is the call's label, [ToolMessageItem.DisplayName] resolved
	// at render time. Renderers take their header name from it, never
	// from the call directly, so every surface shows the same label.
	Name            string
	Result          *message.ToolResult
	ExpandedContent bool
	Compact         bool
	Status          ToolStatus
	// StartedAt is when the tool call started rendering live. Zero for
	// items restored from history, where the real start time is unknown,
	// so no elapsed time is shown for them.
	StartedAt time.Time
	// Elapsed is how long the tool call has been (or was) running.
	// Zero when the start time is unknown (restored items).
	Elapsed time.Duration
	// OmitWaitingLine leaves the running state's "Waiting for tool
	// response..." line out of the rendered output.
	// baseToolMessageItem sets it while a call is spinning and appends
	// the line itself per animation tick (see bodySuffix), so the body
	// is rendered once per content change instead of once per frame.
	OmitWaitingLine bool
	// WorkingDir is the workspace root [ToolRenderOpts.ShortPath]
	// resolves paths against. Empty applies home-shortening only.
	WorkingDir string
	// DiffMode is how the call's file diffs render (options.tui.diff_mode).
	DiffMode config.DiffMode
	// Display is the glyph, animation and colour vocabulary the call draws
	// with, for renderers that build items of their own (see [ItemEnv]).
	Display styles.Display
	// Image is the result's image, nil when it carries none the terminal
	// could draw; Images draws it.
	Image  *common.InlineImage
	Images *common.ImageStore
}

// ShortPath renders a path from the call's input or result for display,
// relative to the workspace where possible. Renderers must use it
// instead of shortening paths themselves, so every tool labels the same
// file the same way.
func (o *ToolRenderOpts) ShortPath(p string) string {
	return common.ShortPath(o.WorkingDir, p)
}

// IsPending returns true if the tool call is still pending (not finished and
// not canceled).
func (o *ToolRenderOpts) IsPending() bool {
	return !o.ToolCall.Finished && !o.IsCanceled()
}

// IsCanceled returns true if the tool status is canceled.
func (o *ToolRenderOpts) IsCanceled() bool {
	return o.Status == ToolStatusCanceled
}

// ToolOutcome is what a settled call produced, as quantities rather than
// prose. A renderer fills the fields it knows and the header renders them
// in one fixed order, so every tool reports its result the same way.
type ToolOutcome struct {
	// ExitCode is a shell call's exit status; only a non-zero one is
	// shown, because it is the only one worth reporting.
	ExitCode *int
	// HTTPStatus is a fetch's response status.
	HTTPStatus int
	// Bytes and Lines describe a response body, a file or a match set.
	Bytes int64
	Lines int
	// Results counts matches, references or diagnostics.
	Results int
	// Files counts files touched.
	Files int
	// Duration is how long the call took; zero when unknown.
	Duration time.Duration
}

// params renders the outcome as the header's parenthesised suffix.
func (o ToolOutcome) params() []string {
	var params []string
	add := func(v string) { params = append(params, "", v) }
	if o.ExitCode != nil && *o.ExitCode != 0 {
		add(fmt.Sprintf("exit %d", *o.ExitCode))
	}
	if o.HTTPStatus > 0 {
		add(strconv.Itoa(o.HTTPStatus))
	}
	if o.Bytes > 0 {
		add(common.FormatBytes(o.Bytes))
	}
	if o.Lines > 0 {
		add(common.Plural(o.Lines, "line"))
	}
	if o.Results > 0 {
		add(common.Plural(o.Results, "result"))
	}
	if o.Files > 0 {
		add(common.Plural(o.Files, "file"))
	}
	if badge := ToolDurationBadge(o.Duration); badge != "" {
		add(badge)
	}
	return params
}

// HasResult returns true if the result is not nil.
func (o *ToolRenderOpts) HasResult() bool {
	return o.Result != nil
}

// HasEmptyResult returns true if the result is nil or carries neither
// content nor an image to draw.
func (o *ToolRenderOpts) HasEmptyResult() bool {
	return o.Result == nil || (o.Result.Content == "" && o.Image == nil)
}

// ToolRenderer represents an interface for rendering tool calls.
type ToolRenderer interface {
	RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string
}

// baseToolMessageItem represents a tool call message that can be displayed in the UI.
type baseToolMessageItem struct {
	*list.Versioned
	*highlightableMessageItem
	*cachedMessageItem
	*focusableMessageItem
	*hoverableMessageItem

	toolRenderer ToolRenderer
	toolCall     message.ToolCall
	result       *message.ToolResult
	messageID    string
	canceled     bool
	isCompact    bool
	// waitingAgents resolves the live subagent count for an agent-wait
	// call's header; nil for history rebuilds.
	waitingAgents func() int
	// workingDir is the workspace root paths are displayed relative to;
	// empty applies home-shortening only.
	workingDir string
	// diffMode is how the call's file diffs render; empty means auto.
	diffMode config.DiffMode
	// display is the glyph, animation and colour vocabulary the item
	// was built with; the zero value is the default display.
	display styles.Display

	sty             *styles.Styles
	anim            *anim.Anim
	expandedContent bool
	startedAt       time.Time
	finishedAt      time.Time
	// bodyKey is the [bodyKeyToken] the cached body was rendered
	// under; a changing token forces the next cachedBody to miss.
	bodyKey uint64

	images *common.ImageStore
	// imageSlots holds the result's image; slotsFor is the result they
	// were read from.
	imageSlots imageSlots
	slotsFor   *message.ToolResult
}

var _ Expandable = (*baseToolMessageItem)(nil)

// markRestored clears startedAt for items rebuilt from session history:
// the real start time is unknown there, and a constructor timestamp would
// restart the timer from zero and misreport the elapsed time.
func (t *baseToolMessageItem) markRestored() {
	if !t.startedAt.IsZero() {
		t.startedAt = time.Time{}
		t.Bump()
	}
}

// newBaseToolMessageItem is the internal constructor for base tool message items.
func newBaseToolMessageItem(
	sty *styles.Styles,
	toolCall message.ToolCall,
	result *message.ToolResult,
	toolRenderer ToolRenderer,
	canceled bool,
	env *ItemEnv,
) *baseToolMessageItem {
	v := list.NewVersioned()
	t := &baseToolMessageItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        newCachedMessageItem(v),
		focusableMessageItem:     newFocusableMessageItem(v),
		hoverableMessageItem:     newHoverableMessageItem(v),
		sty:                      sty,
		toolRenderer:             toolRenderer,
		toolCall:                 toolCall,
		result:                   result,
		canceled:                 canceled,
	}
	if result == nil {
		t.startedAt = time.Now()
	}
	if canceled {
		// A call canceled before it was ever observed running has no
		// measurable duration; freezing at construction keeps its
		// rendered one-liner from growing under a cached render.
		t.finishedAt = t.startedAt
	}

	// The glyph vocabulary of the item's clock comes from the display
	// settings, so an ASCII terminal gets an ASCII spinner; the zero
	// display keeps the Unicode defaults.
	if env != nil {
		t.waitingAgents = env.WaitingAgents
		t.workingDir = env.WorkingDir
		t.diffMode = env.DiffMode
		t.display = env.Display
	}
	t.anim = anim.New(anim.Settings{
		ID: toolCall.ID,
		// The anim is the item's advance clock, not something rendered:
		// a pending call shows no spinner, but its waiting state line
		// reports elapsed time, so the item must keep re-rendering while
		// it runs. Reads startedAt lazily: it is cleared for restored
		// items, whose elapsed time stays unknown.
		Glyphs: t.display.Glyphs(),
	})

	return t
}

// NewToolMessageItem creates a new [ToolMessageItem] based on the tool call name.
//
// It returns a specific tool message item type if implemented, otherwise it
// returns a generic tool message item. The messageID is the ID of the assistant
// message containing this tool call. env may be nil; it carries the live
// bindings (see [ItemEnv]) that only live views can supply.
func NewToolMessageItem(
	sty *styles.Styles,
	messageID string,
	toolCall message.ToolCall,
	result *message.ToolResult,
	canceled bool,
	env ...*ItemEnv,
) ToolMessageItem {
	var item ToolMessageItem
	switch toolCall.Name {
	case toolname.LegacyDiagnostics, tools.LSPToolName:
		item = newLSPToolMessageItem(sty, toolCall, result, canceled, firstEnv(env))
	default:
		item = newBaseToolMessageItem(sty, toolCall, result, toolRendererFor(toolCall), canceled, firstEnv(env))
	}
	item.SetMessageID(messageID)
	return item
}

// firstEnv resolves the optional env to nil when absent.
func firstEnv(env []*ItemEnv) *ItemEnv {
	if len(env) == 0 {
		return nil
	}
	return env[0]
}

// toolRendererFor returns the renderer for a tool call. The whole call
// is the key: the agent tool renders by the form it takes (a wait, a
// message or a cancel) and never renders at all as a dispatch, so the
// name alone cannot decide.
func toolRendererFor(toolCall message.ToolCall) ToolRenderer {
	if toolCall.Name == agent.AgentToolName {
		switch _, kind, _ := agent.DecodeAgentCall(toolCall); kind {
		case agent.AgentCallWait:
			return &DispatcherWaitRenderContext{}
		case agent.AgentCallMessage, agent.AgentCallCancel, agent.AgentCallResume:
			return &AgentControlToolRenderContext{kind: kind}
		case agent.AgentCallDispatch:
		}
	}
	if spec, ok := toolSpecs[toolCall.Name]; ok && spec.renderer != nil {
		return spec.renderer()
	}
	if _, _, ok := mcpCall(toolCall); ok {
		return &MCPToolRenderContext{}
	}
	return &GenericToolRenderContext{}
}

// IsSubagentTool reports whether a tool call dispatches a subagent
// (agent or research). Subagent calls do not render in the transcript;
// they live in the background tasks strip.
func IsSubagentTool(name string) bool {
	return name == agent.AgentToolName || name == tools.ResearchToolName
}

// IsInternalContextTool reports whether a tool call is harness-internal
// plumbing rather than work the user asked for: skill_search and
// tool_search (and each deferred MCP server's own search stub) defer
// skill and MCP tool loading out of the system
// prompt, and send_message is subagent-to-orchestrator mail. These
// calls stay in the message history the model sees, but never render
// in the transcript, the expanded task views, or the export.
func IsInternalContextTool(name string) bool {
	return name == agent.SkillSearchToolName ||
		name == agent.ToolSearchToolName ||
		name == agent.SendMessageToolName ||
		toolname.IsMCPSearch(name, "")
}

// RendersInTranscript reports whether a tool call appears in the
// transcript, and therefore in the export, which mirrors the screen.
// Subagent dispatches live in the background tasks strip instead; the
// dispatcher tool's control forms do render - a wait is the turn's
// visible "waiting for N agents" state, and messages and cancels say
// what the turn did to running agents - and context plumbing never
// renders. A dispatcher call that has not yet shown its form renders
// nowhere until it does, so it never paints as a wait and then turns
// into a dispatch. Single source for the extraction and export filters,
// so the two cannot drift.
func RendersInTranscript(tc message.ToolCall) bool {
	if IsInternalContextTool(tc.Name) {
		return false
	}
	return !IsSubagentTool(tc.Name) || agent.IsAgentControlCall(tc)
}

// SetCompact implements the Compactable interface.
func (t *baseToolMessageItem) SetCompact(compact bool) {
	if t.isCompact == compact {
		return
	}
	t.isCompact = compact
	t.invalidate()
}

// IsCompact reports whether the item renders in compact (one-line) mode.
func (t *baseToolMessageItem) IsCompact() bool {
	return t.isCompact
}

// ID returns the unique identifier for this tool message item.
func (t *baseToolMessageItem) ID() string {
	return t.toolCall.ID
}

// Spinning implements [Animatable].
func (t *baseToolMessageItem) Spinning() bool {
	return t.isSpinning()
}

// Advance implements [Animatable].
//
// Bumps the F6 list-cache version so the next draw re-renders this
// item: a running call's waiting state line reports elapsed time, and
// without the bump the list cache would serve the previously rendered
// frame indefinitely and the timer would appear frozen.
func (t *baseToolMessageItem) Advance() bool {
	if !t.isSpinning() || !t.anim.Advance() {
		return false
	}
	t.Bump()
	return true
}

// RawRender implements [MessageItem]: the call's full view at the
// top-level body width, the focus bar Render would draw in front of
// it removed.
func (t *baseToolMessageItem) RawRender(width int) string {
	return t.BodyRender(ToolBodyWidth(width, 0))
}

// BodyRender renders the call's full view in the given body width, with
// no left chrome of its own: the bar and any group indent around it
// belong to the caller, which derives the width from [ToolBodyWidth] for
// the call's nesting level. Renderers treat the width they get as
// final.
func (t *baseToolMessageItem) BodyRender(bodyWidth int) string {
	body, height := t.cachedBody(bodyWidth)
	suffix := t.bodySuffix()
	if suffix == "" {
		return t.renderHighlighted(body, bodyWidth, height)
	}
	if body != "" {
		suffix = "\n" + suffix
	}
	return t.renderHighlighted(body+suffix, bodyWidth, height+lipgloss.Height(suffix))
}

// cachedBody returns the call's body — its full view without the
// frame-dependent waiting line — served from the render cache across
// animation ticks. A running call re-renders here only when its content
// actually changed (tool call, result, expansion, compact mode, live
// wait label, body width); the waiting line that changes every tick is
// appended by [BodyRender] from [bodySuffix].
func (t *baseToolMessageItem) cachedBody(bodyWidth int) (string, int) {
	key := t.bodyKeyToken()
	if content, height, ok := t.getCachedRender(bodyWidth); ok && t.bodyKey == key {
		return content, height
	}
	opts := ToolRenderOpts{
		ToolCall: t.toolCall,
		// Resolved at render time so a pending wait's label tracks
		// agents finishing while it runs. The label is folded into
		// the body cache key (see bodyKeyToken), so the count stays
		// fresh without re-rendering the body per tick.
		Name:            t.DisplayName(),
		Result:          t.result,
		ExpandedContent: t.expandedContent,
		Compact:         t.isCompact,
		Status:          t.EffectiveStatus(),
		StartedAt:       t.startedAt,
		Elapsed:         t.Elapsed(),
		WorkingDir:      t.workingDir,
		DiffMode:        t.diffMode,
		Display:         t.display,
		// Suppress exactly the waiting line the renderer would draw
		// while running; bodySuffix appends it per tick.
		OmitWaitingLine: t.showsWaitingLine(),
		Images:          t.images,
	}
	if imgs := t.InlineImages(); len(imgs) > 0 {
		opts.Image = &imgs[0]
	}
	content := t.toolRenderer.RenderTool(t.sty, bodyWidth, &opts)

	// Prepend hook indicator if hooks ran for this tool call.
	if t.result != nil {
		if hookLine := toolOutputHookIndicator(t.sty, t.result.Metadata, bodyWidth); hookLine != "" {
			content = hookLine + "\n\n" + content
		}
	}

	height := lipgloss.Height(content)
	// cache the rendered content
	t.setCachedRender(content, bodyWidth, height)
	t.bodyKey = key
	return content, height
}

// bodySuffix renders a running call's waiting line — the only part of
// the view that changes per animation tick — exactly as
// [toolEarlyStateContent] renders it, so appending it keeps the full
// view byte-identical. Empty when the call's view carries no waiting
// line.
func (t *baseToolMessageItem) bodySuffix() string {
	if !t.showsWaitingLine() {
		return ""
	}
	return t.sty.Tool.StateWaiting.Render(waitingForToolMessage(&ToolRenderOpts{
		StartedAt: t.startedAt,
	}))
}

// showsWaitingLine reports whether a running call's full view carries
// the "Waiting for tool response" line: every renderer shows it
// through [toolEarlyStateContent] except the wait tool, whose running
// header already says what the turn is waiting on, and compact views,
// which are header-only.
func (t *baseToolMessageItem) showsWaitingLine() bool {
	if t.isCompact || t.EffectiveStatus() != ToolStatusRunning {
		return false
	}
	return !isWaitRenderer(t.toolRenderer)
}

// bodyKeyToken hashes the render-time input that can change the body
// without an explicit invalidation: a pending wait's label tracks the
// live subagent count (see [DisplayName]), so it is folded into the
// body cache key. Zero for every other renderer, whose render inputs
// all invalidate through the item's version.
func (t *baseToolMessageItem) bodyKeyToken() uint64 {
	if _, ok := t.toolRenderer.(*DispatcherWaitRenderContext); !ok {
		return 0
	}
	return fnv64(t.DisplayName())
}

// Render renders the tool message item at the given width.
func (t *baseToolMessageItem) Render(width int) string {
	// Cache the prefixed output keyed by (width, prefix variant).
	// The cache holds the body WITHOUT the waiting suffix: a running
	// call's waiting line changes every animation tick, so folding it
	// in would bypass the cache exactly when the item is re-rendered
	// most. A hit therefore needs only the O(1) suffix re-attached per
	// tick instead of a re-split and re-prefix of the whole body (the
	// [AssistantMessageItem] spinner pattern). Bypass the cache
	// entirely while a highlight range is active.
	useCache := !t.isHighlighted()
	key := t.prefixKey()
	if useCache {
		if cached, ok := t.getCachedPrefixedRender(width, key); ok {
			return cached + t.prefixedSuffix(cached != "")
		}
	}
	prefixed := t.prefixedBodyRender(width)
	if useCache {
		t.setCachedPrefixedRender(prefixed, width, key)
	}
	return prefixed + t.prefixedSuffix(prefixed != "")
}

// prefixKey packs the focus prefix variant into the low bits of the
// prefixed-render cache key and the body key token into the upper
// bits, so a changing live input (a pending wait's agent count) misses
// the prefixed cache together with the body cache.
func (t *baseToolMessageItem) prefixKey() uint64 {
	var variant uint64
	switch {
	case t.isCompact:
		variant = 2
	case t.focused:
		variant = 1
	case t.hovered:
		variant = 3
	}
	return t.bodyKeyToken()<<2 | variant
}

// focusPrefix returns the per-line bar prefix for the item's current
// compact/focus state.
func (t *baseToolMessageItem) focusPrefix() string {
	switch {
	case t.isCompact:
		return t.sty.Messages.ToolCallCompact.Render()
	case t.focused:
		return t.sty.Messages.ToolCallFocused.Render()
	case t.hovered:
		return t.sty.Messages.ToolCallHovered.Render()
	}
	return t.sty.Messages.ToolCallBlurred.Render()
}

// prefixedBodyRender applies the per-line focus prefix to the cached
// body without the waiting suffix.
func (t *baseToolMessageItem) prefixedBodyRender(width int) string {
	body, _ := t.cachedBody(ToolBodyWidth(width, 0))
	if body == "" {
		return ""
	}
	prefix := t.focusPrefix()
	lines := strings.Split(body, "\n")
	for i, ln := range lines {
		lines[i] = prefix + ln
	}
	return strings.Join(lines, "\n")
}

// prefixedSuffix returns the focus-prefixed waiting line to append
// after the prefixed body, preceded by the line separator when the
// body is non-empty. It returns "" when the view carries no waiting
// line (see showsWaitingLine).
func (t *baseToolMessageItem) prefixedSuffix(hasBody bool) string {
	suffix := t.bodySuffix()
	if suffix == "" {
		return ""
	}
	if hasBody {
		return "\n" + t.focusPrefix() + suffix
	}
	return t.focusPrefix() + suffix
}

// ToolCall returns the tool call associated with this message item.
func (t *baseToolMessageItem) ToolCall() message.ToolCall {
	return t.toolCall
}

// SetToolCall sets the tool call associated with this message item.
func (t *baseToolMessageItem) SetToolCall(tc message.ToolCall) {
	// Capture the end time on the live finished transition so the tool's
	// total duration can be shown after completion.
	if tc.Finished && !t.toolCall.Finished && !t.startedAt.IsZero() {
		t.finishedAt = time.Now()
	}
	t.toolCall = tc
	t.invalidate()
}

// WorkingDir returns the workspace root this item's paths are
// displayed relative to.
func (t *baseToolMessageItem) WorkingDir() string {
	return t.workingDir
}

// DiffMode returns how this item's file diffs render.
func (t *baseToolMessageItem) DiffMode() config.DiffMode {
	return t.diffMode
}

// StartedAt returns when the call began rendering live, or the zero
// time for a history-restored item whose start is unknown.
func (t *baseToolMessageItem) StartedAt() time.Time {
	return t.startedAt
}

// Elapsed returns how long the tool call has been (or was) running. Zero
// when the start time is unknown (restored items).
func (t *baseToolMessageItem) Elapsed() time.Duration {
	if t.startedAt.IsZero() {
		return 0
	}
	end := t.finishedAt
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(t.startedAt)
}

// SetResult sets the tool result associated with this call. The result
// settles the call in practice, so it also freezes the elapsed time for
// a call whose finish transition was never observed.
func (t *baseToolMessageItem) SetResult(res *message.ToolResult) {
	t.result = res
	if res != nil && t.finishedAt.IsZero() && !t.startedAt.IsZero() {
		t.finishedAt = time.Now()
	}
	wantThumbnails(t.images, t.InlineImages())
	t.invalidate()
}

// SetImageStore implements [ImageHolder].
func (t *baseToolMessageItem) SetImageStore(store *common.ImageStore) {
	t.images = store
	if imgs := t.InlineImages(); len(imgs) > 0 {
		wantThumbnails(store, imgs)
		t.invalidate()
	}
}

// InlineImages implements [ImageHolder]: the result's image once it
// decoded. One that does not decode keeps its alt text.
func (t *baseToolMessageItem) InlineImages() []common.InlineImage {
	return t.slots().images()
}

// PendingImages implements [ImageHolder].
func (t *baseToolMessageItem) PendingImages() []*common.ImageSource {
	return t.slots().pending()
}

// ResolveImage implements [ImageHolder].
func (t *baseToolMessageItem) ResolveImage(msg common.ImageDecodedMsg) bool {
	if !t.slots().resolve(msg) {
		return false
	}
	wantThumbnails(t.images, t.InlineImages())
	t.invalidate()
	return true
}

func (t *baseToolMessageItem) slots() imageSlots {
	if t.slotsFor == t.result {
		return t.imageSlots
	}
	t.slotsFor = t.result
	t.imageSlots = nil
	if hasImageData(t.result) {
		t.imageSlots = imageSlots{{source: common.NewImageSourceBase64(t.imageName(), t.result.MIMEType, t.result.Data)}}
	}
	return t.imageSlots
}

func (t *baseToolMessageItem) imageName() string {
	if summary := ToolCallSummary(t.toolCall, t.workingDir); summary != "" {
		return summary
	}
	return t.DisplayName()
}

// ImageAt implements [ImageTarget]: any line of the call's full view
// below its header opens its image.
func (t *baseToolMessageItem) ImageAt(line int) (common.InlineImage, bool) {
	if line == 0 {
		return common.InlineImage{}, false
	}
	return t.SelectedImage()
}

// SelectedImage implements [ImageTarget]: the image of a call showing its
// full view, the view that draws it.
func (t *baseToolMessageItem) SelectedImage() (common.InlineImage, bool) {
	imgs := t.InlineImages()
	if len(imgs) == 0 || !ShowsFullView(t) {
		return common.InlineImage{}, false
	}
	return imgs[0], true
}

func hasImageData(res *message.ToolResult) bool {
	return res != nil && res.Data != "" && strings.HasPrefix(res.MIMEType, "image/")
}

// Result returns the tool result recorded for this call, if any.
func (t *baseToolMessageItem) Result() *message.ToolResult {
	return t.result
}

// MessageID returns the ID of the message containing this tool call.
func (t *baseToolMessageItem) MessageID() string {
	return t.messageID
}

// SetMessageID sets the ID of the message containing this tool call.
// MessageID is metadata only and does not affect the rendered output,
// so we deliberately do not bump the version here.
func (t *baseToolMessageItem) SetMessageID(id string) {
	t.messageID = id
}

// EffectiveStatus implements [ToolMessageItem].
func (t *baseToolMessageItem) EffectiveStatus() ToolStatus {
	switch {
	case t.result != nil && t.result.IsError:
		return ToolStatusError
	case t.result != nil:
		return ToolStatusSuccess
	case t.canceled:
		return ToolStatusCanceled
	default:
		return ToolStatusRunning
	}
}

// isSpinning returns true if the tool should show animation.
func (t *baseToolMessageItem) isSpinning() bool {
	// Keep animating while waiting for the tool result too, so the
	// "Waiting for tool response for Xs" label keeps ticking.
	return (!t.toolCall.Finished || t.result == nil) && !t.canceled
}

// ToggleExpanded implements [Expandable]: it flips the call between its
// one-liner and its full output.
func (t *baseToolMessageItem) ToggleExpanded() bool {
	t.SetExpansionLevel(expansionLevel(!t.expandedContent))
	return t.expandedContent
}

// ExpansionLevel implements [Expandable]: 1 while the call shows its
// full output.
func (t *baseToolMessageItem) ExpansionLevel() uint8 {
	return expansionLevel(t.expandedContent)
}

// SetExpansionLevel implements [Expandable].
func (t *baseToolMessageItem) SetExpansionLevel(level uint8) {
	if applyExpansionLevel(&t.expandedContent, level) {
		t.invalidate()
	}
}

// Finished implements list.Item. A tool call is freezable once the
// tool call itself is marked finished AND a result has been recorded
// (or it has been canceled).
func (t *baseToolMessageItem) Finished() bool {
	if t.isSpinning() {
		return false
	}
	return t.canceled || (t.toolCall.Finished && t.result != nil)
}

// HandleMouseClick implements MouseClickable.
func (t *baseToolMessageItem) HandleMouseClick(btn ansi.MouseButton, x, y int) bool {
	return btn == ansi.MouseLeft
}

// HandleKeyEvent implements KeyEventHandler.
func (t *baseToolMessageItem) HandleKeyEvent(msg tea.KeyMsg, keys ItemKeymap) (bool, tea.Cmd) {
	if keys.MatchesCopy(msg) {
		return true, common.CopyToClipboard(t.formatToolForCopy(), copyToastMessage)
	}
	return false, nil
}

// pendingToolView renders a tool call that has not finished yet. It
// uses the standard header form - the status-colored name plus
// whatever of the argument is known so far - so a running call reads
// like a settled one and the working spinner never rides the header
// line. Liveness comes from the waiting state line, which renders
// exactly as it would for a finished call still awaiting its result,
// so a call with no output yet remains expandable.
func pendingToolView(sty *styles.Styles, opts *ToolRenderOpts, name, detail string, width int) string {
	header := strings.TrimSuffix(toolHeader(sty, name, width, opts, detail), " ")
	if opts.Compact {
		return header
	}
	if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
		return joinToolParts(header, earlyState)
	}
	return header
}

// renderStandardTool renders the shape every standard tool shares: the
// pending view, then the header, then - unless the call is compact, in an
// early state (error, canceled, running) or without result content - the
// body. params is only called for a settled call, since a pending one may
// still be streaming its input; returning false renders an "Invalid
// parameters" error instead. body renders the settled result; nil renders
// it as plain text, and an empty string leaves the header alone.
func renderStandardTool(
	sty *styles.Styles,
	width int,
	opts *ToolRenderOpts,
	name string,
	outcome ToolOutcome,
	params func() ([]string, bool),
	body func() string,
) string {
	if opts.IsPending() {
		return pendingToolView(sty, opts, name, "", width)
	}
	toolParams, ok := params()
	if !ok {
		return toolErrorContent(sty, &message.ToolResult{Content: "Invalid parameters"}, width)
	}
	header := toolHeaderWith(sty, name, width, opts, outcome, toolParams...)
	if opts.Compact {
		return header
	}
	if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
		return joinToolParts(header, earlyState)
	}
	if opts.HasEmptyResult() {
		return header
	}
	if body == nil {
		return joinToolParts(header, toolPlainBody(sty, opts, width))
	}
	return joinToolParts(header, body())
}

// renderTimedResult renders the shape of a call that watches time: one
// header summary, the elapsed badge beside it, and the result as
// terminal content. The wait and timer tools share it. showWaitingLine
// says whether the running state's generic line belongs under the
// header: a wait names its own running state, so it does not.
func renderTimedResult(sty *styles.Styles, width int, opts *ToolRenderOpts, summary string, showWaitingLine bool) string {
	var toolParams []string
	if summary != "" {
		toolParams = append(toolParams, summary)
	}
	if badge := ToolDurationBadge(opts.Elapsed); badge != "" {
		toolParams = append(toolParams, "", badge)
	}
	header := strings.TrimSuffix(toolHeader(sty, opts.Name, width, opts, toolParams...), " ")
	if opts.Compact {
		return header
	}
	if !showWaitingLine && opts.Status == ToolStatusRunning {
		return header
	}
	if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
		return joinToolParts(header, earlyState)
	}
	if opts.HasEmptyResult() {
		return header
	}
	return joinToolParts(header, toolOutputTerminalContent(sty, opts.Result.Content, width, opts.ExpandedContent))
}

// ToolDurationBadge formats how long a call took, or "" when it is too
// short to be worth the space. Shared by the shell header, the group
// header, the group one-liners and the tasks strip's job rows, so a
// duration appears at one threshold everywhere instead of as a "0s"
// badge on every fast call.
func ToolDurationBadge(elapsed time.Duration) string {
	if elapsed < time.Second {
		return ""
	}
	return common.FormatDuration(elapsed)
}

// toolPlainBody renders the result content as plain text.
func toolPlainBody(sty *styles.Styles, opts *ToolRenderOpts, width int) string {
	return sty.Tool.Body.Render(toolOutputPlainContent(sty, opts.Result.Content, width, opts.ExpandedContent))
}

// waitingForToolMessage builds the "Waiting for tool response..." label,
// including how long the tool has been running and, when a turn is
// active, the total elapsed turn time.
func waitingForToolMessage(opts *ToolRenderOpts) string {
	msg := "Waiting for tool response"
	if !opts.StartedAt.IsZero() {
		msg += fmt.Sprintf(" for %s", common.FormatDuration(time.Since(opts.StartedAt)))
	}
	if total := common.Elapsed(); total != "" {
		msg += fmt.Sprintf(" (%s total)", total)
	}
	return msg + "..."
}

// toolEarlyStateContent handles error/cancelled/pending states before content rendering.
// Returns the rendered output and true if early state was handled.
func toolEarlyStateContent(sty *styles.Styles, opts *ToolRenderOpts, width int) (string, bool) {
	var msg string
	switch opts.Status {
	case ToolStatusError:
		// A call a hook blocked never ran, so its failure is the policy's
		// decision and reads as one, not as an ordinary tool error.
		if opts.Result != nil {
			if meta := hookMetadataFrom(opts.Result.Metadata); meta != nil {
				if denial, blocked := meta.Blocked(); blocked {
					msg = toolHookDecisionContent(sty, meta, denial, width, opts.ExpandedContent)
					break
				}
			}
		}
		msg = toolErrorStateContent(sty, opts.Result, width, opts.ExpandedContent)
	case ToolStatusCanceled:
		msg = sty.Tool.StateCancelled.Render("Canceled.")
	case ToolStatusRunning:
		if opts.OmitWaitingLine {
			// The item appends this line per animation tick (see
			// baseToolMessageItem.bodySuffix); leaving it out here
			// keeps the body cacheable while the call runs.
			return "", false
		}
		msg = sty.Tool.StateWaiting.Render(waitingForToolMessage(opts))
	default:
		return "", false
	}
	return msg, true
}

// toolHookDecisionContent renders a call a hook blocked: the decision
// and its reason in the hook indicator's own vocabulary, instead of the
// ERROR row a tool failure gets. Approvals do not exist in this fork, so
// the hook is the whole policy and its decisions have to read as such.
func toolHookDecisionContent(sty *styles.Styles, meta *hooks.HookMetadata, denial hooks.HookInfo, width int, expanded bool) string {
	verdict := "Denied"
	if meta.Halt {
		verdict = "Halted the turn"
	}
	head := sty.Tool.HookDeniedLabel.Render("Hook") + " " + sty.Tool.HookDenied.Render(verdict)
	if denial.Reason == "" {
		return head
	}
	if !expanded {
		reason := ansi.Truncate(oneLine(denial.Reason), max(width-lipgloss.Width(head)-1, 1), sty.Display.Marks().Truncation)
		return head + " " + sty.Tool.HookDeniedReason.Render(reason)
	}
	var out []string
	for ln := range strings.SplitSeq(denial.Reason, "\n") {
		out = append(out, sty.Tool.HookDeniedReason.Render(ln))
	}
	return head + "\n" + strings.Join(out, "\n")
}

// toolErrorStateContent renders a failed call: one line while the call is
// folded, and the message's own lines once it is expanded. A compiler or
// test failure is the most actionable text the transcript ever carries,
// so folding must not be the only way to read it.
func toolErrorStateContent(sty *styles.Styles, result *message.ToolResult, width int, expanded bool) string {
	if !expanded || result == nil || result.Canceled {
		return toolErrorContent(sty, result, width)
	}
	return joinToolParts(sty.Tool.ErrorTag.Render("ERROR"), toolErrorBody(sty, result.Content, width))
}

// toolErrorBody renders an error message with its line structure intact.
func toolErrorBody(sty *styles.Styles, content string, width int) string {
	content = stringext.NormalizeSpace(content)
	content = common.StripCursorControl(content)
	content = common.RemapANSI16(content, sty.ANSI)
	var out []string
	for ln := range strings.SplitSeq(content, "\n") {
		ln = ansi.Truncate(ln, max(width, 1), sty.Display.Marks().Truncation)
		out = append(out, sty.Tool.ErrorMessage.Render(ln))
	}
	return strings.Join(out, "\n")
}

// toolErrorContent formats an error message with an ERROR or WARN tag.
func toolErrorContent(sty *styles.Styles, result *message.ToolResult, width int) string {
	if result == nil {
		return ""
	}
	errContent := strings.ReplaceAll(result.Content, "\n", " ")
	if result.Canceled {
		deniedTag := sty.Tool.WarnTag.Render("WARN")
		deniedTagWidth := lipgloss.Width(deniedTag)
		errContent = ansi.Truncate(errContent, width-deniedTagWidth-3, sty.Display.Marks().Truncation)
		return fmt.Sprintf("%s %s", deniedTag, sty.Tool.WarnMessage.Render(errContent))
	}
	errTag := sty.Tool.ErrorTag.Render("ERROR")
	tagWidth := lipgloss.Width(errTag)
	errContent = ansi.Truncate(errContent, width-tagWidth-3, sty.Display.Marks().Truncation)
	return fmt.Sprintf("%s %s", errTag, sty.Tool.ErrorMessage.Render(errContent))
}

// toolNameStyle returns the tool-name style for a call's status and
// selection. Unselected one-liners stay in the understated grey so
// tool calls recede behind the chat messages; a selected call, and
// every full render (which is the expanded view), carries its status
// color - green while running, blue when done,
// red on failure, yellow for a partially failed run. Nested calls
// (rendered inside a group) use the nested variants. Canceled stays
// muted either way.
func toolNameStyle(sty *styles.Styles, status ToolStatus, nested, selected bool) lipgloss.Style {
	switch status {
	case ToolStatusError:
		return sty.Tool.NameError
	case ToolStatusCanceled:
		return sty.Tool.NameCancelled
	case ToolStatusRunning:
		if selected {
			return sty.Tool.NamePendingSelected
		}
		return sty.Tool.NamePending
	default:
		switch {
		case nested && selected:
			return sty.Tool.NameNestedSelected
		case nested:
			return sty.Tool.NameNested
		case selected:
			return sty.Tool.NameNormalSelected
		default:
			return sty.Tool.NameNormal
		}
	}
}

// oneLine flattens text to a single space-joined line: whitespace
// runs, tabs, and newlines all collapse to single spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// toolParamList formats tool parameters as "main (key=value, ...)".
// The text is always a single line: whitespace runs (including
// newlines in multi-line commands) collapse to single spaces, and
// anything past the width is cut with an ellipsis.
func toolParamList(sty *styles.Styles, params []string, width int) string {
	// minSpaceForMainParam is the min space required for the main param
	// if this is less that the value set we will only show the main param nothing else
	const minSpaceForMainParam = 30
	if len(params) == 0 {
		return ""
	}

	mainParam := oneLine(params[0])
	if isHTTPURL(mainParam) {
		// Carry the URL's OSC 8 link inside the styled param so terminals
		// that support hyperlinks open it on click. The link wraps the
		// bare text; the caller's style still colors the whole line.
		mainParam = lipgloss.NewStyle().Hyperlink(mainParam).Render(mainParam)
	}

	// Build key=value pairs from remaining params (consecutive key, value
	// pairs). A pair with an empty key renders its value bare, for a
	// suffix such as a duration that has no natural key to name.
	var kvPairs []string
	for i := 1; i+1 < len(params); i += 2 {
		key, value := oneLine(params[i]), oneLine(params[i+1])
		switch {
		case value == "":
			continue
		case key == "":
			kvPairs = append(kvPairs, value)
		default:
			kvPairs = append(kvPairs, key+"="+value)
		}
	}

	// Try to include key=value pairs if there's enough space.
	output := mainParam
	if len(kvPairs) > 0 {
		partsStr := strings.Join(kvPairs, ", ")
		if remaining := width - lipgloss.Width(partsStr) - 3; remaining >= minSpaceForMainParam {
			output = fmt.Sprintf("%s (%s)", mainParam, partsStr)
		}
	}

	if width >= 0 {
		output = ansi.Truncate(output, width, sty.Display.Marks().Truncation)
	}
	return sty.Tool.ParamMain.Render(output)
}

// isHTTPURL reports whether s is a bare http(s) URL worth linking.
// Strict on purpose: whitespace anywhere means the text only looks like
// a URL, and linking it would capture the junk into the link target.
func isHTTPURL(s string) bool {
	if strings.ContainsAny(s, " \t\n\r") {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// toolHeader builds the tool header line: "ToolName params...", with
// the name colored by status. The parameter text is always a single
// line, ellipsis-truncated to the remaining width.
func toolHeader(sty *styles.Styles, name string, width int, opts *ToolRenderOpts, params ...string) string {
	// The full render is the expanded view, so its name always says
	// the status in color; the grey belongs to the collapsed rows.
	toolName := toolNameStyle(sty, opts.Status, opts.Compact, true).Render(name)
	prefix := toolName + " "
	remainingWidth := width - lipgloss.Width(prefix)
	return prefix + toolParamList(sty, params, remainingWidth)
}

// toolHeaderWith builds a header that also reports the call's outcome.
// Renderers pass the numbers they know; the badge wording, order and
// formatting live in [ToolOutcome] so no renderer invents its own.
func toolHeaderWith(sty *styles.Styles, name string, width int, opts *ToolRenderOpts, outcome ToolOutcome, params ...string) string {
	return toolHeader(sty, name, width, opts, append(slices.Clone(params), outcome.params()...)...)
}

// toolOutputPlainContent renders plain text with optional expansion support.
func toolOutputPlainContent(sty *styles.Styles, content string, width int, expanded bool) string {
	content = stringext.NormalizeSpace(content)
	content = common.StripCursorControl(content)
	content = common.RemapANSI16(content, sty.ANSI)
	lines := strings.Split(content, "\n")

	maxLines := responseContextHeight
	if expanded {
		maxLines = len(lines) // Show all
	}

	var out []string
	for i, ln := range lines {
		if i >= maxLines {
			break
		}
		ln = " " + ln
		if lipgloss.Width(ln) > width {
			ln = ansi.Truncate(ln, width, sty.Display.Marks().Truncation)
		}
		out = append(out, sty.Tool.ContentLine.Width(width).Render(ln))
	}

	wasTruncated := len(lines) > responseContextHeight

	if !expanded && wasTruncated {
		out = append(out, sty.Tool.ContentTruncation.
			Width(width).
			Render(hiddenLinesHint(sty, len(lines)-responseContextHeight, false)))
	}

	return strings.Join(out, "\n")
}

// toolOutputCodeContent renders code with syntax highlighting and line numbers.
func toolOutputCodeContent(sty *styles.Styles, path, content string, offset, width int, expanded bool) string {
	content = stringext.NormalizeSpace(content)

	lines := strings.Split(content, "\n")
	maxLines := responseContextHeight
	if expanded {
		maxLines = len(lines)
	}

	// Truncate if needed.
	displayLines := lines
	if len(lines) > maxLines {
		displayLines = lines[:maxLines]
	}

	bg := sty.Tool.ContentCodeBg
	highlighted, _ := common.SyntaxHighlight(sty, strings.Join(displayLines, "\n"), path, bg)
	highlightedLines := strings.Split(highlighted, "\n")

	// Calculate line number width.
	maxLineNumber := len(displayLines) + offset
	maxDigits := getDigits(maxLineNumber)
	numFmt := fmt.Sprintf("%%%dd", maxDigits)

	codeWidth := width - maxDigits

	var out []string
	for i, ln := range highlightedLines {
		lineNum := sty.Tool.ContentLineNumber.Render(fmt.Sprintf(numFmt, i+1+offset))

		// Truncate accounting for padding that will be added.
		ln = ansi.Truncate(ln, codeWidth-sty.Tool.ContentCodeLine.GetHorizontalPadding(), sty.Display.Marks().Truncation)

		codeLine := sty.Tool.ContentCodeLine.
			Width(codeWidth).
			Render(ln)

		out = append(out, lipgloss.JoinHorizontal(lipgloss.Left, lineNum, codeLine))
	}

	// Add truncation message if needed.
	if len(lines) > maxLines && !expanded {
		out = append(
			out, sty.Tool.ContentCodeTruncation.
				Width(width).
				Render(hiddenLinesHint(sty, len(lines)-maxLines, false)),
		)
	}

	return sty.Tool.Body.Render(strings.Join(out, "\n"))
}

// toolOutputImage draws the result's image as a thumbnail when the
// terminal can, and as its alt text line otherwise.
func toolOutputImage(sty *styles.Styles, opts *ToolRenderOpts, width int) string {
	if body, ok := toolImageThumbnail(sty, opts, width); ok {
		return body
	}
	return toolOutputImageContent(sty, opts.Result.Data, opts.Result.MIMEType)
}

func toolImageThumbnail(sty *styles.Styles, opts *ToolRenderOpts, width int) (string, bool) {
	if opts.Image == nil {
		return "", false
	}
	body, ok := renderThumbnail(sty, opts.Images, *opts.Image, width)
	if !ok {
		return "", false
	}
	return sty.Tool.Body.Render(body), true
}

// toolOutputImageContent renders image data with size info.
func toolOutputImageContent(sty *styles.Styles, data, mediaType string) string {
	dataSize := len(data) * 3 / 4
	sizeStr := common.FormatBytes(int64(dataSize))

	return sty.Tool.Body.Render(fmt.Sprintf(
		"%s %s %s %s",
		sty.Tool.ResourceLoadedText.Render("Loaded Image"),
		sty.Tool.ResourceLoadedIndicator.Render(sty.Display.Marks().ArrowRight),
		sty.Tool.MediaType.Render(mediaType),
		sty.Tool.ResourceSize.Render(sizeStr),
	))
}

// toolOutputSkillContent renders a skill loaded indicator.
func toolOutputSkillContent(sty *styles.Styles, name, description string) string {
	return sty.Tool.Body.Render(fmt.Sprintf(
		"%s %s %s %s",
		sty.Tool.ResourceLoadedText.Render("Loaded Skill"),
		sty.Tool.ResourceLoadedIndicator.Render(sty.Display.Marks().ArrowRight),
		sty.Tool.ResourceName.Render(name),
		sty.Tool.ResourceSize.Render(description),
	))
}

// toolOutputHookIndicator renders hook indicator lines from tool metadata.
// Returns empty string if no hook metadata is present. Hook names are
// sanitized (newlines replaced with ¶) and truncated to fit the available
// horizontal space.
func toolOutputHookIndicator(sty *styles.Styles, metadata string, width int) string {
	h := hookMetadataFrom(metadata)
	if h == nil || len(h.Hooks) == 0 {
		return ""
	}

	// Sanitize names (replace newlines with the newline mark) and compute max widths
	// for the name, matcher, and detail columns so they align. The name
	// column is capped at maxHookNameWidth characters.
	const maxHookNameWidth = 30
	sanitizedNames := make([]string, len(h.Hooks))
	details := make([]string, len(h.Hooks))
	maxNameWidth := 0
	maxMatcherWidth := 0
	maxDetailWidth := 0
	for i, hi := range h.Hooks {
		sanitizedNames[i] = strings.ReplaceAll(hi.Name, "\n", sty.Display.Marks().Newline)
		w := lipgloss.Width(sty.Tool.HookName.Render(sanitizedNames[i]))
		if w > maxNameWidth {
			maxNameWidth = w
		}
		if hi.Matcher != "" {
			mw := lipgloss.Width(sty.Tool.HookMatcher.Render(hi.Matcher))
			if mw > maxMatcherWidth {
				maxMatcherWidth = mw
			}
		}
		details[i] = hookDetail(sty, hi)
		if dw := lipgloss.Width(details[i]); dw > maxDetailWidth {
			maxDetailWidth = dw
		}
	}

	if maxNameWidth > maxHookNameWidth {
		maxNameWidth = maxHookNameWidth
	}

	// Cap the name column so the widest line still fits in width. The
	// per-line layout is:
	//   "Hook " + name(padded) + [" " + matcher(padded)] + " → " + detail
	if width > 0 {
		fixed := lipgloss.Width(sty.Tool.HookLabel.Render("Hook")) + 1
		if maxMatcherWidth > 0 {
			fixed += 1 + maxMatcherWidth
		}
		fixed += 1 + lipgloss.Width(sty.Tool.HookArrow.Render(sty.Display.Marks().ArrowRight)) + 1
		fixed += maxDetailWidth
		if budget := width - fixed; budget < maxNameWidth {
			maxNameWidth = max(1, budget)
		}
	}

	var lines []string
	// One line for the call's failures, above the per-hook detail, so
	// the failures a turn ran into cannot be mistaken for healthy hooks.
	if failures := h.Failures(); failures.Len() > 0 {
		lines = append(lines, hookFailureSummary(sty, failures, width))
	}
	for i, hi := range h.Hooks {
		name := truncateHookName(sanitizedNames[i], maxNameWidth, sty.Display.Marks().Truncation)
		lines = append(lines, renderHookLine(sty, hi, name, details[i], maxNameWidth, maxMatcherWidth))
	}
	return strings.Join(lines, "\n")
}

// hookMetadataFrom decodes the hook block of a tool result's metadata,
// or nil when the call carried none. Every hook-aware renderer reads the
// metadata through here.
func hookMetadataFrom(metadata string) *hooks.HookMetadata {
	if metadata == "" {
		return nil
	}
	var meta struct {
		Hook *hooks.HookMetadata `json:"hook"`
	}
	if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
		return nil
	}
	return meta.Hook
}

// hookFailureSummary renders a run's failures as one line: how many
// there were and the first reason, with the hook lines below as the
// detail it points at. The count and reason come from the typed
// [hooks.Failures], never from the failure's prose.
func hookFailureSummary(sty *styles.Styles, failures hooks.Failures, width int) string {
	tag := sty.Tool.WarnTag.Render("WARN")
	summary := common.Plural(failures.Len(), "hook failure")
	if first, ok := failures.First(); ok {
		if first.Reason != "" {
			summary += " " + sty.Display.Marks().Separator + " " + oneLine(first.Reason)
		} else if first.Hook != "" {
			summary += " " + sty.Display.Marks().Separator + " " + first.Hook
		}
	}
	if width > 0 {
		summary = ansi.Truncate(summary, max(width-lipgloss.Width(tag)-1, 1), sty.Display.Marks().Truncation)
	}
	return tag + " " + sty.Tool.WarnMessage.Render(summary)
}

// truncateHookName truncates a hook name to fit within maxWidth cells,
// using left-truncation for absolute paths (e.g. `…/format.sh`) and
// right-truncation for everything else. Left-truncation is only applied
// when the name looks unambiguously like a path: absolute, single-line,
// and contains no spaces.
func truncateHookName(name string, maxWidth int, truncation string) string {
	if ansi.StringWidth(name) <= maxWidth {
		return name
	}
	if isLikelyPath(name) {
		// ansi.TruncateLeft removes n graphemes from the start; pick n
		// so the result plus the truncation mark fits in maxWidth.
		n := ansi.StringWidth(name) - maxWidth + 1
		return ansi.TruncateLeft(name, n, truncation)
	}
	return ansi.Truncate(name, maxWidth, truncation)
}

// isLikelyPath reports whether s looks unambiguously like a filesystem
// path, suitable for left-truncation. We accept absolute paths and
// relative paths that contain a separator and no shell-ish characters.
func isLikelyPath(s string) bool {
	if s == "" || strings.ContainsAny(s, " \t\n¶'\"|&;<>$`*?(){}[]\\") {
		return false
	}
	if filepath.IsAbs(s) {
		return true
	}
	return strings.Contains(s, "/")
}

// renderHookLine renders a single hook indicator line with aligned columns.
func renderHookLine(sty *styles.Styles, hi hooks.HookInfo, rawName, detail string, maxNameWidth, maxMatcherWidth int) string {
	name := sty.Tool.HookName.Render(rawName)
	namePad := strings.Repeat(" ", max(0, maxNameWidth-lipgloss.Width(name)))

	var matcherPart string
	if maxMatcherWidth > 0 {
		if hi.Matcher != "" {
			matcher := sty.Tool.HookMatcher.Render(hi.Matcher)
			matcherPad := strings.Repeat(" ", maxMatcherWidth-lipgloss.Width(matcher))
			matcherPart = " " + matcher + matcherPad
		} else {
			matcherPart = " " + strings.Repeat(" ", maxMatcherWidth)
		}
	}

	labelStyle := sty.Tool.HookLabel
	arrowStyle := sty.Tool.HookArrow
	if hi.Decision == hooks.DecisionDeny {
		labelStyle = sty.Tool.HookDeniedLabel
		arrowStyle = sty.Tool.HookDeniedLabel
	}

	return fmt.Sprintf(
		"%s %s%s%s %s %s",
		labelStyle.Render("Hook"),
		name,
		namePad,
		matcherPart,
		arrowStyle.Render(sty.Display.Marks().ArrowRight),
		detail,
	)
}

// hookDetail returns the styled detail text for a single hook result.
func hookDetail(sty *styles.Styles, hi hooks.HookInfo) string {
	const (
		okMessage      = "OK"
		denialMessage  = "Denied"
		rewroteMessage = "Rewrote Output"
	)
	// A hook that failed delivered no verdict, whatever its decision
	// reads as: say what went wrong instead of reporting OK.
	if hi.Failure != nil {
		failed := sty.Tool.WarnTag.Render("WARN")
		if hi.Failure.Reason != "" {
			return failed + " " + sty.Tool.WarnMessage.Render(hi.Failure.Reason)
		}
		return failed
	}
	switch hi.Decision {
	case hooks.DecisionDeny:
		if hi.Reason != "" {
			return sty.Tool.HookDenied.Render(denialMessage) + " " + sty.Tool.HookDeniedReason.Render(hi.Reason)
		}
		return sty.Tool.HookDenied.Render(denialMessage)
	case hooks.DecisionInvalid:
		// The hook ran but said something unusable, so it is not
		// guarding anything: say so instead of reporting OK.
		failed := sty.Tool.WarnTag.Render("WARN")
		if hi.Reason != "" {
			return failed + " " + sty.Tool.WarnMessage.Render(hi.Reason)
		}
		return failed
	case hooks.DecisionAllow:
		result := sty.Tool.HookOK.Render(okMessage)
		if hi.InputRewrite {
			result += " " + sty.Tool.HookRewrote.Render(rewroteMessage)
		}
		return result
	default:
		result := sty.Tool.HookOK.Render(okMessage)
		if hi.InputRewrite {
			result += " " + sty.Tool.HookRewrote.Render(rewroteMessage)
		}
		return result
	}
}

// getDigits returns the number of digits in a number.
func getDigits(n int) int {
	if n == 0 {
		return 1
	}
	if n < 0 {
		n = -n
	}
	digits := 0
	for n > 0 {
		n /= 10
		digits++
	}
	return digits
}

// toolOutputDiffContent renders a diff between old and new content in the
// configured layout.
func toolOutputDiffContent(sty *styles.Styles, mode config.DiffMode, file, oldContent, newContent string, width int, expanded bool) string {
	formatter := common.DiffFormatter(sty, mode, width).
		Before(file, oldContent).
		After(file, newContent)

	formatted := formatter.String()
	lines := strings.Split(formatted, "\n")

	// Truncate if needed.
	maxLines := responseContextHeight
	if expanded {
		maxLines = len(lines)
	}

	if len(lines) > maxLines && !expanded {
		truncMsg := sty.Tool.DiffTruncation.
			Width(width).
			Render(hiddenLinesHint(sty, len(lines)-maxLines, false))
		formatted = strings.Join(lines[:maxLines], "\n") + "\n" + truncMsg
	}

	return sty.Tool.Body.Render(formatted)
}

// formatTimeout converts timeout seconds to a duration string (e.g., "30s").
// Returns empty string if timeout is 0.
func formatTimeout(timeout int) string {
	if timeout == 0 {
		return ""
	}
	return fmt.Sprintf("%ds", timeout)
}

// toolOutputEditDiffContent renders a diff with optional failed edits note.
// New results carry the unified diff in the metadata; results persisted
// before it existed are re-computed from the whole-file contents.
func toolOutputEditDiffContent(sty *styles.Styles, mode config.DiffMode, file string, meta tools.EditResponseMetadata, totalEdits, width int, expanded bool) string {
	var formatted string
	if meta.Diff != "" {
		formatted = toolOutputDiffContentFromUnified(sty, mode, meta.Diff, width, expanded)
	} else {
		formatter := common.DiffFormatter(sty, mode, width).
			Before(file, meta.OldContent).
			After(file, meta.NewContent)

		formatted = formatter.String()
	}
	lines := strings.Split(formatted, "\n")

	// Truncate if needed.
	maxLines := responseContextHeight
	if expanded {
		maxLines = len(lines)
	}

	if len(lines) > maxLines && !expanded {
		truncMsg := sty.Tool.DiffTruncation.
			Width(width).
			Render(hiddenLinesHint(sty, len(lines)-maxLines, false))
		// The hint closes the folded block, as it does for every other
		// truncated body.
		formatted = strings.Join(lines[:maxLines], "\n") + "\n" + truncMsg
	}

	// Add failed edits note if any exist.
	if len(meta.EditsFailed) > 0 {
		noteTag := sty.Tool.NoteTag.Render("Note")
		noteMsg := fmt.Sprintf("%d of %d edits succeeded", meta.EditsApplied, totalEdits)
		note := fmt.Sprintf("%s %s", noteTag, sty.Tool.NoteMessage.Render(noteMsg))
		formatted = formatted + "\n\n" + note
	}

	return sty.Tool.Body.Render(formatted)
}

// toolOutputMarkdownContent renders markdown content with optional truncation.
func toolOutputMarkdownContent(sty *styles.Styles, content string, width int, expanded bool) string {
	content = stringext.NormalizeSpace(content)

	renderer := common.QuietMarkdownRenderer(sty, width)
	mu := common.LockMarkdownRenderer(renderer)
	mu.Lock()
	rendered, err := renderer.Render(content)
	mu.Unlock()
	if err != nil {
		return toolOutputPlainContent(sty, content, width, expanded)
	}

	lines := strings.Split(rendered, "\n")
	maxLines := responseContextHeight
	if expanded {
		maxLines = len(lines)
	}

	var out []string
	for i, ln := range lines {
		if i >= maxLines {
			break
		}
		out = append(out, ln)
	}

	if len(lines) > maxLines && !expanded {
		out = append(
			out, sty.Tool.ContentTruncation.
				Width(width).
				Render(hiddenLinesHint(sty, len(lines)-maxLines, false)),
		)
	}

	return sty.Tool.Body.Render(strings.Join(out, "\n"))
}

// DisplayName implements [ToolMessageItem]. It is the one place a call's
// label is decided, so a full renderer's header (through
// [ToolRenderOpts.Name]), a collapsed group's one-liner and the
// clipboard heading cannot drift apart. Both wait forms are labelled by
// what they are doing: the built-in wait tool by its tense, the
// dispatcher's historical wait by its tense and live agent count. Every
// other call is labeled from its wire name by [ToolCallLabel].
func (t *baseToolMessageItem) DisplayName() string {
	if _, ok := t.toolRenderer.(*WaitToolRenderContext); ok {
		return waitToolLabel(t.EffectiveStatus() == ToolStatusRunning)
	}
	if _, ok := t.toolRenderer.(*DispatcherWaitRenderContext); ok {
		waiting := 0
		if t.waitingAgents != nil {
			waiting = t.waitingAgents()
		}
		return waitLabel(t.EffectiveStatus() == ToolStatusRunning, waiting)
	}
	if control, ok := t.toolRenderer.(*AgentControlToolRenderContext); ok {
		return control.label(t.EffectiveStatus() == ToolStatusRunning)
	}
	return ToolCallLabel(t.toolCall)
}

// ToolCallLabel maps a call's wire name to its label. A transcript item
// is labeled through [baseToolMessageItem.DisplayName], which falls back
// to this; a bare call with no item behind it, such as a subagent's
// current step in the task strip, is labeled here directly. The lsp tool
// folds several actions into one wire name; the label follows the action
// it carries.
func ToolCallLabel(tc message.ToolCall) string {
	if name := lspDisplayName(tc); name != "" {
		return name
	}
	if spec, ok := toolSpecs[tc.Name]; ok && spec.label != "" {
		return spec.label
	}
	if server, tool, ok := mcpCall(tc); ok {
		return server + " -> " + tool
	}
	return humanizedToolName(tc.Name)
}

// lspDisplayName labels an lsp call by its action, reading the same
// field the renderer dispatch in lspToolRenderer.pick reads, so a call
// renders and summarizes under one name. Empty when tc is not an lsp
// call.
func lspDisplayName(tc message.ToolCall) string {
	if tc.Name != tools.LSPToolName {
		return ""
	}
	switch lspAction(tc) {
	case tools.LSPActionReferences:
		return "Find References"
	case tools.LSPActionDefinition:
		return "Find Definition"
	case tools.LSPActionRename:
		return "Rename Symbol"
	case tools.LSPActionReplaceSymbol:
		return "Replace Symbol"
	case tools.LSPActionCallHierarchy:
		return "Call Hierarchy"
	case tools.LSPActionSymbols:
		return "List Symbols"
	case tools.LSPActionRestart:
		return "Restart LSP"
	default:
		return "Diagnostics"
	}
}

// lspAction reads the action an lsp call dispatches. Unparsable input
// falls through to the diagnostics default in both consumers.
func lspAction(tc message.ToolCall) tools.LSPAction {
	var params struct {
		Action tools.LSPAction `json:"action"`
	}
	_ = json.Unmarshal([]byte(tc.Input), &params)
	return params.Action
}
