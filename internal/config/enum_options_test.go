package config

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEnumOptionsMatchSchema holds the schema's enum for every closed-set
// option to the list the loader validates against, so the editor and the
// loader never disagree on what a value may be.
func TestEnumOptionsMatchSchema(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("../../schema.json")
	require.NoError(t, err)
	var schema struct {
		Defs map[string]struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		} `json:"$defs"`
	}
	require.NoError(t, json.Unmarshal(data, &schema))

	cfg := &Config{}
	cfg.NormalizeOptions()
	for _, opt := range cfg.enumOptions() {
		def := "Options"
		if strings.HasPrefix(opt.path, "options.tui.") {
			def = "TUIOptions"
		}
		prop := opt.path[strings.LastIndexByte(opt.path, '.')+1:]
		require.Equal(t, opt.allowed, schema.Defs[def].Properties[prop].Enum, opt.path)
	}
}

func TestUnknownEnumValueFallsBackToDefault(t *testing.T) {
	t.Parallel()

	cfg := &Config{Options: &Options{TUI: &TUIOptions{DialogPlacement: "Top", Scrollbar: "sometimes"}, Notifications: NotificationsBell}}
	cfg.NormalizeOptions()
	require.Empty(t, cfg.Options.TUI.DialogPlacement, "an unknown placement reads as the default")
	require.Equal(t, ScrollbarDefault, cfg.Options.TUI.Scrollbar)
	require.Equal(t, NotificationsBell, cfg.Options.Notifications, "a known value is kept")
}

// TestOptionDefaultsMatchSchema holds the default the schema advertises
// for each optional option to the one its accessor applies.
func TestOptionDefaultsMatchSchema(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("../../schema.json")
	require.NoError(t, err)
	var schema struct {
		Defs map[string]struct {
			Properties map[string]struct {
				Default any `json:"default"`
			} `json:"properties"`
		} `json:"$defs"`
	}
	require.NoError(t, json.Unmarshal(data, &schema))
	def := func(typ, prop string) any { return schema.Defs[typ].Properties[prop].Default }

	var zero *Options
	require.Equal(t, zero.ProgressEnabled(), def("Options", "progress"))
	require.Equal(t, zero.AutoLSPEnabled(), def("Options", "auto_lsp"))
	require.Equal(t, zero.InherentGoalsEnabled(), def("Options", "inherent_goals"))
	require.Equal(t, (*TUIOptions)(nil).MouseEnabled(), def("TUIOptions", "mouse"))
	require.EqualValues(t, def("TUIOptions", "compact_mode"), (*TUIOptions)(nil).Compact())
	require.EqualValues(t, def("TUIOptions", "diff_mode"), (*TUIOptions)(nil).Diff())
	require.EqualValues(t, def("TUIOptions", "icons"), (*TUIOptions)(nil).IconSet())
	require.EqualValues(t, def("TUIOptions", "animations"), (*TUIOptions)(nil).AnimationsEnabled())
	require.EqualValues(t, def("TUIOptions", "color"), (*TUIOptions)(nil).ColorMode())
	require.Equal(t, (*TUIOptions)(nil).InlineImagesEnabled(), def("TUIOptions", "inline_images"))
	require.EqualValues(t, def("TUIOptions", "inline_image_rows"), (*TUIOptions)(nil).ImageRows())
	depth, items := Completions{}.Limits()
	require.EqualValues(t, depth, def("Completions", "max_depth"))
	require.EqualValues(t, items, def("Completions", "max_items"))
}

// TestTUIOptionsAccessorsCarryValues holds an option's typed accessor to
// the value the config sets, so nothing is lost between the file and its
// reader, and to the default on a nil receiver.
func TestTUIOptionsAccessorsCarryValues(t *testing.T) {
	t.Parallel()

	off := false
	rows, tooFew := 10, 0
	tui := &TUIOptions{
		CompactMode:     true,
		DiffMode:        DiffModeSplit,
		Icons:           IconSetASCII,
		Animations:      &off,
		Color:           ColorNever,
		InlineImages:    &off,
		InlineImageRows: &rows,
	}
	require.Equal(t, CompactOn, tui.Compact())
	require.EqualValues(t, DiffModeSplit, tui.Diff())
	require.EqualValues(t, IconSetASCII, tui.IconSet())
	require.False(t, tui.AnimationsEnabled())
	require.EqualValues(t, ColorNever, tui.ColorMode())
	require.False(t, tui.InlineImagesEnabled())
	require.Equal(t, 10, tui.ImageRows())
	require.Equal(t, 1, (&TUIOptions{InlineImageRows: &tooFew}).ImageRows(), "rows are clamped to one")

	var nilTUI *TUIOptions
	require.Equal(t, CompactOff, nilTUI.Compact())
	require.EqualValues(t, DiffModeAuto, nilTUI.Diff())
	require.EqualValues(t, IconSetNerd, nilTUI.IconSet())
	require.True(t, nilTUI.AnimationsEnabled())
	require.EqualValues(t, ColorAuto, nilTUI.ColorMode())
	require.True(t, nilTUI.InlineImagesEnabled())
	require.Equal(t, DefaultInlineImageRows, nilTUI.ImageRows())
}

func TestUnknownAccessibilityValuesFallBackToDefault(t *testing.T) {
	t.Parallel()

	cfg := &Config{Options: &Options{TUI: &TUIOptions{
		DiffMode: "side-by-side",
		Icons:    "emoji",
		Color:    "sometimes",
	}}}
	cfg.NormalizeOptions()
	require.Empty(t, cfg.Options.TUI.DiffMode)
	require.Empty(t, cfg.Options.TUI.Icons)
	require.Empty(t, cfg.Options.TUI.Color)
	require.EqualValues(t, DiffModeAuto, cfg.Options.TUI.Diff())
	require.EqualValues(t, IconSetNerd, cfg.Options.TUI.IconSet())
	require.EqualValues(t, ColorAuto, cfg.Options.TUI.ColorMode())

	// auto is a value of diff_mode, not a typo.
	cfg.Options.TUI.DiffMode = DiffModeAuto
	cfg.NormalizeOptions()
	require.Equal(t, DiffModeAuto, cfg.Options.TUI.DiffMode)
}
