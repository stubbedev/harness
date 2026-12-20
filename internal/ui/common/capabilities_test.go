package common

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/stretchr/testify/require"
)

func kittyReply(id int, payload string) uv.KittyGraphicsEvent {
	return uv.KittyGraphicsEvent{Options: kitty.Options{ID: id}, Payload: []byte(payload)}
}

func TestCapabilitiesGraphicsFromReplies(t *testing.T) {
	t.Parallel()

	trueColor := tea.ColorProfileMsg{Profile: colorprofile.TrueColor}
	for _, tc := range []struct {
		name string
		msgs []any
		want GraphicsProtocol
	}{
		{
			name: "no replies",
			msgs: []any{tea.EnvMsg{"TERM=xterm-kitty"}, trueColor},
			want: GraphicsNone,
		},
		{
			name: "kitty answers the query",
			msgs: []any{tea.EnvMsg{"TERM=xterm-kitty"}, trueColor, kittyReply(KittyQueryID, "OK")},
			want: GraphicsKitty,
		},
		{
			name: "ghostty named by XTVERSION",
			msgs: []any{tea.EnvMsg{"TERM=xterm-256color"}, trueColor, tea.TerminalVersionMsg{Name: "ghostty 1.2.0"}, kittyReply(KittyQueryID, "OK")},
			want: GraphicsKitty,
		},
		{
			name: "query failed",
			msgs: []any{tea.EnvMsg{"TERM=xterm-kitty"}, trueColor, kittyReply(KittyQueryID, "EINVAL:bad")},
			want: GraphicsNone,
		},
		{
			name: "reply to another image",
			msgs: []any{tea.EnvMsg{"TERM=xterm-kitty"}, trueColor, kittyReply(7, "OK")},
			want: GraphicsNone,
		},
		{
			name: "kitty graphics without placeholders",
			msgs: []any{tea.EnvMsg{"TERM=xterm-256color", "TERM_PROGRAM=WezTerm"}, trueColor, tea.TerminalVersionMsg{Name: "WezTerm 20240203"}, kittyReply(KittyQueryID, "OK")},
			want: GraphicsNone,
		},
		{
			name: "too few colours to address an image",
			msgs: []any{tea.EnvMsg{"TERM=xterm-kitty"}, tea.ColorProfileMsg{Profile: colorprofile.ANSI}, kittyReply(KittyQueryID, "OK")},
			want: GraphicsNone,
		},
		{
			name: "tmux with passthrough in kitty",
			msgs: []any{tea.EnvMsg{"TMUX=/tmp/tmux-1000/default,1,0"}, trueColor, TmuxGraphicsMsg{Passthrough: true, ClientTerm: "xterm-kitty"}},
			want: GraphicsKitty,
		},
		{
			name: "tmux without passthrough",
			msgs: []any{tea.EnvMsg{"TMUX=/tmp/tmux-1000/default,1,0"}, trueColor, TmuxGraphicsMsg{ClientTerm: "xterm-ghostty"}},
			want: GraphicsNone,
		},
		{
			name: "tmux ignores a forwarded query reply",
			msgs: []any{tea.EnvMsg{"TMUX=/tmp/tmux-1000/default,1,0", "TERM=xterm-kitty"}, trueColor, kittyReply(KittyQueryID, "OK")},
			want: GraphicsNone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var caps Capabilities
			for _, msg := range tc.msgs {
				caps.Update(msg)
			}
			require.Equal(t, tc.want, caps.Graphics)
		})
	}
}

func TestCapabilitiesCellSize(t *testing.T) {
	t.Parallel()

	var caps Capabilities
	require.Equal(t, defaultCellSize, caps.CellSize())
	caps.Update(uv.CellSizeEvent{Width: 9, Height: 21})
	require.Equal(t, CellSize{Width: 9, Height: 21}, caps.CellSize())
}

func TestParseTmuxGraphics(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		out  string
		want TmuxGraphicsMsg
	}{
		{"xterm-kitty\ton\n", TmuxGraphicsMsg{Passthrough: true, ClientTerm: "xterm-kitty"}},
		{"xterm-ghostty\tall\n", TmuxGraphicsMsg{Passthrough: true, ClientTerm: "xterm-ghostty"}},
		{"xterm-kitty\toff\n", TmuxGraphicsMsg{ClientTerm: "xterm-kitty"}},
		{"screen\t\n", TmuxGraphicsMsg{ClientTerm: "screen"}},
	} {
		require.Equal(t, tc.want, parseTmuxGraphics(tc.out), tc.out)
	}
}
