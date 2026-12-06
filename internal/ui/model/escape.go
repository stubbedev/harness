package model

import (
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/util"
	"github.com/stubbedev/harness/internal/workspace"
)

var escPressWindow = 700 * time.Millisecond

const (
	escPressesToStop   = 2
	escPressesToRewind = 3
)

type escWindowExpiredMsg struct{ gen uint64 }

func (m *UI) armEsc(presses int) tea.Cmd {
	gen := m.esc.set(presses)
	return tea.Tick(escPressWindow, func(time.Time) tea.Msg {
		return escWindowExpiredMsg{gen: gen}
	})
}

// escapeRouted reports whether escape means stop/cancel here. The
// editor of an open session always offers it, and so does the
// transcript whenever there is something to stop: a run watched from
// the chat must be stoppable without moving focus to the prompt first.
func (m *UI) escapeRouted() bool {
	if !m.hasSession() {
		return false
	}
	return m.focus == uiFocusEditor || (m.focus == uiFocusMain && m.canStop())
}

// editorOwnsEscape reports whether the editor has a meaning of its own
// for escape that the stop sequence must leave alone: browsing prompt
// history, a selection to drop, or the command picker, which escape
// dismisses. A draft does not count - escape has no editor meaning
// attached to the text, so while a run is in flight the key belongs to
// the stop even as the user keeps typing.
func (m *UI) editorOwnsEscape() bool {
	return m.focus == uiFocusEditor && (m.promptHistory.pos > 0 || m.textarea.HasSelection() || m.commandPicker.visible())
}

func (m *UI) canStop() bool {
	return m.isAgentBusy() || len(m.pendingQueuedPrompts()) > 0 || len(m.runningSubagents) > 0
}

func (m *UI) pendingQueuedPrompts() []string {
	if len(m.queuedPrompts) > 0 && m.queuedPromptsSession == m.currentSessionID() {
		return m.queuedPrompts
	}
	return m.promptQueueItems
}

func (m *UI) handleEscape() (bool, tea.Cmd) {
	if !m.escapeRouted() {
		m.esc.clear()
		return false, nil
	}
	// The editor takes the key for its own meanings, and a stop is
	// armed only by a press the editor did not take.
	if m.editorOwnsEscape() {
		m.esc.clear()
		return false, nil
	}
	presses := m.esc.state + 1
	switch presses {
	case escPressesToStop:
		return true, tea.Batch(m.stopAgent(), m.armEsc(presses))
	case escPressesToRewind:
		m.esc.clear()
		return true, m.openRewindDialog()
	}
	return true, m.armEsc(presses)
}

func (m *UI) stopAgent() tea.Cmd {
	if !m.canStop() {
		return nil
	}
	m.cancelBangRuns()
	dropped := slices.Clone(m.pendingQueuedPrompts())
	m.reconcileQueuedPrompts(nil)
	m.promptQueueItems = nil
	m.invalidatePromptQueue()
	m.agentBusyCache.set(false)
	m.busyFetchGen++
	m.stopping = true
	m.chat.SetAnimationsAllowed(false)
	m.updateLayoutAndSize()

	done := make(chan struct{})
	m.stopDone = done
	return tea.Batch(m.restorePrompts(dropped), cancelSession(m.com.Workspace, m.session.ID, done))
}

func cancelSession(ws workspace.Workspace, sessionID string, done chan struct{}) tea.Cmd {
	return func() tea.Msg {
		defer close(done)
		if err := ws.AgentCancel(sessionID); err != nil {
			return util.NewErrorMsg(err)
		}
		return nil
	}
}

func awaitStop(done <-chan struct{}) {
	if done != nil {
		<-done
	}
}

func (m *UI) settleStop(busy bool) bool {
	if !m.stopping {
		return busy
	}
	if !busy {
		m.stopping = false
	}
	return false
}

func (m *UI) restorePrompts(prompts []string) tea.Cmd {
	if len(prompts) == 0 {
		return nil
	}
	prevHeight := m.textarea.Height()
	text := strings.Join(prompts, "\n\n")
	if draft := m.textarea.Value(); draft != "" {
		text = draft + "\n\n" + text
	}
	m.textarea.SetValue(text)
	m.textarea.MoveToEnd()
	return m.updateTextareaWithPrevHeight(nil, prevHeight)
}

func (m *UI) escHintBinding() (key.Binding, bool) {
	// Hinted only where handleEscape routes it: a press the editor owns
	// never reaches the stop, so it must not advertise one.
	if !m.escapeRouted() || m.editorOwnsEscape() {
		return key.Binding{}, false
	}
	b := m.keyMap.Chat.Cancel
	next := m.esc.state + 1
	switch {
	case next == escPressesToRewind:
		b.SetHelp(keys.HelpKeys(b), "press again to rewind")
	case next == escPressesToStop && m.canStop():
		b.SetHelp(keys.HelpKeys(b), "press again to stop")
	case next == escPressesToStop:
		b.SetHelp(keys.HelpKeys(b), "press twice more to rewind")
	case !m.canStop():
		return key.Binding{}, false
	}
	return b, true
}
