package dialog

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func newTestOAuth(t *testing.T) *OAuth {
	t.Helper()
	st := styles.CharmtonePantera()
	provider := catalog.Provider{ID: "p", Name: "Provider", Type: catalog.TypeOpenAI}
	d, _ := NewOAuth(&common.Common{Styles: &st}, provider, nil)
	return d
}

// TestOAuthErrorStaysOnScreen pins issue #164: a failed sign-in rendered
// "Authentication failed." and sent the actual reason to a transient,
// truncated status message. The reason is what the user has to act on, so
// it belongs in the dialog until it is dismissed.
func TestOAuthErrorStaysOnScreen(t *testing.T) {
	t.Parallel()

	d := newTestOAuth(t)
	reason := "failed to initiate device auth: unsupported_grant_type"
	require.Nil(t, d.HandleMsg(ActionOAuthErrored{Error: errors.New(reason)}),
		"the failure is shown in the dialog, not as a status message")

	rows := drawDialogRows(d, fitTerminalCols, tallTerminalRows)
	dump := strings.Join(rows, "\n")
	require.Contains(t, dump, "Authentication failed.")
	require.Contains(t, dump, reason)

	// Esc dismisses it, so the error stays until the user is done
	// reading rather than for as long as a toast lives.
	require.Equal(t, ActionClose{}, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}))
}

// TestOAuthSaveErrorIsShownToo pins that a failure to persist the token
// reaches the same place as a failed flow.
func TestOAuthSaveErrorIsShownToo(t *testing.T) {
	t.Parallel()

	d := newTestOAuth(t)
	d.HandleMsg(oauthSaveErrMsg{err: errors.New("failed to save API key: disk full")})

	rows := drawDialogRows(d, fitTerminalCols, tallTerminalRows)
	require.Contains(t, strings.Join(rows, "\n"), "disk full")
}
