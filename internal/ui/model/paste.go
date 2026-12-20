package model

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/dustin/go-humanize"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/common"
)

// inlineAttachmentMsg carries an attachment that rides inline in the
// editor instead of a pill above it. A paste mints a placeholder token
// ("[Image #1]", "[Pasted text #1 +24 lines]") inserted at the cursor
// and stripped again at send, so the prompt reads the way it will be
// answered. An @-mention (file, MCP resource) rides the path or title
// the completion already inserted, keeping it in the sent prompt. In
// both cases deleting the reference deletes the attachment.
type inlineAttachmentMsg struct {
	attachment message.Attachment
	// reference is the editor text a mention rides on. Empty for
	// pastes: their token is minted on arrival.
	reference string
	// lines is the pasted content's line count, shown in a text
	// paste's token; zero omits the suffix.
	lines int
}

// inlineEntry is a stored attachment plus how its reference leaves the
// sent prompt: a paste's token is stripped, a mention's text stays.
type inlineEntry struct {
	attachment message.Attachment
	strip      bool
	image      *draftImage
}

// draftImage is an image attachment on its way to decoded. Entries share
// it by pointer, so a draft parked in another session still sees its
// image arrive.
type draftImage struct {
	source  *common.ImageSource
	decoded *common.InlineImage
}

// insertInlineAttachment stores the attachment against its reference.
// A paste gets a token minted and dropped into the editor at the
// cursor; a mention is stored against the text already inserted.
func (m *UI) insertInlineAttachment(msg inlineAttachmentMsg) {
	if msg.reference != "" {
		m.storeInlineAttachment(msg.reference, inlineEntry{attachment: msg.attachment})
		return
	}
	kind, lines := msg.attachment.RefKind(), 0
	if kind == message.RefKindPaste {
		lines = msg.lines
	}
	token := m.mintPasteToken(kind, lines)
	m.storeInlineAttachment(token, inlineEntry{attachment: msg.attachment, strip: true})

	prevHeight := m.textarea.Height()
	m.textarea.InsertString(token + " ")
	_ = m.handleTextareaHeightChange(prevHeight)
}

func (m *UI) storeInlineAttachment(reference string, entry inlineEntry) {
	if entry.attachment.IsImage() {
		entry.image = m.decodeDraftImage(common.NewImageSource(entry.attachment.FileName, entry.attachment.MimeType, entry.attachment.Content))
	}
	if m.inlineAttachments == nil {
		m.inlineAttachments = make(map[string]inlineEntry)
	}
	m.inlineAttachments[reference] = entry
}

// mintPasteToken returns the next free inline token for a paste kind:
// the smallest number nothing else in the editor claims, so numbers
// stay short and stable across the editor's life. The format is the
// shared FormatRef, the one the transcript tags are minted with.
func (m *UI) mintPasteToken(kind string, lines int) string {
	for n := 1; ; n++ {
		token := message.FormatRef(kind, n, lines)
		if _, taken := m.inlineAttachments[token]; !taken {
			return token
		}
	}
}

// presentReferences returns the stored references the text still carries,
// in the order they appear in it, so the attachments array follows the
// prompt's own order and the output is stable.
func (m *UI) presentReferences(text string) []string {
	present := make([]string, 0, len(m.inlineAttachments))
	for reference := range m.inlineAttachments {
		if strings.Contains(text, reference) {
			present = append(present, reference)
		}
	}
	sort.Slice(present, func(i, j int) bool {
		return strings.Index(text, present[i]) < strings.Index(text, present[j])
	})
	return present
}

// inlineAttachmentsErr checks the attachments the text still references
// against the limits every prompt is held to, without consuming the
// store, so a draft over them stays in the editor instead of being
// cleared and then refused.
func (m *UI) inlineAttachmentsErr(text string) error {
	present := m.presentReferences(text)
	attachments := make([]message.Attachment, 0, len(present))
	for _, reference := range present {
		attachments = append(attachments, m.inlineAttachments[reference].attachment)
	}
	return message.ValidateAttachments(attachments)
}

