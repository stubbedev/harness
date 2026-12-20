package common

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
)

// GraphicsProtocol lists only protocols whose images live in the cell
// grid. The frame is composited into a cell buffer and diffed, so an
// image drawn on top of the cells (sixel, iTerm2) is erased by the next
// repaint of the cells under it.
type GraphicsProtocol uint8

const (
	GraphicsNone GraphicsProtocol = iota
	GraphicsKitty
)

type CellSize struct {
	Width, Height int
}

var defaultCellSize = CellSize{Width: 10, Height: 20}

const KittyQueryID = 31

var kittyGraphicsQuery = ansi.KittyGraphics([]byte("AAAA"), (&kitty.Options{
	ID:          KittyQueryID,
	Action:      kitty.Query,
	Format:      kitty.RGB,
	ImageWidth:  1,
	ImageHeight: 1,
}).Options()...)

var cellSizeQuery = ansi.WindowOp(16)

func CellSizeQueryCmd() tea.Cmd {
	return tea.Raw(cellSizeQuery)
}

// WezTerm and Konsole answer the kitty graphics query too, but print
// Unicode placeholder cells as text.
var placeholderTerminals = []string{"kitty", "ghostty"}

func drawsPlaceholders(name string) bool {
	name = strings.ToLower(name)
	for _, t := range placeholderTerminals {
		if strings.Contains(name, t) {
			return true
		}
	}
	return false
}

func insideTmux(env uv.Environ) bool {
	_, ok := env.LookupEnv("TMUX")
	return ok
}

type TmuxGraphicsMsg struct {
	Passthrough bool
	ClientTerm  string
}

type tmuxGraphicsErrMsg struct{ err error }

const (
	tmuxQueryTimeout   = 2 * time.Second
	tmuxGraphicsFormat = "#{client_termname}\t#{allow-passthrough}"
)

// TmuxGraphicsQueryCmd asks tmux itself because the kitty query cannot
// settle support inside tmux: tmux drops the query unless passthrough is
// on, and XTVERSION names tmux rather than the terminal behind it.
func TmuxGraphicsQueryCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), tmuxQueryTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", tmuxGraphicsFormat).Output()
		if err != nil {
			return tmuxGraphicsErrMsg{err: fmt.Errorf("query tmux for graphics passthrough: %w", err)}
		}
		return parseTmuxGraphics(string(out))
	}
}

func parseTmuxGraphics(out string) TmuxGraphicsMsg {
	term, passthrough, _ := strings.Cut(strings.TrimSpace(out), "\t")
	return TmuxGraphicsMsg{
		ClientTerm:  term,
		Passthrough: passthrough == "on" || passthrough == "all",
	}
}

func wrapForTmux(tmux bool, seq string) string {
	if !tmux {
		return seq
	}
	return ansi.TmuxPassthrough(seq)
}
