package model

import (
	"image"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/config"
	csync "github.com/stubbedev/harness/internal/csync"
)

// TestLandingSetupCallToAction is #174: a first run with no provider must
// say what to do instead of showing a bare glyph and claiming it is ready.
func TestLandingSetupCallToAction(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.keyMap = DefaultKeyMap()
	u.state = uiLanding
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.updateLayoutAndSize()

	require.True(t, u.needsSetup())
	view := ansi.Strip(u.landingView())
	require.Contains(t, view, u.setupPrompt(), "the landing screen names the fix")
	require.Contains(t, view, u.keyMap.Models.Help().Key, "and the key that starts it")
	require.Equal(t, u.setupPrompt(), u.readyPlaceholderText(), "the editor placeholder says the same thing")
}

// TestLandingWithoutSetupShowsModel is the other side: a configured
// provider and model leave the call to action off the screen.
func TestLandingWithoutSetupShowsModel(t *testing.T) {
	t.Parallel()

	providers := csync.NewMap[catalog.InferenceProvider, config.ProviderConfig]()
	providers.Set("p", config.ProviderConfig{
		ID:     "p",
		Models: []catalog.Model{{ID: "m1", Name: "Model One"}},
	})

	u := newTestUI()
	u.keyMap = DefaultKeyMap()
	u.readyPlaceholder = "Ready!"
	u.state = uiLanding
	u.com.Workspace = &testWorkspace{cfg: &config.Config{
		Providers: providers,
		Models: map[config.SelectedModelType]config.SelectedModel{
			config.SelectedModelTypeLarge: {Provider: "p", Model: "m1"},
		},
	}}
	u.updateLayoutAndSize()

	require.False(t, u.needsSetup())
	require.NotContains(t, ansi.Strip(u.landingView()), u.setupPrompt())
	require.Equal(t, "Ready!", u.readyPlaceholderText())
}

// TestLandingMarkHoldsPositionAcrossEditorGrowth pins the mark cache:
// growing the prompt to several lines must not re-center the mark -
// only a terminal resize recomputes its placement.
func TestLandingMarkHoldsPositionAcrossEditorGrowth(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.state = uiLanding
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.updateLayoutAndSize()

	markRow := func(view string) int {
		for i, line := range strings.Split(view, "\n") {
			if strings.Contains(line, "██╗") {
				return i
			}
		}
		t.Fatal("mark row not found")
		return -1
	}

	before := markRow(ansi.Strip(u.landingView()))

	for range 5 {
		u.textarea.InsertString("a line of input\n")
	}
	u.updateLayoutAndSize()
	after := markRow(ansi.Strip(u.landingView()))
	require.Equal(t, before, after, "typing must not re-center the mark")

	// A resize recomputes it.
	u.width += 10
	u.updateLayoutAndSize()
	require.NotNil(t, u.landingMarkView)
	resized := markRow(ansi.Strip(u.landingView()))
	_ = resized
	require.Equal(t, image.Pt(u.width, u.height), u.landingMarkSize, "a resize recomputes the cached placement")
}

// TestLandingViewMemoized pins the landing block cache: a repaint that
// changes nothing visible is served from the memo, while a resize
// rebuilds the block. Rebuilding re-measures every line through lipgloss,
// which is the whole cost of a landing frame, so the repeat is pinned by
// what it allocates.
func TestLandingViewMemoized(t *testing.T) {
	// Not parallel: AllocsPerRun measures the whole process.
	u := newTestUI()
	u.keyMap = DefaultKeyMap()
	u.state = uiLanding
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.updateLayoutAndSize()

	first := u.landingView()
	repeat := testing.AllocsPerRun(5, func() { _ = u.landingView() })
	require.Less(t, repeat, 120.0,
		"a repaint with unchanged inputs costs %.0f allocations; assembling the block from scratch costs about twice that", repeat)

	// A wider terminal is a real input change: it must rebuild and differ.
	u.width += 20
	u.updateLayoutAndSize()
	require.NotEqual(t, first, u.landingView(), "a resize renders a different block")

	// And the memo is keyed, not order-dependent: the original size
	// renders the original block again.
	u.width -= 20
	u.updateLayoutAndSize()
	require.Equal(t, first, u.landingView())
}

func TestLandingMarkCentered(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.state = uiLanding
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.updateLayoutAndSize()

	view := ansi.Strip(u.landingView())
	width := u.layout.main.Dx()
	for line := range strings.SplitSeq(view, "\n") {
		if !strings.Contains(line, "██╗") {
			continue
		}
		lead := ansi.StringWidth(line) - ansi.StringWidth(strings.TrimLeft(line, " "))
		markWidth := ansi.StringWidth(strings.TrimRight(line, " ")) - lead
		require.InDelta(t, (width-markWidth)/2, lead, 1,
			"the mark must be centered: lead=%d width=%d mark=%d", lead, width, markWidth)
	}
}
