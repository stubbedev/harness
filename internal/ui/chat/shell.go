package chat

import (
	"fmt"
	"image/color"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/ui/anim"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// shellSeq provides unique IDs for ShellItems even when the same
// command is run multiple times.
var shellSeq atomic.Int64

const (
	shellMaxCollapsedLines = 10
	shellHScrollStep       = 5
)

// shellOutput is everything a shell command has written, in the form the
// transcript draws it: every finished line remapped, stripped of cursor
// control and measured once, plus the line still being written. Appending
// a chunk processes only the lines it completes, so an animation tick on a
// pending item costs its visible window rather than all output so far.
type shellOutput struct {
	palette [16]color.Color

	// lines holds the finished lines in order. A line stops changing once
	// its newline arrives: the stream's trailing whitespace and bare resets
	// are trimmed off its last line only, so nothing in front of it can
	// move again.
	lines []string

	// maxW is the widest finished line, in cells; width adds the line still
	// being written. Horizontal scrolling clamps against it, so it grows as
	// output arrives instead of being remeasured per render.
	maxW  int
	width int

	// blankRun counts the finished lines at the end of lines that trim away
	// to nothing, and lastTrimmed is the processed form of the line in front
	// of them: together they name the line the output ends on.
	blankRun    int
	lastTrimmed string

	// tail accumulates the bytes since the last newline, so only a partial
	// line is ever reprocessed. tailLine is its processed form and tailBlank
	// reports that it trims away to nothing and so adds no line.
	tail      strings.Builder
	tailLine  string
	tailBlank bool

	// processed counts the bytes fed through append since the last reset,
	// so a test can tell an incremental update from a full rebuild.
	processed int

	// The window the item draws: lines[lo:hi] and then last, with hidden
	// counting the lines the collapsed fold leaves out. reshape fills these
	// and is the only writer.
	lo, hi int
	last   string
	count  int
	hidden int
}

// ShellItem renders a bang-mode shell command result in the chat with a
// vertical bar on the left and plain-text output.
type ShellItem struct {
	*list.Versioned
	*highlightableMessageItem
	*cachedMessageItem
	*focusableMessageItem

	id      string
	command string
	// output is the raw stream, kept for the copy path; out is the same
	// stream processed for drawing. snapshot is the last full stream
	// snapshot setOutputSnapshot was handed, so a later snapshot that only
	// extends it can reuse the append path.
	output   strings.Builder
	out      shellOutput
	snapshot string
	exitCode int
	// failed marks a command that could not be run at all, so it has no
	// exit code to show.
	failed          bool
	expandedContent bool
	xOffset         int
	maxLineWidth    int // refreshed by RawRender from out.width, clamps xOffset
	sty             *styles.Styles
	pending         bool
	anim            *anim.Anim
}

var (
	_ Expandable         = (*ShellItem)(nil)
	_ list.Highlightable = (*ShellItem)(nil)
	_ KeyEventHandler    = (*ShellItem)(nil)
	_ Animatable         = (*ShellItem)(nil)
)

// NewShellItem creates a new ShellItem for displaying bang-mode results.
func NewShellItem(sty *styles.Styles, command, output string, exitCode int) MessageItem {
	v := list.NewVersioned()
	s := &ShellItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        newCachedMessageItem(v),
		focusableMessageItem:     newFocusableMessageItem(v),
		id:                       fmt.Sprintf("shell-%d-%s", shellSeq.Add(1), command),
		command:                  command,
		out:                      shellOutput{palette: sty.ANSI},
		exitCode:                 exitCode,
		sty:                      sty,
	}
	s.replaceOutput(output)
	return s
}

// NewPendingShellItem creates a ShellItem in a pending/running state that
// displays a spinner until Complete is called with the results.
func NewPendingShellItem(sty *styles.Styles, display styles.Display, command string) *ShellItem {
	v := list.NewVersioned()
	id := fmt.Sprintf("shell-%d-%s", shellSeq.Add(1), command)
	s := &ShellItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        newCachedMessageItem(v),
		focusableMessageItem:     newFocusableMessageItem(v),
		id:                       id,
		command:                  command,
		out:                      shellOutput{palette: sty.ANSI},
		sty:                      sty,
		pending:                  true,
	}
	s.anim = anim.New(anim.Settings{
		ID:         id,
		Label:      "Running",
		Glyphs:     display.Glyphs(),
		GradColorA: sty.WorkingGradFromColor,
		GradColorB: sty.WorkingGradToColor,
		LabelColor: sty.WorkingLabelColor,
	})
	return s
}

// Complete transitions a pending ShellItem to a finished state with output.
func (s *ShellItem) Complete(output string, exitCode int) {
	s.replaceOutput(output)
	s.exitCode = exitCode
	s.pending = false
	s.Bump()
}

