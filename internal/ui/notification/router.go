package notification

import tea "charm.land/bubbletea/v2"

// Fallback receives a notification the terminal cannot deliver, so a
// message that would otherwise vanish - "agent run failed" over SSH, or a
// failure while the window is in front of the user - still reaches them.
type Fallback func(n Notification)

// Router is the Backend the UI sends through. It answers one question -
// can the terminal show this right now - and hands whatever it cannot show
// to the fallback. The rule lives here, once, so no caller decides whether
// notifications are available and none of them can drop one silently.
type Router struct {
	backend  Backend
	deliver  func() bool
	fallback Fallback
}

// NewRouter wraps backend with the delivery policy and the fallback for
// what the policy forbids. deliver is read at send time, so it follows
// focus and configuration changes without rewiring; a nil deliver means
// the backend is always usable.
func NewRouter(backend Backend, deliver func() bool, fallback Fallback) *Router {
	return &Router{backend: backend, deliver: deliver, fallback: fallback}
}

// Send delivers n when the terminal can show it. Otherwise an urgent
// notification - a failure - goes to the fallback, which is the status
// bar's sticky error slot, and a routine one is dropped: the user is
// looking at the app, and the status bar already carries that news.
func (r *Router) Send(n Notification) tea.Cmd {
	if r.deliver == nil || r.deliver() {
		return r.backend.Send(n)
	}
	if n.Urgency >= UrgencyCritical && r.fallback != nil {
		r.fallback(n)
	}
	return nil
}
