package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/subagents"
)

// settledTaskUI returns a UI holding one strip row per given status.
func settledTaskUI(t *testing.T, statuses ...subagents.RunStatus) *UI {
	t.Helper()

	u := newFrameTestUI(t)
	u.state = uiChat
	for i, status := range statuses {
		id := "a" + string(rune('1'+i))
		_ = u.upsertAgentTask(&message.Message{ID: "m-" + id, Role: message.Assistant}, agentToolCall(id))
		for _, task := range u.agentTasks {
			if task.toolCallID == id {
				task.status = status
			}
		}
	}
	u.focus = uiFocusTasks
	u.taskCursor = 0
	return u
}

func esc() tea.KeyPressMsg { return tea.KeyPressMsg{Code: tea.KeyEscape} }

// TestEverySettledRowCanBeDismissed pins the rule that a row the strip
// keeps is a row the user can get rid of. Reconciliation keeps cancelled,
// interrupted and failed runs so they can be resumed, and escape used to
// dismiss only the failed ones, so a cancelled run stayed on screen for
// the life of the session.
func TestEverySettledRowCanBeDismissed(t *testing.T) {
	t.Parallel()

	for _, status := range []subagents.RunStatus{
		subagents.StatusCancelled,
		subagents.StatusInterrupted,
		subagents.StatusFailed,
	} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()

			u := settledTaskUI(t, status)
			require.Len(t, u.agentTasks, 1)

			_, _ = u.Update(esc())
			require.Empty(t, u.agentTasks, "escape dismisses a %s row", status)
		})
	}
}

// A live run must not be dismissable, or the strip would lose sight of
// work still in flight.
func TestLiveRowIsNotDismissedByEscape(t *testing.T) {
	t.Parallel()

	for _, status := range []subagents.RunStatus{subagents.StatusRunning, subagents.StatusRetrying} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()

			u := settledTaskUI(t, status)
			_, _ = u.Update(esc())
			require.Len(t, u.agentTasks, 1, "a %s row is not dismissable", status)
		})
	}
}

// TestDismissFinishedClearsOnlySettledRows pins the one-key clearing of
// a stack of finished runs: the rows nobody can act on leave, the live
// one stays.
func TestDismissFinishedClearsOnlySettledRows(t *testing.T) {
	t.Parallel()

	u := settledTaskUI(t,
		subagents.StatusCancelled,
		subagents.StatusRunning,
		subagents.StatusFailed,
		subagents.StatusInterrupted,
	)
	require.Len(t, u.agentTasks, 4)

	_, _ = u.Update(tea.KeyPressMsg{Code: 'x'})

	require.Len(t, u.agentTasks, 1)
	require.Equal(t, subagents.StatusRunning, u.agentTasks[0].status)
}

func TestDismissFinishedWithNothingSettledSaysSo(t *testing.T) {
	t.Parallel()

	u := settledTaskUI(t, subagents.StatusRunning)
	_, cmd := u.Update(tea.KeyPressMsg{Code: 'x'})
	require.Len(t, u.agentTasks, 1)
	require.NotNil(t, cmd, "the key reports that there was nothing to dismiss")
}

// TestTasksHeaderCountsEveryStatus pins that the header cannot
// under-report the rows it is a header for: every status the strip can
// hold is counted, cancelled included.
func TestTasksHeaderCountsEveryStatus(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	tasks := make([]*agentTask, 0, len(subagents.RunStatuses()))
	for _, status := range subagents.RunStatuses() {
		tasks = append(tasks, &agentTask{status: status})
	}

	header := ansi.Strip(tasksHeader(u.com.Styles, tasks, 0, 0))
	for _, status := range subagents.RunStatuses() {
		require.Contains(t, header, "1 "+string(status), "the header counts %s rows", status)
	}
}

// TestSettledRowSaysHowItEnded pins the activity word: a cancelled row
// used to keep showing the step the run was last on, since only retrying,
// interrupted and failed had a word.
func TestSettledRowSaysHowItEnded(t *testing.T) {
	t.Parallel()

	for _, status := range []subagents.RunStatus{
		subagents.StatusCancelled,
		subagents.StatusInterrupted,
		subagents.StatusFailed,
		subagents.StatusRetrying,
	} {
		require.Equal(t, string(status), status.Label(), "a %s row names its own ending", status)
	}
	require.Empty(t, subagents.StatusRunning.Label(), "a running row keeps describing its step")
}