// Fail transitions a pending ShellItem to a finished state for a command
// that could not be run, showing why in place of its output.
func (s *ShellItem) Fail(reason string) {
	s.replaceOutput(reason)
	s.failed = true
	s.pending = false
	s.Bump()
}

// outcome is how a finished command ended, for its header: "failed to
// run", "exit N", or empty for a pending command or a clean exit.
func (s *ShellItem) outcome() string {
	switch {
	case s.pending:
		return ""
	case s.failed:
		return "failed to run"
	case s.exitCode != 0:
		return fmt.Sprintf("exit %d", s.exitCode)
	default:
		return ""
	}
}

// AppendOutput appends incremental output to a pending ShellItem.
func (s *ShellItem) AppendOutput(chunk string) {
	if !s.pending {
		return
	}
	s.output.WriteString(chunk)
	s.out.append(chunk)
	s.Bump()
}

func (s *ShellItem) replaceOutput(output string) {
	s.output.Reset()
	s.output.Grow(len(output))
	s.output.WriteString(output)
	s.out.reset()
	s.out.append(output)
	s.snapshot = output
}

// setOutputSnapshot makes the item's output match a full stream snapshot.
// Snapshots arrive line-aligned and usually only extend the previous one, so
// when the new snapshot is the old one plus a suffix that starts on a line
// boundary, only the suffix is processed through the append path. Any other
// change - a redrawn line, a shrunk or rotated window, a mid-line split -
// falls back to a full rebuild, so the rendered output is always identical to
// reprocessing the whole snapshot.
func (s *ShellItem) setOutputSnapshot(snapshot string) {
	if snapshot == s.snapshot {
		return
	}
	if strings.HasSuffix(s.snapshot, "\n") && strings.HasPrefix(snapshot, s.snapshot) {
		suffix := snapshot[len(s.snapshot):]
		s.output.WriteString(suffix)
		s.out.append(suffix)
		s.snapshot = snapshot
		return
	}
	s.replaceOutput(snapshot)
}

func (s *ShellItem) ID() string          { return s.id }
func (s *ShellItem) FilterValue() string { return s.command }
func (s *ShellItem) Finished() bool      { return !s.pending }

// Spinning implements [Animatable].
func (s *ShellItem) Spinning() bool {
	return s.pending
}

// Advance advances the spinner animation for pending shell items.
func (s *ShellItem) Advance() bool {
	if !s.pending || !s.anim.Advance() {
		return false
	}
	s.Bump()
	return true
}

func (s *ShellItem) Render(width int) string {
	// Selection columns are content space, like every other item's: the
	// highlight runs over the unprefixed content at the content width, and
	// the bar goes on afterwards. Prefixing first would apply the chrome
	// offset a second time and paint the selection two columns off.
	contentWidth := messageContentWidth(width)
	content := s.RawRender(width)
	highlighted := s.renderHighlighted(content, contentWidth, lipgloss.Height(content))

	var prefix string
	if s.focused {
		prefix = s.sty.Messages.ShellBarFocused.Render()
	} else {
		prefix = s.sty.Messages.ShellBarBlurred.Render()
	}
	return prefixLines(highlighted, prefix)
}

// HandleMouseClick implements MouseClickable so clicks select this item.
func (s *ShellItem) HandleMouseClick(btn ansi.MouseButton, x, y int) bool {
	return btn == ansi.MouseLeft
}

// HandleKeyEvent implements KeyEventHandler for copy and horizontal scrolling.
func (s *ShellItem) HandleKeyEvent(msg tea.KeyMsg, keys ItemKeymap) (bool, tea.Cmd) {
	if keys.MatchesCopy(msg) {
		return true, common.CopyToClipboard(s.copyText(), copyToastMessage)
	}
	if keys.MatchesScrollLeft(msg) {
		if s.xOffset > 0 {
			s.xOffset = max(0, s.xOffset-shellHScrollStep)
			s.Bump()
			return true, nil
		}
	}
	if keys.MatchesScrollRight(msg) {
		s.xOffset = min(s.xOffset+shellHScrollStep, s.maxLineWidth)
		s.Bump()
		return true, nil
	}
	return false, nil
}

// ScrollHorizontal adjusts the horizontal scroll offset by delta columns,
// clamped to what the visible window can scroll: with nothing wider than
// the content, the offset stays at zero.
func (s *ShellItem) ScrollHorizontal(delta int) {
	s.xOffset = min(max(0, s.xOffset+delta), s.maxLineWidth)
	s.Bump()
}

// ToggleExpanded implements [Expandable]: it flips the output between
// its truncated and full form.
func (s *ShellItem) ToggleExpanded() bool {
	s.SetExpansionLevel(expansionLevel(!s.expandedContent))
	return s.expandedContent
}

