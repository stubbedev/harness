package exitbanner

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func testSession() *session.Session {
	return &session.Session{ID: "abc123def456", Title: "Fix the flaky test"}
}

func TestRender(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		banner      config.ExitBanner
		sess        *session.Session
		interrupted bool
		queued      int
		want        []string
		notWant     []string
		empty       bool
	}{
		{
			name:   "none prints nothing even with a session",
			banner: config.ExitBannerNone,
			sess:   testSession(),
			empty:  true,
		},
		{
			name:   "compact without a session prints nothing",
			banner: config.ExitBannerCompact,
			empty:  true,
		},
		{
			name:   "compact with a session prints only the resume lines",
			banner: config.ExitBannerCompact,
			sess:   testSession(),
			want:   []string{"Session", "Fix the flaky test", "Continue", "harness -s "},
			// No logo, and no padding around the two lines.
			notWant: []string{"Thanks for using Harness!"},
		},
		{
			name:        "an interrupted run says so between the title and the resume command",
			banner:      config.ExitBannerCompact,
			sess:        testSession(),
			interrupted: true,
			want:        []string{"Interrupted", "Continue"},
		},
		{
			name:   "queued prompts are counted in the state line",
			banner: config.ExitBannerCompact,
			sess:   testSession(),
			queued: 3,
			want:   []string{"3 prompts still queued"},
		},
		{
			name:   "a clean exit with nothing pending prints no state line",
			banner: config.ExitBannerCompact,
			sess:   testSession(),
			want:   []string{"Continue"},
			notWant: []string{
				"State",
				"Interrupted",
				"queued",
			},
		},
		{
			name:   "default with a session prints the logo and the resume lines",
			banner: config.ExitBannerDefault,
			sess:   testSession(),
			want:   []string{"Thanks for using Harness!", "Session", "Fix the flaky test", "Continue"},
		},
		{
			name:   "default without a session still prints the logo",
			banner: config.ExitBannerDefault,
			want:   []string{"Thanks for using Harness!"},
			// The separator between logo and resume lines must not be left
			// dangling when there is no session.
			notWant: []string{"Continue"},
		},
		{
			name:   "unrecognized values fall back to the full banner",
			banner: config.ExitBanner("wat"),
			sess:   testSession(),
			want:   []string{"Thanks for using Harness!", "Continue"},
		},
		{
			name: "zero value falls back to the full banner",
			sess: testSession(),
			want: []string{"Thanks for using Harness!", "Continue"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := Render(tt.banner, Summary{
				Session:       tt.sess,
				Interrupted:   tt.interrupted,
				QueuedPrompts: tt.queued,
			}, 100, "")
			if tt.empty {
				require.Empty(t, got)
				return
			}
			require.NotEmpty(t, got)
			for _, want := range tt.want {
				require.Contains(t, got, want)
			}
			for _, notWant := range tt.notWant {
				require.NotContains(t, got, notWant)
			}
		})
	}
}

// TestRenderStateLineOnlyWhenThereIsState keeps the clean exit quiet: the
// state line exists to report an interrupted run or a queue left behind, not
// to say nothing every time.
func TestRenderStateLineOnlyWhenThereIsState(t *testing.T) {
	t.Parallel()

	got := Render(config.ExitBannerCompact, Summary{Session: testSession(), Interrupted: true, QueuedPrompts: 1}, 100, "")

	require.Contains(t, got, "Interrupted · 1 prompt still queued")
	require.Len(t, strings.Split(got, "\n"), 3)
}

// TestRenderStateLineFitsTheWidth keeps the state line inside the frame the
// same way the title is: a narrow terminal truncates it instead of
// overflowing.
func TestRenderStateLineFitsTheWidth(t *testing.T) {
	t.Parallel()

	got := Render(config.ExitBannerCompact, Summary{Session: testSession(), Interrupted: true, QueuedPrompts: 12}, 30, "")
	for line := range strings.SplitSeq(got, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), 30, "line wider than the terminal: %q", line)
	}
}

func TestRenderCompactIsExactlyTwoLines(t *testing.T) {
	t.Parallel()

	got := Render(config.ExitBannerCompact, Summary{Session: testSession()}, 100, "")
	require.Len(t, strings.Split(got, "\n"), 2)
}

func TestRenderTruncatesLongTitles(t *testing.T) {
	t.Parallel()

	sess := testSession()
	sess.Title = strings.Repeat("long ", 60)

	got := Render(config.ExitBannerCompact, Summary{Session: sess}, 40, "")
	for line := range strings.SplitSeq(got, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), 40, "line wider than the terminal: %q", line)
	}
	require.Contains(t, got, "…")
}

func TestRenderFlattensNewlinesInTitles(t *testing.T) {
	t.Parallel()

	sess := testSession()
	sess.Title = "first\nsecond"

	got := Render(config.ExitBannerCompact, Summary{Session: sess}, 100, "")
	require.Len(t, strings.Split(got, "\n"), 2)
	require.Contains(t, got, "first second")
}

func TestRenderFitsTheGivenWidth(t *testing.T) {
	t.Parallel()

	for _, width := range []int{40, 80, 200} {
		for _, banner := range []config.ExitBanner{config.ExitBannerCompact, config.ExitBannerDefault} {
			got := Render(banner, Summary{Session: testSession()}, width, "")
			for line := range strings.SplitSeq(got, "\n") {
				require.LessOrEqual(t, ansi.StringWidth(line), width,
					"%s banner overflows width %d: %q", banner, width, line)
			}
		}
	}
}

func TestRenderNonPositiveWidthUsesFallback(t *testing.T) {
	t.Parallel()

	sess := testSession()
	sess.Title = strings.Repeat("long ", 60)

	got := Render(config.ExitBannerCompact, Summary{Session: sess}, 0, "")
	for line := range strings.SplitSeq(got, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), FallbackWidth)
	}
}

// TestRenderASCIIDisplayDrawsTheTextLogo is #212: a 7-bit terminal cannot
// draw the block-art wordmark, so the banner falls back to the plain-text
// mark instead of printing half letters.
func TestRenderASCIIDisplayDrawsTheTextLogo(t *testing.T) {
	t.Parallel()

	ascii := Render(config.ExitBannerDefault, Summary{Session: testSession()}, 100, "",
		styles.Display{Icons: config.IconSetASCII})

	require.Contains(t, ascii, "Thanks for using Harness!")
	require.Contains(t, ascii, "Harness")
	for _, r := range ansi.Strip(ascii) {
		require.Less(t, r, rune(0x80), "a 7-bit display must not emit %q", r)
	}

	// The default display keeps the block wordmark.
	require.Contains(t, Render(config.ExitBannerDefault, Summary{Session: testSession()}, 100, ""), "█")
}