// attachmentTooLarge reports whether size bytes exceed the per-attachment
// limit, and the warning that says so, naming the limit.
func attachmentTooLarge(what string, size int64) (string, bool) {
	if size <= message.MaxAttachmentSize {
		return "", false
	}
	return fmt.Sprintf("%s is too big: %s, the limit is %s", what, humanize.IBytes(uint64(size)), humanize.IBytes(message.MaxAttachmentSize)), true
}

// hasInlineAttachments reports whether the text still references an
// attachment, without consuming the store.
func (m *UI) hasInlineAttachments(text string) bool {
	return len(m.presentReferences(text)) > 0
}

// resolveInlineAttachments splits the editor text into its clean prompt
// and the attachments its references still carry, consuming the store:
// a reference the user deleted takes its attachment with it, and a sent
// prompt leaves nothing behind. Paste tokens are replaced together with
// the space that followed their insertion; a mention's text stays in
// the prompt, so the surviving text keeps its shape.
func (m *UI) resolveInlineAttachments(text string) (string, []message.Attachment) {
	if len(m.inlineAttachments) == 0 {
		return text, nil
	}

	present := m.presentReferences(text)

	attachments := make([]message.Attachment, 0, len(present))
	for _, reference := range present {
		entry := m.inlineAttachments[reference]
		attachments = append(attachments, entry.attachment)
		if !entry.strip {
			continue
		}
		// Take the space the insertion added with the token, so the
		// surviving text keeps single spacing; a bare token (cursor
		// edits) falls through to the plain removal.
		text = strings.ReplaceAll(text, reference+" ", "")
		text = strings.ReplaceAll(text, reference, "")
	}
	clear(m.inlineAttachments)
	return strings.TrimSpace(text), attachments
}

// handleDeletionKey is the single interception point of every text
// deletion in the editor: backspace, ctrl+h, delete, ctrl+d, the word
// deletions, ctrl+k and ctrl+u all offer their naive deletion range
// here first. Any paste token the range touches is deleted whole,
// payload included, by deleteAsUnits below instead of the textarea; a
// deletion that touches no token falls through untouched.
func (m *UI) handleDeletionKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	from, to, ok := m.deletionRange(msg)
	if !ok {
		return false, nil
	}
	// Joining the draft costs a copy of it, so it is read only once a
	// deletion is actually happening.
	curValue := m.textarea.Value()
	prevHeight := m.textarea.Height()
	if !m.deleteAsUnits(from, to) {
		return false, nil
	}
	// Mirror the housekeeping the textarea path would have done.
	if m.bangMode {
		if val := m.textarea.Value(); val == "" && curValue != "" {
			m.bangWasEmpty = true
		} else {
			m.bangWasEmpty = false
		}
	}
	m.updateHistoryDraft(curValue)
	return true, m.handleTextareaHeightChange(prevHeight)
}

// deletionRange maps a deletion keystroke to the absolute rune-offset
// range of the editor value it would delete: the single place that
// knows every deletion key's semantics. Deletions over an active
// selection delete the selection; the rest derive from the cursor. ok
// is false for keystrokes that are not deletions or that have nothing
// to delete.
func (m *UI) deletionRange(msg tea.KeyPressMsg) (from, to int, ok bool) {
	ta := m.textarea
	isDeletion := key.Matches(msg, ta.KeyMap.DeleteCharacterBackward) ||
		key.Matches(msg, ta.KeyMap.DeleteCharacterForward) ||
		key.Matches(msg, m.keyMap.Editor.DeleteWordBackward) ||
		key.Matches(msg, ta.KeyMap.DeleteWordForward) ||
		key.Matches(msg, ta.KeyMap.DeleteAfterCursor) ||
		key.Matches(msg, ta.KeyMap.DeleteBeforeCursor)
	if !isDeletion {
		return 0, 0, false
	}
	// Any deletion over an active selection deletes the selection.
	if ta.HasSelection() {
		return m.selectionRange()
	}

	// Only a deletion in progress needs the draft: joining it costs a copy
	// of the whole thing, which every other keystroke would pay.
	value := m.textarea.Value()
	row, col := ta.Line(), ta.Column()
	off := absoluteOffset(value, row, col)
	lineStart := off - col
	lineLen := len([]rune(strings.Split(value, "\n")[row]))

	switch {
	case key.Matches(msg, ta.KeyMap.DeleteCharacterBackward):
		if off == 0 {
			return 0, 0, false
		}
		return off - 1, off, true
	case key.Matches(msg, ta.KeyMap.DeleteCharacterForward):
		if off >= len([]rune(value)) {
			return 0, 0, false
		}
		return off, off + 1, true
	case key.Matches(msg, m.keyMap.Editor.DeleteWordBackward):
		return tokenBehindCursor([]rune(value), off, row)
	case key.Matches(msg, ta.KeyMap.DeleteWordForward):
		return tokenAheadCursor([]rune(value), off, row)
	case key.Matches(msg, ta.KeyMap.DeleteAfterCursor):
		if col >= lineLen {
			return 0, 0, false
		}
		return off, lineStart + lineLen, true
	case key.Matches(msg, ta.KeyMap.DeleteBeforeCursor):
		if col == 0 {
			return 0, 0, false
		}
		return lineStart, off, true
	default:
		return 0, 0, false
	}
}

