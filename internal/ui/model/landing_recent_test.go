package model

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func landingTestStyles() *styles.Styles {
	st := styles.CharmtonePantera()
	return &st
}

func landingTestSessions(n int) []session.Session {
	sessions := make([]session.Session, n)
	for i := range sessions {
		sessions[i] = session.Session{
			ID:    fmt.Sprintf("session-%d", i),
			Title: fmt.Sprintf("Conversation %d", i),
		}
	}
	return sessions
}

func landingTestView(t *testing.T, list *landingRecentSessions) string {
	t.Helper()
	km := keys.DefaultKeyMap()
	return ansi.Strip(list.View(landingTestStyles(), 80, km.Chat.UpDown, km.Dialog.Sessions.Select, km.Sessions))
}

// TestLandingRecentSessionsEmptyState pins that a first run says nothing:
// there is no history yet, so the empty state must not offer one.
func TestLandingRecentSessionsEmptyState(t *testing.T) {
	t.Parallel()

	var list landingRecentSessions
	require.Zero(t, list.Len())
	require.Empty(t, landingTestView(t, &list))

	_, ok := list.Selected()
	require.False(t, ok)
}

// TestLandingRecentSessionsView lists the workspace's sessions, newest
// first, and names the keys that act on the list.
func TestLandingRecentSessionsView(t *testing.T) {
	t.Parallel()

	var list landingRecentSessions
	list.Set(landingTestSessions(3))

	view := landingTestView(t, &list)
	require.Contains(t, view, "Recent sessions")
	for i := range 3 {
		require.Contains(t, view, fmt.Sprintf("Conversation %d", i))
	}
	require.Contains(t, view, "resume")
	require.Contains(t, view, "all sessions")

	// The head is the continue-most-recent session.
	selected, ok := list.Selected()
	require.True(t, ok)
	require.Equal(t, "session-0", selected.ID)

	// The list is compact: a heading, the rows, and one hint line.
	require.Len(t, strings.Split(view, "\n"), 3+2)
}

func TestLandingRecentSessionsMoveAndReload(t *testing.T) {
	t.Parallel()

	var list landingRecentSessions
	list.Set(landingTestSessions(3))

	list.Move(1)
	selected, _ := list.Selected()
	require.Equal(t, "session-1", selected.ID)

	// Moving past either end clamps instead of wrapping.
	list.Move(10)
	selected, _ = list.Selected()
	require.Equal(t, "session-2", selected.ID)
	list.Move(-10)
	selected, _ = list.Selected()
	require.Equal(t, "session-0", selected.ID)

	// A reload keeps the cursor on the same session.
	list.Move(1)
	list.Set(landingTestSessions(3))
	selected, _ = list.Selected()
	require.Equal(t, "session-1", selected.ID)
}

func TestLandingRecentSessionsWindowFollowsTheCursor(t *testing.T) {
	t.Parallel()

	var list landingRecentSessions
	list.Set(landingTestSessions(landingRecentRows + 3))
	list.Move(landingRecentRows + 2)

	view := landingTestView(t, &list)
	for i := 3; i < landingRecentRows+3; i++ {
		require.Contains(t, view, fmt.Sprintf("Conversation %d", i))
	}
	require.NotContains(t, view, "Conversation 0")
	require.Len(t, strings.Split(view, "\n"), landingRecentRows+2)
}