// ExpansionLevel implements [Expandable]: 1 while the full output shows.
func (s *ShellItem) ExpansionLevel() uint8 {
	return expansionLevel(s.expandedContent)
}

// SetExpansionLevel implements [Expandable].
func (s *ShellItem) SetExpansionLevel(level uint8) {
	if applyExpansionLevel(&s.expandedContent, level) {
		s.Bump()
	}
}

func (s *ShellItem) RawRender(width int) string {
	contentWidth := messageContentWidth(width)

	cmd := strings.ReplaceAll(s.command, "\n", " ")
	cmd = strings.ReplaceAll(cmd, "\t", "    ")

	var prompt string
	if s.focused {
		prompt = s.sty.Messages.ShellPrompt.Render("$")
	} else {
		prompt = s.sty.Messages.ShellPromptBlurred.Render("$")
	}

	var exitSuffix string
	if outcome := s.outcome(); outcome != "" {
		exitSuffix = " " + s.sty.Messages.ShellExitCode.Render("("+outcome+")")
	}

	// Truncate the command so the header, prompt and exit suffix
	// included, stays within the content width.
	budget := contentWidth - ansi.StringWidth(prompt) - 1 - lipgloss.Width(exitSuffix)
	cmd = ansi.Truncate(cmd, max(budget, 0), s.sty.Display.Marks().Truncation)
	header := prompt + " " + s.sty.Messages.ShellCommand.Render(cmd) + exitSuffix

	if s.pending && s.output.Len() == 0 {
		// Nothing streamed yet: show the spinner under the header.
		return header + "\n" + s.anim.Render()
	}

	body, closed := s.outputBody(contentWidth)
	if body == "" {
		return header
	}
	if closed {
		// The settled fold ends with its own notice, whose newline the
		// header must not trim.
		return header + "\n" + body
	}

	result := header + "\n" + strings.TrimRight(body, "\n")

	// While streaming, keep the spinner pinned below the latest output.
	if s.pending {
		result += "\n" + s.anim.Render()
	}

	return result
}

// OutputBody renders the visible output window without the prompt header,
// for a live view that draws its own header. width is the content width the
// window gets, which is what a tool body is handed. The window is tail-first
// while the stream runs, exactly as RawRender draws it.
func (s *ShellItem) OutputBody(width int) string {
	body, _ := s.outputBody(width)
	return strings.TrimRight(body, "\n")
}

// outputBody builds the output window, and reports whether the settled
// truncation notice closed it (so the caller must keep its trailing
// newline rather than trimming it).
func (s *ShellItem) outputBody(contentWidth int) (string, bool) {
	s.out.reshape(s.expandedContent, s.pending)
	s.maxLineWidth = max(0, s.out.width-contentWidth)
	if s.out.count == 0 {
		return "", false
	}

	var body strings.Builder

	// When streaming, hidden lines are above the visible tail, so show
	// the notice before the output.
	if s.out.hidden > 0 && s.pending {
		body.WriteString(s.sty.Messages.ShellTruncation.Render(hiddenLinesHint(s.sty, s.out.hidden, true)))
		body.WriteString("\n")
	}

	for i := s.out.lo; i < s.out.hi; i++ {
		body.WriteString(s.outputLine(s.out.lines[i], contentWidth))
	}
	body.WriteString(s.outputLine(s.out.last, contentWidth))

	// When finished, hidden lines are below, so show the notice after.
	if s.out.hidden > 0 && !s.pending {
		body.WriteString(s.sty.Messages.ShellTruncation.Render(hiddenLinesHint(s.sty, s.out.hidden, false)))
		return body.String(), true
	}
	return body.String(), false
}

// outputLine renders one processed line: scrolled by xOffset, truncated to
// the content width, and styled as output, newline included.
func (s *ShellItem) outputLine(ln string, contentWidth int) string {
	scrolled := ansi.GraphemeWidth.Cut(ln, s.xOffset, len(ln))
	mark := s.sty.Display.Marks().Truncation
	truncated := ansi.Truncate(scrolled, contentWidth, mark)
	if s.xOffset > 0 && strings.TrimSpace(truncated) != "" {
		truncated = mark + truncated
	}
	return s.sty.Messages.ShellOutput.Render(truncated) + "\n"
}

// reset drops the output and starts an empty stream.
func (o *shellOutput) reset() {
	o.lines = o.lines[:0]
	o.maxW, o.width = 0, 0
	o.blankRun, o.lastTrimmed = 0, ""
	o.tail.Reset()
	o.tailLine, o.tailBlank = "", true
	o.lo, o.hi, o.last, o.count, o.hidden = 0, 0, "", 0, 0
	o.processed = 0
}

