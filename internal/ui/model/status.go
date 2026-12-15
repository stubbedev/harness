package model

import (
	"fmt"
	"hash/fnv"
	"image"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/util"
)

// DefaultStatusTTL is the default time-to-live for status messages.
const DefaultStatusTTL = 5 * time.Second

// errorLaneMaxRows caps the sticky lane. An error is shown in full up to
// this many rows - the old one-line truncation is what made a failure
// unreadable - and its tail is elided past that, so a stack trace cannot
// take the transcript's rows on a short terminal.
const errorLaneMaxRows = 6

// statusLane is the band of the status bar a message occupies.
type statusLane int

const (
	// laneToast is the transient band: it borrows the hint row, so a
	// passing note never costs the transcript a row.
	laneToast statusLane = iota
	// laneError is the sticky band above the hint row. It has no TTL
	// and is drawn in full, so the last failure stays readable until
	// it is dismissed or the next turn succeeds.
	laneError
)

// laneFor is the single rule that decides where a message goes: severity
// picks the lane. Every setter and the draw path read it, so "which lane"
// is answered once instead of by a chain of type tests.
func laneFor(msg util.InfoMsg) statusLane {
	if msg.IsError() {
		return laneError
	}
	return laneToast
}

// Status is the status bar and help model.
type Status struct {
	com    *common.Common
	help   help.Model
	helpKm help.KeyMap
	// msg is the transient lane's message and err the sticky error
	// lane's; the lane is decided when the message is set, so drawing
	// only places them.
	msg util.InfoMsg
	err util.InfoMsg
	// gen is the generation of the toast showing: it advances with
	// every SetInfoMsg for that lane, so a clear armed for an earlier
	// message can be recognised as stale (see ExpireInfoMsg).
	gen uint64

	// helpRendered memoizes the keymap's help block: the help line with
	// the wrapper style applied. Draw runs on every frame, and help.View
	// plus that styling ran on each one; the block is rebuilt only when
	// an input to it changed, and every input lives in helpKey.
	helpRendered string
	helpRows     int
	helpKey      statusHelpKey
	helpSet      bool

	// The decoded form of each block, so a frame that changed nothing
	// blits cells instead of re-parsing ANSI. See drawBlock.
	helpDraw  drawCache
	errorDraw drawCache
	toastDraw drawCache

	// toastLine and errorLine memoize each lane's rendered rows on the
	// message, the width and the lane's styles, so a steady frame does
	// no string work at all (see infoLineKey).
	toastLine infoLine
	errorLine infoLine
}

// statusHelpKey identifies the rendered help line. Width is the draw
// area's width (the wrapper pads to it) and helpWidth the help model's
// truncation width (SetWidth); showAll picks the short or full view;
// binds hashes the live keymap's bindings, which track mode, focus,
// dialogs and open panels; styles fingerprints the styles the line is
// rendered through, so a theme change re-renders it.
type statusHelpKey struct {
	width     int
	helpWidth int
	showAll   bool
	binds     uint64
	styles    uint64
}

// infoLine is one lane's rendered rows.
type infoLine struct {
	key infoLineKey
	// text is the rendered block: rows lines, the first carrying the
	// indicator and every row padded to the lane's width.
	text string
	rows int
	set  bool
	// renders counts rebuilds. A steady frame must not move it, which
	// is what keeps "the message is formatted once" testable.
	renders uint64
}

// infoLineKey is everything a lane's row depends on: the message, the
// width it is wrapped and padded to, the severity (which picks the
// colour inside the lane) and a fingerprint of the styles, so a theme
// switch is not served the old colours.
type infoLineKey struct {
	lane  statusLane
	typ   util.InfoType
	msg   string
	width int
	style uint64
}

// NewStatus creates a new status bar and help model.
func NewStatus(com *common.Common, km help.KeyMap) *Status {
	s := new(Status)
	s.com = com
	s.help = help.New()
	s.help.Styles = com.Styles.Help
	s.helpKm = km
	return s
}

// SetInfoMsg sets the status info message in the lane its severity picks,
// stamped with the next generation so a clear armed for an earlier
// message cannot wipe it.
func (s *Status) SetInfoMsg(msg util.InfoMsg) {
	if laneFor(msg) == laneError {
		s.SetError(msg)
		return
	}
	s.gen++
	s.msg = msg
}

