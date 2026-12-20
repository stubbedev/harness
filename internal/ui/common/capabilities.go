package common

import (
	"log/slog"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	xstrings "github.com/charmbracelet/x/exp/strings"

	"github.com/stubbedev/harness/internal/ui/notification"
)

// Capabilities define different terminal capabilities supported.
type Capabilities struct {
	// Env is the terminal environment variables.
	Env uv.Environ
	// ReportFocusEvents indicates whether the terminal supports focus events.
	ReportFocusEvents bool
	// OSC99Notifications indicates whether the terminal supports OSC 99 notifications.
	OSC99Notifications bool
	// Graphics is the protocol images are drawn with, chosen from the
	// replies below; GraphicsNone until they prove one.
	Graphics GraphicsProtocol

	cellSize           CellSize
	kittyGraphicsReply bool
	terminalName       string
	profile            colorprofile.Profile
	tmux               TmuxGraphicsMsg
}

// Update updates the capabilities based on the given message.
func (c *Capabilities) Update(msg any) {
	switch m := msg.(type) {
	case tea.EnvMsg:
		c.Env = uv.Environ(m)
	case tea.ModeReportMsg:
		switch m.Mode {
		case ansi.ModeFocusEvent:
			c.ReportFocusEvents = modeSupported(m.Value)
		}
	case uv.UnknownOscEvent:
		if notification.DetectOSC99Support(string(m)) {
			c.OSC99Notifications = true
		}
	case uv.KittyGraphicsEvent:
		if m.Options.ID == KittyQueryID && string(m.Payload) == "OK" {
			c.kittyGraphicsReply = true
		}
	case tea.TerminalVersionMsg:
		c.terminalName = m.Name
	case tea.ColorProfileMsg:
		c.profile = m.Profile
	case uv.CellSizeEvent:
		if m.Width > 0 && m.Height > 0 {
			c.cellSize = CellSize{Width: m.Width, Height: m.Height}
		}
	case TmuxGraphicsMsg:
		c.tmux = m
	case tmuxGraphicsErrMsg:
		slog.Debug("Inline images disabled inside tmux", "error", m.err)
	}
	c.Graphics = c.chooseGraphics()
}

// CellSize is the terminal's cell size in pixels, the common 1:2 shape
// until the terminal reports its own.
func (c *Capabilities) CellSize() CellSize {
	if c.cellSize == (CellSize{}) {
		return defaultCellSize
	}
	return c.cellSize
}

// Tmux reports whether the terminal is reached through tmux, whose
// passthrough every graphics sequence must be wrapped in.
func (c *Capabilities) Tmux() bool {
	return insideTmux(c.Env)
}

// chooseGraphics settles on kitty placeholders only once the terminal
// answered for them. The placeholder cells carry the image ID in their
// colour, so fewer than 256 colours cannot address an image.
func (c *Capabilities) chooseGraphics() GraphicsProtocol {
	if c.profile < colorprofile.ANSI256 {
		return GraphicsNone
	}
	if c.Tmux() {
		if c.tmux.Passthrough && drawsPlaceholders(c.tmux.ClientTerm) {
			return GraphicsKitty
		}
		return GraphicsNone
	}
	if !c.kittyGraphicsReply {
		return GraphicsNone
	}
	if drawsPlaceholders(c.terminalName) || drawsPlaceholders(c.Env.Getenv("TERM")) || drawsPlaceholders(c.Env.Getenv("TERM_PROGRAM")) {
		return GraphicsKitty
	}
	return GraphicsNone
}

// QueryCmd returns a [tea.Cmd] that queries the terminal for different
// capabilities.
func QueryCmd(env uv.Environ) tea.Cmd {
	var sb strings.Builder
	sb.WriteString(ansi.RequestPrimaryDeviceAttributes)
	sb.WriteString(ansi.QueryModifyOtherKeys)
	sb.WriteString(ansi.RequestModeFocusEvent)
	sb.WriteString(notification.OSC99QuerySequence())
	sb.WriteString(cellSizeQuery)

	// Queries that should only be sent to "smart" normal terminals.
	shouldQueryFor := shouldQueryCapabilities(env)
	if shouldQueryFor {
		sb.WriteString(ansi.RequestNameVersion)
	}

	if insideTmux(env) {
		return tea.Batch(tea.Raw(sb.String()), TmuxGraphicsQueryCmd())
	}
	sb.WriteString(kittyGraphicsQuery)
	return tea.Raw(sb.String())
}

func modeSupported(v ansi.ModeSetting) bool {
	return v.IsSet() || v.IsReset()
}

// kittyTerminals defines terminals supporting querying capabilities.
var kittyTerminals = []string{"alacritty", "ghostty", "kitty", "rio", "wezterm"}

func shouldQueryCapabilities(env uv.Environ) bool {
	const osVendorTypeApple = "Apple"
	termType := env.Getenv("TERM")
	termProg, okTermProg := env.LookupEnv("TERM_PROGRAM")
	_, okSSHTTY := env.LookupEnv("SSH_TTY")
	if okTermProg && strings.Contains(termProg, osVendorTypeApple) {
		return false
	}
	return (!okTermProg && !okSSHTTY) ||
		(!strings.Contains(termProg, osVendorTypeApple) && !okSSHTTY) ||
		// Terminals that do support XTVERSION.
		xstrings.ContainsAnyOf(termType, kittyTerminals...)
}
