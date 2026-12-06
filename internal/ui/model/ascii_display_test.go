package model

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/history"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/ui/util"
)

// requireSevenBit fails on the first rune that cannot reach an ASCII
// terminal, naming the surface and the line that carried it.
func requireSevenBit(t *testing.T, surface, rendered string) {
	t.Helper()
	for _, line := range strings.Split(ansi.Strip(rendered), "\n") {
		for _, r := range line {
			require.Less(t, r, rune(0x80), "%s renders %q on an ASCII display: %q", surface, r, line)
		}
	}
}

// TestASCIIDisplayRendersSevenBitOnly is #212 and #237 for the surfaces
// outside the transcript: with the ASCII display installed on the
// styles, a truncated header, a truncated status line and a truncated
// session row all draw their marks from the one vocabulary, so no rune
// they emit needs a font the terminal lacks.
func TestASCIIDisplayRendersSevenBitOnly(t *testing.T) {
	t.Parallel()

	ascii := styles.Display{Icons: config.IconSetASCII}

	// The header: a title long enough to truncate, and a retrying chip.
	com := headerTestCommon()
	com.Styles.SetDisplay(ascii)
	header := drawHeaderViewLine(t, com, headerView{
		session:  &session.Session{ID: "s1", Title: strings.Repeat("a long session title ", 4)},
		title:    strings.Repeat("a long session title ", 4),
		activity: headerRetrying,
	})
	require.Contains(t, header, styles.ASCIIIcons.Truncation, "the header title is cut with the ASCII mark")
	require.Contains(t, header, styles.ASCIIIcons.Dot+" retrying")
	requireSevenBit(t, "the header", header)

	// The status line: a toast longer than the width.
	status := NewStatus(com, &flipKM{desc: "tab"})
	status.SetInfoMsg(util.InfoMsg{Type: util.InfoTypeInfo, Msg: strings.Repeat("a long status message ", 4)})
	requireSevenBit(t, "the status line", strings.Join(drawStatus(t, status, 40, 1), "\n"))

	// A session row: a long path plus the count of files out of view.
	fileStyles := minimalFileStyles()
	fileStyles.SetDisplay(ascii)
	files := []SessionFile{
		{FirstVersion: history.File{Path: "/very/long/path/to/some/deeply/nested/file.go"}},
		{FirstVersion: history.File{Path: "/another/file.go"}},
	}
	row := fileList(fileStyles, "/", files, 12, 1)
	require.Contains(t, row, styles.ASCIIIcons.Truncation, "the path and the hidden count use the ASCII mark")
	requireSevenBit(t, "a session row", row)
}
