package common

import (
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/diffview"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// SplitDiffMinWidth is the narrowest diff width that can hold two panels
// side by side: below it each column is too narrow to read a line of
// code in, so a requested split falls back to the unified layout.
const SplitDiffMinWidth = 80

// DiffFormatter returns a diff formatter with the given styles that can be
// used to format diff outputs at width. mode picks the layout
// (options.tui.diff_mode): split only when the width can hold two panels,
// unified otherwise, so the configured mode never squashes the code.
func DiffFormatter(s *styles.Styles, mode config.DiffMode, width int) *diffview.DiffView {
	formatDiff := diffview.NewStyled(s.Diff)
	diff := formatDiff.ChromaStyle(ChromaStyle(s, nil)).Style(s.Diff).TabWidth(4).Width(width)
	if mode == config.DiffModeSplit && width >= SplitDiffMinWidth {
		diff = diff.Split()
	}
	return diff
}