// ShowInfoMsg sets the status info message and returns the command that
// clears it after its TTL (DefaultStatusTTL when it carries none). The
// clear is stamped with the message's own generation: a message posted
// after it keeps the full TTL it was given.
//
// An error arms no clear: it takes the sticky lane, where nothing but a
// dismissal or a successful turn removes it.
func (s *Status) ShowInfoMsg(msg util.InfoMsg) tea.Cmd {
	if laneFor(msg) == laneError {
		s.SetError(msg)
		return nil
	}
	if msg.TTL <= 0 {
		msg.TTL = DefaultStatusTTL
	}
	s.SetInfoMsg(msg)
	return clearInfoMsgCmd(msg.TTL, s.gen)
}

// ClearInfoMsg clears the transient status message. The sticky error is
// not a transient message and survives it.
func (s *Status) ClearInfoMsg() {
	s.msg = util.InfoMsg{}
}

// ExpireInfoMsg clears the message posted with the given generation and
// leaves a newer one alone: every toast's tick is stamped with the
// message it was armed for, so a fast succession of messages each keeps
// its own lifetime instead of the first one's tick cutting the rest
// short.
func (s *Status) ExpireInfoMsg(generation uint64) {
	if generation == s.gen {
		s.ClearInfoMsg()
	}
}

// SetError pins an error in the sticky lane. It carries no TTL and no
// generation: only DismissError, the next prompt or the next successful
// turn removes it, which is what makes the last failure recoverable
// instead of lost.
func (s *Status) SetError(msg util.InfoMsg) {
	msg.Type = util.InfoTypeError
	msg.TTL = 0
	s.err = msg
}

// ClearError drops the sticky error.
func (s *Status) ClearError() {
	s.err = util.InfoMsg{}
}

// DismissError drops the sticky error and reports whether there was one,
// so the dismiss key falls through to its other meanings when the slot is
// already empty.
func (s *Status) DismissError() bool {
	had := !s.err.IsEmpty()
	s.ClearError()
	return had
}

// HasError reports whether the sticky lane holds an error.
func (s *Status) HasError() bool {
	return !s.err.IsEmpty()
}

// ExtraRows is the rows the sticky lane needs above the hint row at the
// given draw width, zero when no error is showing. The layout reserves
// them, so the lane can neither be drawn over the transcript nor squeeze
// the hints off the screen.
func (s *Status) ExtraRows(width int) int {
	return s.laneLine(laneError, s.err, width).rows
}

// SetWidth sets the width of the status bar and help view.
func (s *Status) SetWidth(width int) {
	helpStyle := s.com.Styles.Status.Help
	horizontalPadding := helpStyle.GetPaddingLeft() + helpStyle.GetPaddingRight()
	s.help.SetWidth(width - horizontalPadding)
}

// ShowingAll returns whether the full help view is shown.
func (s *Status) ShowingAll() bool {
	return s.help.ShowAll
}

// ToggleHelp toggles the full help view.
func (s *Status) ToggleHelp() {
	s.help.ShowAll = !s.help.ShowAll
}

// Draw draws the status bar onto the screen.
//
// The help is anchored at the bottom of the area so the hints always hug
// the terminal's last row. Each lane then draws where its row belongs:
// the sticky error keeps the rows above the hints, and the toast borrows
// the hint row. Both show at once, so a passing note cannot hide an error
// and an error cannot push a note away.
func (s *Status) Draw(scr uv.Screen, area uv.Rectangle) {
	width := area.Dx()
	helpBlock, helpRows := s.helpBlock(width)
	s.drawBlock(scr, bottomRect(area, helpRows), helpBlock, &s.helpDraw)

	// A block taller than its rect is clipped by the draw itself, so a
	// terminal too short for the reserved rows loses the error's tail
	// rather than the hints.
	if errLine := s.laneLine(laneError, s.err, width); errLine.rows > 0 {
		s.drawBlock(scr, bottomRect(area, helpRows+errLine.rows), errLine.text, &s.errorDraw)
	}
	if toast := s.laneLine(laneToast, s.msg, width); toast.rows > 0 {
		s.drawBlock(scr, bottomRect(area, 1), toast.text, &s.toastDraw)
	}
}

