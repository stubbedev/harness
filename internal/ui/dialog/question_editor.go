package dialog

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// questionFillInPlaceholder is the label of the free-form option every
// choice question offers.
const questionFillInPlaceholder = "Something else?"

// questionNoteKey is the notes map key shared by the fill-in option
// and by questions that have no options at all.
const questionNoteKey = "_question"

// newQuestionTextarea creates a configured textarea for question
// input. All question textareas share the same base configuration;
// only placeholder and char limit vary.
func newQuestionTextarea(sty *styles.Styles, placeholder string, charLimit int) textarea.Model {
	ta := textarea.New()
	taStyles := sty.Editor.Textarea
	taStyles.Cursor.Color = sty.Editor.QuestionCursorBar.GetForeground()
	ta.SetStyles(taStyles)
	ta.Placeholder = placeholder
	ta.ShowLineNumbers = false
	ta.CharLimit = charLimit
	ta.MaxWidth = questionMaxWidth
	ta.SetVirtualCursor(false)
	ta.DynamicHeight = true
	ta.MinHeight = 1
	ta.MaxHeight = 3
	ta.SetHeight(1)
	ta.SetPromptFunc(0, func(textarea.PromptInfo) string { return "" })
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithDisabled())
	ta.Blur()
	return ta
}

// questionEditor owns the fill-in textarea, the note editor and the
// notes map shared by every question component.
type questionEditor struct {
	Styles *styles.Styles

	fillIn        textarea.Model
	noteEditor    textarea.Model
	activeNoteKey string // non-empty when a note editor is open
	notes         map[string]string

	keyNote key.Binding
}

// newQuestionEditor creates a questionEditor with configured fill-in
// and note textareas.
func newQuestionEditor(sty *styles.Styles) questionEditor {
	return questionEditor{
		Styles:     sty,
		fillIn:     newQuestionTextarea(sty, questionFillInPlaceholder, 500),
		noteEditor: newQuestionTextarea(sty, "Add a note...", 300),
		notes:      make(map[string]string),
		keyNote:    dialogKeys().Question.Note,
	}
}

// openNote opens the note editor for the given key, pre-populating it
// with any existing note text.
func (e *questionEditor) openNote(noteKey string) tea.Cmd {
	e.activeNoteKey = noteKey
	if existing, ok := e.notes[noteKey]; ok {
		e.noteEditor.SetValue(existing)
	} else {
		e.noteEditor.Reset()
	}
	return e.noteEditor.Focus()
}

// closeNote saves the current note text and closes the editor.
func (e *questionEditor) closeNote(noteKey string) {
	e.activeNoteKey = ""
	val := strings.TrimSpace(e.noteEditor.Value())
	if val != "" {
		e.notes[noteKey] = val
	} else {
		delete(e.notes, noteKey)
	}
	e.noteEditor.Blur()
}

// noteOpen reports whether the note editor is being edited for key.
func (e *questionEditor) noteOpen(noteKey string) bool {
	return e.activeNoteKey == noteKey && e.noteEditor.Focused()
}

// handleNoteTurn hands a key to the open note, reporting whether the
// note took it. A question's key handling calls this first, so an
// open note keeps the close key for itself.
func (e *questionEditor) handleNoteTurn(msg tea.KeyPressMsg, closeKey key.Binding, onClose func()) (keyResult, bool) {
	if e.activeNoteKey == "" || !e.noteEditor.Focused() {
		return keyResult{}, false
	}
	cmd, handled := e.handleNoteKey(msg, closeKey, onClose)
	if !handled {
		return keyResult{}, false
	}
	return consumed(cmd), true
}

// handleNoteKey processes keys when the note editor is focused. It
// returns handled=false for the navigation keys so the caller can move
// the cursor after closing the note. onClose is called for the close
// key so the caller controls what happens next.
func (e *questionEditor) handleNoteKey(msg tea.KeyPressMsg, closeKey key.Binding, onClose func()) (tea.Cmd, bool) {
	switch {
	case key.Matches(msg, closeKey):
		onClose()
		return nil, true
	case key.Matches(msg, dialogKeys().Question.Up), key.Matches(msg, dialogKeys().Question.Down):
		onClose()
		return nil, false
	case key.Matches(msg, dialogKeys().Question.Confirm):
		onClose()
		return nil, true
	default:
		var cmd tea.Cmd
		e.noteEditor, cmd = e.noteEditor.Update(msg)
		return cmd, true
	}
}

// HandlePaste forwards a paste message to the focused textarea (note
// editor or fill-in). Returns nil if neither is focused.
func (e *questionEditor) HandlePaste(msg tea.PasteMsg) tea.Cmd {
	var cmd tea.Cmd
	switch {
	case e.activeNoteKey != "" && e.noteEditor.Focused():
		e.noteEditor, cmd = e.noteEditor.Update(msg)
	case e.fillIn.Focused():
		e.fillIn, cmd = e.fillIn.Update(msg)
	}
	return cmd
}

// fillInLines renders the fill-in option's rows at width. While the
// textarea is focused its live view is drawn; otherwise the saved text
// or the placeholder. The returned offsets place the hardware cursor
// on the first row, or are zero when the fill-in does not hold one.
func (e *questionEditor) fillInLines(width int, highlight bool) (lines []string, cursorX, cursorY int) {
	textWidth := max(width-questionEditorTextCells, 1)
	e.fillIn.SetWidth(textWidth)

	if e.fillIn.Focused() {
		cur := e.fillIn.Cursor()
		return strings.Split(e.fillIn.View(), "\n"), cur.X, cur.Y
	}
	if val := strings.TrimSpace(e.fillIn.Value()); val != "" {
		style := e.Styles.Editor.QuestionUnselected
		if highlight {
			style = e.Styles.Editor.QuestionSelected
		}
		return strings.Split(style.Render(val), "\n"), 0, 0
	}
	return []string{e.Styles.Editor.QuestionBody.Render(questionFillInPlaceholder)}, 0, 0
}

// noteLines renders the note for noteKey at width: the live editor
// while it is open, or the saved note. Returns nil when there is
// nothing to show.
func (e *questionEditor) noteLines(width int, noteKey string) (lines []string, cursorX, cursorY int) {
	if e.noteOpen(noteKey) {
		textWidth := max(width-len(questionEditorPrompt), 1)
		e.noteEditor.SetWidth(textWidth)
		cur := e.noteEditor.Cursor()
		return strings.Split(e.noteEditor.View(), "\n"), cur.X, cur.Y
	}
	if saved := e.notes[noteKey]; saved != "" {
		return strings.Split(e.Styles.Editor.QuestionNote.Render(saved), "\n"), 0, 0
	}
	return nil, 0, 0
}
