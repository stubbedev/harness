package notification

import (
	"log/slog"

	"github.com/charmbracelet/x/ansi"

	tea "charm.land/bubbletea/v2"
)

// BellBackend sends notifications by triggering the terminal bell. This is the
// most basic notification mechanism and works in virtually all terminals, but
// provides no visual message — just an audible or visual alert depending on
// terminal configuration.
type BellBackend struct{}

// NewBellBackend creates a new bell notification backend.
func NewBellBackend() *BellBackend {
	return &BellBackend{}
}

// Send returns a [tea.Cmd] that triggers the terminal bell character (\x07).
// The terminal will emit an audible beep or visual flash based on user
// configuration. No message text is displayed.
//
// A critical notification also writes its text as an OSC 777 body: a bare
// bell carries nothing, and 777 needs no capability handshake, so this is
// the one way to tell the user what failed where only the bell works.
func (b *BellBackend) Send(n Notification) tea.Cmd {
	slog.Debug("Sending bell notification", "title", n.Title, "message", n.Message, "urgency", n.Urgency)

	if n.Urgency >= UrgencyCritical {
		return tea.Raw("\x07" + ansi.URxvtExt("notify", n.Title, n.Message))
	}

	return tea.Raw("\x07")
}