// drawBlock draws a block whose text is unchanged on most frames. Decoding
// its ANSI is the expensive half of drawing it, so the decoded form is kept
// per block and blitted until the text changes; a screen that reports no
// width method takes the plain path.
func (s *Status) drawBlock(scr uv.Screen, area uv.Rectangle, text string, cache *drawCache) {
	method, ok := scr.WidthMethod().(ansi.Method)
	if !ok {
		uv.NewStyledString(text).Draw(scr, area)
		return
	}
	cache.decode(text, method)
	drawCachedBuffer(scr, area, cache.buf)
}

// helpBlock returns the hint block and its height, rendered once per change
// of width, bindings or theme: the wrapper style re-measures every line it
// is handed, so rendering it on every frame was the bulk of drawing the
// status bar.
func (s *Status) helpBlock(width int) (string, int) {
	key := statusHelpKey{
		width:     width,
		helpWidth: s.help.Width(),
		showAll:   s.help.ShowAll,
		binds:     s.bindsToken(),
		styles:    s.stylesToken(),
	}
	if !s.helpSet || s.helpKey != key {
		s.helpRendered = s.com.Styles.Status.Help.Render(s.help.View(s.helpKm))
		s.helpRows = lipgloss.Height(s.helpRendered)
		s.helpKey = key
		s.helpSet = true
	}
	return s.helpRendered, s.helpRows
}

// laneLine returns a lane's rendered rows for the given message, memoized
// on everything they depend on (see infoLineKey). Draw calls this every
// frame; only a changed input rebuilds the line.
func (s *Status) laneLine(lane statusLane, msg util.InfoMsg, width int) infoLine {
	if msg.IsEmpty() || width <= 0 {
		return infoLine{}
	}
	cache, render := &s.toastLine, s.renderToast
	if lane == laneError {
		cache, render = &s.errorLine, s.renderError
	}
	key := infoLineKey{
		lane:  lane,
		typ:   msg.Type,
		msg:   msg.Msg,
		width: width,
		style: s.laneStyleToken(lane, msg.Type),
	}
	if cache.set && cache.key == key {
		return *cache
	}
	line := render(msg, width)
	line.key = key
	line.set = true
	line.renders = cache.renders + 1
	*cache = line
	return line
}

// renderToast renders the transient lane: one row, flattened and
// truncated to the width, drawn over the hint row.
func (s *Status) renderToast(msg util.InfoMsg, width int) infoLine {
	indStyle, msgStyle := s.laneStyles(laneToast, msg.Type)
	ind := indStyle.String()
	avail := max(0, width-lipgloss.Width(ind)-messagePadding(msgStyle))
	text := ansi.Truncate(strings.Join(strings.Split(msg.Msg, "\n"), " "), avail, s.com.Styles.Display.Marks().Truncation)
	return infoLine{text: ind + msgStyle.Render(padLine(text, avail)), rows: 1}
}

// renderError renders the sticky lane: the message wrapped to the width
// and indented under its indicator, so the whole failure is readable
// instead of the first line of it.
func (s *Status) renderError(msg util.InfoMsg, width int) infoLine {
	indStyle, msgStyle := s.laneStyles(laneError, msg.Type)
	ind := indStyle.String()
	indWidth := lipgloss.Width(ind)
	avail := max(1, width-indWidth-messagePadding(msgStyle))

	lines := strings.Split(ansi.Wrap(strings.TrimRight(msg.Msg, "\n"), avail, ""), "\n")
	if len(lines) > errorLaneMaxRows {
		mark := s.com.Styles.Display.Marks().Truncation
		lines = lines[:errorLaneMaxRows]
		tail := lines[len(lines)-1]
		lines[len(lines)-1] = ansi.Truncate(tail, max(0, avail-ansi.StringWidth(mark)), "") + mark
	}

	var b strings.Builder
	for i, line := range lines {
		if i == 0 {
			b.WriteString(ind)
		} else {
			b.WriteString("\n")
			b.WriteString(strings.Repeat(" ", indWidth))
		}
		b.WriteString(msgStyle.Render(padLine(line, avail)))
	}
	return infoLine{text: b.String(), rows: len(lines)}
}