// tokenBehindCursor and tokenAheadCursor give the word deletions their
// reach: a word deletion takes a paste token when the token is the
// unit at or behind the cursor, with the trailing space its insertion
// added when the cursor sits behind that space. tokenBehindCursor
// keeps [tokenStart, cursor) as the naive range; tokenAheadCursor
// starts at the cursor, which must sit right before the token.
func tokenBehindCursor(value []rune, off, row int) (from, to int, ok bool) {
	start, _, ok := tokenAtCursor(value, off, row, reachInsideOrBehind)
	if !ok {
		return 0, 0, false
	}
	return start, off, true
}

func tokenAheadCursor(value []rune, off, row int) (from, to int, ok bool) {
	start, end, ok := tokenAtCursor(value, off, row, reachAtStart)
	if !ok {
		return 0, 0, false
	}
	return start, end, true
}

type tokenReach uint8

const (
	reachInsideOrBehind tokenReach = iota
	reachAtStart
)

// tokenAtCursor finds the paste token whose unit covers the cursor on
// the cursor's line: the token plus the trailing space its insertion
// added, the same way the send-time resolution strips "token " as one
// piece. reachInsideOrBehind wants the cursor strictly inside the unit;
// reachAtStart wants it exactly on the token's opening bracket.
func tokenAtCursor(value []rune, off, row int, reach tokenReach) (start, end int, ok bool) {
	lineStart := absoluteOffset(string(value), row, 0)
	col := off - lineStart
	line := lineOf(value, row)
	for i, r := range line {
		if r != '[' {
			continue
		}
		close := strings.IndexRune(string(line[i:]), ']')
		if close < 0 {
			continue
		}
		unit := lineStart + i + close + 1
		if unit < len(value) && value[unit] == ' ' {
			unit++
		}
		inside := col > i && col <= unit-lineStart
		atStart := col == i
		taken := inside || (reach == reachAtStart && atStart)
		if taken {
			return lineStart + i, unit, true
		}
	}
	return 0, 0, false
}

// deleteAsUnits is the one deletion applier: the range [from, to) is
// expanded to whole paste tokens it touches and deleted with the
// cursor parked at the expanded range's start. It reports whether a
// token was involved; false hands the deletion back to the textarea.
func (m *UI) deleteAsUnits(from, to int) bool {
	runes := []rune(m.textarea.Value())
	if from < 0 || to > len(runes) || from >= to {
		return false
	}
	lo, hi := from, to
	var tokens []string
	for _, span := range refSpans(runes) {
		if span.start >= hi || span.end <= lo {
			continue
		}
		lo, hi = min(lo, span.start), max(hi, span.end)
		// The space the insertion added is part of the unit when the
		// deletion reaches the token's right edge.
		if hi == span.end && span.end < len(runes) && runes[span.end] == ' ' {
			hi++
		}
		tokens = append(tokens, string(runes[span.start:span.end]))
	}
	if len(tokens) == 0 {
		return false
	}

	newRunes := append(append([]rune{}, runes[:lo]...), runes[hi:]...)
	m.textarea.SetValue(string(newRunes))
	row, col := rowColOfOffset(newRunes, lo)
	for m.textarea.Line() > row {
		m.textarea.CursorUp()
	}
	m.textarea.SetCursorColumn(col)

	for _, token := range tokens {
		delete(m.inlineAttachments, token)
	}
	return true
}

