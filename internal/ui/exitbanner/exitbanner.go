// Package exitbanner renders what Harness prints after the TUI exits.
package exitbanner

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/charmtone"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/logo"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/version"
)

// FallbackWidth is used when stdout is not a terminal, so the banner still
// wraps to something sane when output is piped or captured.
const FallbackWidth = 80

// logoMarks returns the logo vocabulary for the display: a terminal that
// cannot draw the block-art wordmark gets the plain-text marks instead of
// half letters.
// Summary is the run's state as the banner reports it. The banner renders
// the value it is handed and never reaches into the model, so the caller
// decides what the run was doing when it ended.
type Summary struct {
	// Session is the session to resume, nil when there is none.
	Session *session.Session
	// Interrupted reports that the TUI ended without a clean quit.
	Interrupted bool
	// QueuedPrompts is how many prompts were still waiting to run.
	QueuedPrompts int
}

// Render returns the exit banner for the given style, or an empty string when
// there is nothing to print. A nil or untitled session means the resume hint is
// omitted, which for the compact banner leaves nothing at all. The theme name
// selects the palette for the full banner's logo; the display selects the logo
// vocabulary, and its zero value is the default display.
func Render(banner config.ExitBanner, summary Summary, width int, theme string, display ...styles.Display) string {
	if width <= 0 {
		width = FallbackWidth
	}
	hasSession := summary.Session != nil && summary.Session.ID != ""

	switch banner {
	case config.ExitBannerNone:
		return ""

	case config.ExitBannerCompact:
		if !hasSession {
			return ""
		}
		return sessionResumeLines(summary, width)

	default:
		// Unrecognized values render the full banner rather than nothing.
		style := lipgloss.NewStyle().Padding(1, 3)
		contentWidth := width - style.GetHorizontalFrameSize()

		display := firstDisplay(display)
		sections := []string{logoSection(contentWidth, theme, logo.MarksFor(display), display)}
		if hasSession {
			sections = append(sections, sessionResumeLines(summary, contentWidth))
		}
		return style.Render(strings.Join(sections, "\n\n"))
	}
}

// firstDisplay returns the display in effect, defaulting to the zero display
// (the default display) when the caller passed none.
func firstDisplay(display []styles.Display) styles.Display {
	if len(display) == 0 {
		return styles.Display{}
	}
	return display[0]
}

// asciiPunctuation folds the typographic characters the parting messages
// use into their 7-bit forms, so a display that cannot draw them does not
// print replacement glyphs.
var asciiPunctuation = strings.NewReplacer(
	"’", "'", "‘", "'", "“", "\"", "”", "\"", "…", "...",
)

// logoSection returns the ASCII art logo followed by the parting message.
func logoSection(contentWidth int, theme string, marks logo.Marks, display styles.Display) string {
	t := styles.ThemeFromConfig(theme)
	harnessLogo := logo.Render(t.Logo.GradCanvas, version.Version, logo.Opts{
		TitleColorA:  t.Logo.TitleColorA,
		TitleColorB:  t.Logo.TitleColorB,
		VersionColor: t.Logo.VersionColor,
		Width:        contentWidth,
		Marks:        marks,
	})
	message := "Thanks for using Harness! " + randomExitMessage()
	if display.Icons == config.IconSetASCII {
		message = asciiPunctuation.Replace(message)
	}
	// Wrap the greeting and the message together: wrapping only the message
	// leaves the greeting's own width unaccounted for and overflows the frame.
	return harnessLogo + "\n" + lipgloss.NewStyle().Width(contentWidth).Render(message)
}

// sessionResumeLines returns the "Session  <title>", optional "State    <state>"
// and "Continue harness -s <hash>" lines used by the exit banner.
func sessionResumeLines(summary Summary, contentWidth int) string {
	if summary.Session == nil {
		return ""
	}
	title := strings.ReplaceAll(summary.Session.Title, "\n", " ")

	labelWidth := lipgloss.Width("Session  ")
	titleWidth := contentWidth - labelWidth
	if titleWidth > 0 {
		title = ansi.Truncate(title, titleWidth, "…")
	}

	hash := session.HashID(summary.Session.ID)[:7]
	label := lipgloss.NewStyle().Foreground(charmtone.Charple)
	lines := []string{label.Render("Session  ") + title}
	if state := stateText(summary); state != "" {
		if titleWidth > 0 {
			state = ansi.Truncate(state, titleWidth, "…")
		}
		lines = append(lines, label.Render("State    ")+state)
	}
	lines = append(lines, label.Render("Continue ")+"harness -s "+hash)
	return strings.Join(lines, "\n")
}

// stateText says what the run was doing when it ended, or the empty
// string when a clean exit has nothing to report beyond the resume hint.
func stateText(summary Summary) string {
	var parts []string
	if summary.Interrupted {
		parts = append(parts, "Interrupted")
	}
	if summary.QueuedPrompts > 0 {
		plural := "s"
		if summary.QueuedPrompts == 1 {
			plural = ""
		}
		parts = append(parts, fmt.Sprintf("%d prompt%s still queued", summary.QueuedPrompts, plural))
	}
	return strings.Join(parts, " · ")
}

// randomExitMessage returns a random exit message.
func randomExitMessage() string {
	messages := []string{
		"",
		"See ya later.",
		"You look great.",
		"Have a gorgeous time.",
		"Get some rest.",
		"Come back soon.",
		"You worked handsomely.",
		"Time for a snack.",
		"Who’s hungry?",
		"That was fun.",
		"See you at breakfast?",
		"Time for a nap.",
		"Who wants some spaghetti?",
		"Take care of yourself.",
		"Remember to hydrate.",
		"Time for a swim?",
		"You’re quite glamorous, you know.",
		"Nice work.",
		"You’re a sensation.",
		"Where’s my eyeliner?",
		"It’s tea time.",
	}
	return messages[rand.IntN(len(messages))]
}