// laneStyles returns the indicator and message styles a lane draws with.
// The lane picks the surface, the severity the colour inside it: an error
// is always the error style, a toast keeps its own type's.
func (s *Status) laneStyles(lane statusLane, t util.InfoType) (indStyle, msgStyle lipgloss.Style) {
	st := s.com.Styles.Status
	if lane == laneError {
		return st.ErrorIndicator, st.ErrorMessage
	}
	switch t {
	case util.InfoTypeWarn:
		return st.WarnIndicator, st.WarnMessage
	case util.InfoTypeUpdate:
		return st.UpdateIndicator, st.UpdateMessage
	case util.InfoTypeSuccess:
		return st.SuccessIndicator, st.SuccessMessage
	default:
		return st.InfoIndicator, st.InfoMessage
	}
}

// laneStyleToken fingerprints the styles a lane renders through, so a
// theme switch rebuilds the memoized rows instead of serving the old
// colours.
func (s *Status) laneStyleToken(lane statusLane, t util.InfoType) uint64 {
	indStyle, msgStyle := s.laneStyles(lane, t)
	h := fnv.New64a()
	fmt.Fprint(h,
		indStyle.GetForeground(), indStyle.GetBackground(),
		indStyle.GetPaddingLeft(), indStyle.GetPaddingRight(),
		msgStyle.GetForeground(), msgStyle.GetBackground(),
		msgStyle.GetPaddingLeft(), msgStyle.GetPaddingRight())
	return h.Sum64()
}

// bindsToken folds the live keymap's hint state into one number: every
// binding's enabled flag, key and description, in the order help.View
// renders them (full help's groups separated by a marker). A hint
// change — mode, focus, a dialog or panel opening, a rebind — moves
// the token.
func (s *Status) bindsToken() uint64 {
	h := fnv.New64a()
	hashGroup := func(bindings []key.Binding) {
		for _, b := range bindings {
			hlp := b.Help()
			h.Write([]byte{enabledBit(b)})
			h.Write([]byte(hlp.Key))
			h.Write([]byte{0})
			h.Write([]byte(hlp.Desc))
			h.Write([]byte{0})
		}
		h.Write([]byte{0})
	}
	if s.help.ShowAll {
		for _, group := range s.helpKm.FullHelp() {
			hashGroup(group)
		}
		return h.Sum64()
	}
	hashGroup(s.helpKm.ShortHelp())
	return h.Sum64()
}

// enabledBit returns the byte a binding hashes to for its enabled flag.
func enabledBit(b key.Binding) byte {
	if b.Enabled() {
		return '1'
	}
	return '0'
}

// stylesToken fingerprints the inputs that decide how the help line is
// rendered rather than what it says: the help model's key/desc/
// separator styles, its separator and ellipsis literals, and the
// wrapper style. Themes restyle them together, so a theme switch moves
// the token and the cached line re-renders in the new theme.
func (s *Status) stylesToken() uint64 {
	h := fnv.New64a()
	wrap := s.com.Styles.Status.Help
	sty := s.help.Styles
	fmt.Fprint(h,
		wrap.GetForeground(), wrap.GetBackground(),
		wrap.GetPaddingLeft(), wrap.GetPaddingRight(),
		s.help.ShortSeparator, s.help.FullSeparator, s.help.Ellipsis,
		sty.Ellipsis.GetForeground(),
		sty.ShortKey.GetForeground(), sty.ShortDesc.GetForeground(),
		sty.ShortSeparator.GetForeground(),
		sty.FullKey.GetForeground(), sty.FullDesc.GetForeground(),
		sty.FullSeparator.GetForeground())
	return h.Sum64()
}

// messagePadding is the horizontal padding a message style adds around
// its text, which the wrap width has to leave room for.
func messagePadding(style lipgloss.Style) int {
	return style.GetPaddingLeft() + style.GetPaddingRight()
}

// padLine pads a rendered line to the lane's width so a row's background
// covers it edge to edge, like the status bar always has.
func padLine(line string, width int) string {
	if w := lipgloss.Width(line); w < width {
		return line + strings.Repeat(" ", width-w)
	}
	return line
}

// bottomRect returns the bottom-most rows of area with the given
// height, clamped to the area itself.
func bottomRect(area uv.Rectangle, height int) uv.Rectangle {
	return image.Rect(area.Min.X, max(area.Min.Y, area.Max.Y-height), area.Max.X, area.Max.Y)
}

// clearInfoMsgCmd returns a command that clears the message stamped with
// the given generation after the given TTL.
func clearInfoMsgCmd(ttl time.Duration, generation uint64) tea.Cmd {
	return tea.Tick(ttl, func(time.Time) tea.Msg {
		return util.ClearStatusMsg{Generation: generation}
	})
}