type runeSpan struct {
	start, end int
}

// refSpans finds the reference tokens ("[Image #1]") in runes, in order.
func refSpans(runes []rune) []runeSpan {
	var spans []runeSpan
	for i := 0; i < len(runes); i++ {
		if runes[i] != '[' {
			continue
		}
		close := slices.Index(runes[i:], ']')
		if close < 0 {
			break
		}
		end := i + close + 1
		if _, _, _, ok := message.ParseRef(string(runes[i:end])); !ok {
			continue
		}
		spans = append(spans, runeSpan{start: i, end: end})
		i = end - 1
	}
	return spans
}

type cursorSnap uint8

const (
	snapToStart cursorSnap = iota
	snapToEnd
)

// snapCursorOutOfRef moves a cursor that a movement key left inside a
// reference token to the token's edge, so the token moves as one unit.
func (m *UI) snapCursorOutOfRef(snap cursorSnap) {
	col := m.textarea.Column()
	for _, span := range refSpans(lineOf([]rune(m.textarea.Value()), m.textarea.Line())) {
		if col <= span.start || col >= span.end {
			continue
		}
		if snap == snapToEnd {
			m.textarea.SetCursorColumn(span.end)
		} else {
			m.textarea.SetCursorColumn(span.start)
		}
		return
	}
}

// movementSnap tells how a key that moves the cursor resolves landing
// inside a reference token; ok is false for any other key.
func (m *UI) movementSnap(msg tea.KeyPressMsg) (cursorSnap, bool) {
	km := m.textarea.KeyMap
	switch {
	case key.Matches(msg, km.CharacterForward), key.Matches(msg, km.WordForward):
		return snapToEnd, true
	case key.Matches(msg, km.CharacterBackward), key.Matches(msg, km.WordBackward),
		key.Matches(msg, km.LinePrevious), key.Matches(msg, km.LineNext):
		return snapToStart, true
	default:
		return 0, false
	}
}

// selectionRange gives the active selection as an absolute-offset
// range, oriented low-to-high.
func (m *UI) selectionRange() (from, to int, ok bool) {
	selStart, selEnd, ok := m.textarea.Selection()
	if !ok {
		return 0, 0, false
	}
	value := m.textarea.Value()
	return absoluteOffset(value, selStart.Row, selStart.Col),
		absoluteOffset(value, selEnd.Row, selEnd.Col), true
}

// deleteSelectionAsUnits deletes the active selection through the
// token-unit rule; false hands it to the textarea's own deletion.
func (m *UI) deleteSelectionAsUnits() bool {
	from, to, ok := m.selectionRange()
	if !ok {
		return false
	}
	return m.deleteAsUnits(from, to)
}

// absoluteOffset maps a (row, col) cursor position into the value's
// absolute rune offsets; col is a rune index within the line.
func absoluteOffset(value string, row, col int) int {
	offset := 0
	lines := strings.Split(value, "\n")
	for i := 0; i < row && i < len(lines); i++ {
		offset += len([]rune(lines[i])) + 1
	}
	return offset + col
}

// rowColOfOffset maps an absolute rune offset back to (row, col).
func rowColOfOffset(runes []rune, offset int) (row, col int) {
	lineStart := 0
	for i, r := range runes {
		if r == '\n' {
			if i >= offset {
				break
			}
			row++
			lineStart = i + 1
		}
	}
	return row, offset - lineStart
}

// lineOf returns the row'th line of the value as runes.
func lineOf(value []rune, row int) []rune {
	return []rune(strings.Split(string(value), "\n")[row])
}
