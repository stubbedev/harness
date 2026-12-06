package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/util"
)

// TestStatusClearOnlyExpiresItsOwnMessage pins that a clear tick belongs
// to the message it was armed for. Each message used to schedule a
// generation-less clear, so a toast posted a second after an error cut
// that error's time on screen short. Both messages are toast-lane ones:
// an error no longer has a lifetime to cut short (see
// TestErrorLaneIgnoresTTL).
func TestStatusClearOnlyExpiresItsOwnMessage(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)

	clearFirst := u.status.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeInfo, Msg: "first", TTL: time.Millisecond})
	clearSecond := u.status.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeWarn, Msg: "second", TTL: time.Millisecond})
	require.NotNil(t, clearFirst)
	require.NotNil(t, clearSecond)

	// The first message's tick lands while the second one is showing.
	_, _ = u.Update(clearFirst())
	require.Equal(t, "second", u.status.msg.Msg,
		"a clear armed for an earlier message must not wipe a newer one")

	// The second message keeps its own lifetime.
	_, _ = u.Update(clearSecond())
	require.True(t, u.status.msg.IsEmpty(), "a message's own clear still clears it")
}

// TestShowInfoMsgDefaultsTTL pins that the TTL default lives with the
// clear the status arms, so a caller cannot set a message without one.
func TestShowInfoMsgDefaultsTTL(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)

	cmd := u.status.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeInfo, Msg: "toast"})
	require.NotNil(t, cmd)
	require.Equal(t, DefaultStatusTTL, u.status.msg.TTL)
}

// TestSetInfoMsgSurvivesOlderClear pins the same ordering for a pinned
// message: an outstanding toast clear must not drop a status note that
// was set without a TTL of its own.
func TestSetInfoMsgSurvivesOlderClear(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)

	clear := u.status.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeInfo, Msg: "toast", TTL: time.Millisecond})
	u.status.SetInfoMsg(util.InfoMsg{Type: util.InfoTypeWarn, Msg: "retrying"})

	_, _ = u.Update(clear())
	require.Equal(t, "retrying", u.status.msg.Msg)
}
