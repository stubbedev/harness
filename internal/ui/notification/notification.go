// Package notification provides desktop notification support for the UI.
//
// This package supports multiple notification backends:
//   - NativeBackend: Uses the native OS notification system (macOS, Windows, Linux)
//   - OSCBackend: Uses OSC escape sequences with automatic protocol detection.
//     Prefers OSC 99 (modern standard with rich notifications) if supported,
//     falling back to OSC 777 (urxvt extension, widely supported). Used for SSH sessions.
//   - BellBackend: Triggers the terminal bell character (\x07), causing an audible
//     beep or visual flash. Works in virtually all terminals but provides no message text.
//   - NoopBackend: A no-op backend that silently discards notifications. Used when
//     notifications are disabled or no suitable backend is available.
//
// Backend selection is based on terminal capabilities, environment, and user config:
//   - Users can explicitly set options.notifications in the config (auto/native/osc/bell/disabled)
//   - Auto mode: SSH sessions use OSC backend (auto-detects OSC 99 vs 777)
//   - Auto mode: Local sessions use native OS notifications
//   - Auto mode: where focus events are unsupported, notifications are disabled
//     (NoopBackend) and whatever cannot be delivered falls back to the status
//     bar (see Router)
package notification

import tea "charm.land/bubbletea/v2"

// Notification represents a desktop notification request.
type Notification struct {
	Title   string
	Message string
	// Urgency is how loudly the notification demands attention. An
	// error is critical so the OS - where the backend can carry it -
	// ranks it above routine chatter.
	Urgency Urgency
}

// Text is the notification's title and message as one line, for the
// surfaces that show it as a single status message.
func (n Notification) Text() string {
	if n.Title == "" {
		return n.Message
	}
	if n.Message == "" {
		return n.Title
	}
	return n.Title + ": " + n.Message
}

// Urgency is the priority a notification carries. Backends that can
// express it do (OSC 99's u= field); the rest fall back to whatever
// signal they have.
type Urgency uint8

const (
	// UrgencyNormal is a routine notification: a turn finished, a form
	// is waiting.
	UrgencyNormal Urgency = iota
	// UrgencyCritical is a failure the user has to know about even if
	// they are away from the terminal.
	UrgencyCritical
)

// Backend defines the interface for sending desktop notifications.
// Implementations return a tea.Cmd that performs the notification, allowing
// each backend to choose between synchronous (native OS) and asynchronous
// (terminal escape sequences) delivery. Policy decisions (config checks,
// focus state) are handled by the caller.
type Backend interface {
	Send(n Notification) tea.Cmd
}