// append writes a chunk of output, processing only the lines it completes
// and keeping the rest as the partial last line.
func (o *shellOutput) append(chunk string) {
	o.processed += len(chunk)
	for {
		i := strings.IndexByte(chunk, '\n')
		if i < 0 {
			o.tail.WriteString(chunk)
			return
		}
		if o.tail.Len() == 0 {
			o.finish(chunk[:i])
		} else {
			o.finish(o.tail.String() + chunk[:i])
			o.tail.Reset()
		}
		chunk = chunk[i+1:]
	}
}

// finish processes one completed line and folds it into the running totals.
func (o *shellOutput) finish(raw string) {
	o.lines = append(o.lines, o.process(raw))
	if trimmed := trimShellTail(raw); trimmed != "" {
		o.blankRun = 0
		o.lastTrimmed = o.process(trimmed)
		o.maxW = max(o.maxW, ansi.StringWidth(o.lastTrimmed))
	} else {
		o.blankRun++
	}
}

// process turns one raw line into the cells the transcript paints: cursor
// control goes first, then ANSI 16-color codes are remapped onto legible
// Charmtone colors so dark terminal defaults don't render illegibly on
// Harness's background. Lines are processed one at a time, so an escape
// sequence broken across a newline is not carried over to the next line;
// no terminal would honour such a sequence either.
func (o *shellOutput) process(raw string) string {
	return common.RemapANSI16(common.StripCursorControl(raw), o.palette)
}

// reshape recomputes the window the item draws. It is the one place the
// fold and the streaming tail turn into a line range, and it runs per
// render over constant state: the widest line and the stream's last line
// travel with the output, so nothing here rescans it.
func (o *shellOutput) reshape(expanded, streaming bool) {
	o.tailLine, o.tailBlank = "", true
	if o.tail.Len() > 0 {
		if trimmed := trimShellTail(o.tail.String()); trimmed != "" {
			o.tailLine, o.tailBlank = o.process(trimmed), false
		}
	}

	o.count = len(o.lines)
	last := o.lastTrimmed
	if !o.tailBlank {
		// A line still being written sits behind the finished ones, so
		// trailing blank lines are interior lines and stay.
		o.count++
		last = o.tailLine
	} else {
		o.count -= o.blankRun
	}
	if o.count == 0 {
		o.lo, o.hi, o.last, o.hidden = 0, 0, "", 0
		return
	}

	// While streaming the fold hides what scrolled past above; once the
	// command settles it hides the rest below.
	start, end := 0, o.count-1
	o.hidden = 0
	if !expanded && o.count > shellMaxCollapsedLines {
		o.hidden = o.count - shellMaxCollapsedLines
		if streaming {
			start = o.count - shellMaxCollapsedLines
		} else {
			end = shellMaxCollapsedLines - 1
		}
	}
	o.lo, o.hi = start, end
	if end == o.count-1 {
		o.last = last
	} else {
		// The window stops short of the end, so its final line keeps the
		// padding the stream's own last line would have had trimmed.
		o.last = o.lines[end]
	}

	// Horizontal scrolling clamps against what is on screen: a fold must
	// not let the offset reach lines it hides. Expanded, the window is the
	// whole stream, so the running measure is already exact.
	if expanded {
		o.width = max(o.maxW, ansi.StringWidth(o.tailLine))
	} else {
		lo, hi := min(o.lo, len(o.lines)), min(o.hi+1, len(o.lines))
		o.width = windowWidth(o.lines[lo:hi], o.last, o.tailLine)
	}
}

// windowWidth is the widest line of the visible window.
func windowWidth(lines []string, last, tail string) int {
	w := max(ansi.StringWidth(last), ansi.StringWidth(tail))
	for _, ln := range lines {
		w = max(w, ansi.StringWidth(ln))
	}
	return w
}

// trimShellTail removes the trailing whitespace and bare ANSI resets a
// program leaves after its last line of output. Programs like `task` emit
// "\x1b[0m\n" after the content, so trimming only "\n" would miss them:
// the reset bytes sit between the content and the newline.
func trimShellTail(s string) string {
	for {
		trimmed := strings.TrimRight(s, " \t\r\n")
		trimmed = strings.TrimSuffix(trimmed, "\x1b[0m")
		if trimmed == s {
			return s
		}
		s = trimmed
	}
}

// copyText is the clipboard form of a bang command: one shell
// interaction, so one fenced block holding the prompt line and the
// output as it ran, with the terminal's styling stripped.
func (s *ShellItem) copyText() string {
	header := "$ " + s.command
	// The exit code is on screen next to the command, so it belongs in
	// the copy too: a failing run is the one worth pasting somewhere.
	if outcome := s.outcome(); outcome != "" {
		header += " (" + outcome + ")"
	}
	return copyFence("console", header+"\n"+ansi.Strip(s.output.String()))
}
