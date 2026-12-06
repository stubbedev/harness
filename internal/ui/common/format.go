package common

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// FormatCount renders a count compactly: "840", "1.0k", "12.3k",
// "999.9k", "1.2M". Every count the UI shows goes through here so two
// surfaces never spell the same magnitude differently.
func FormatCount(n int64) string {
	switch {
	case n <= 0:
		return "0"
	case n < 1_000:
		return strconv.FormatInt(n, 10)
	case n < 1_000_000:
		tenths := n / 100
		return fmt.Sprintf("%d.%dk", tenths/10, tenths%10)
	default:
		tenths := n / 100_000
		return fmt.Sprintf("%d.%dM", tenths/10, tenths%10)
	}
}

// FormatTokens renders a token count with its unit: "840 tok", "12.3k
// tok".
func FormatTokens(n int64) string {
	return FormatCount(n) + " tok"
}

// FormatBytes renders a byte count in binary units: "512 B", "1.5 KB",
// "14.2 MB".
func FormatBytes(n int64) string {
	const (
		kb = 1024
		mb = kb * 1024
		gb = mb * 1024
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// Plural appends the right noun form: Plural(1, "file") is "1 file",
// Plural(3, "file") is "3 files".
func Plural(n int, noun string) string {
	return fmt.Sprintf("%d %s", n, pluralNoun(n, noun))
}

// MoreCount names what is out of view: "3 more files", "1 more file".
// Callers add their own ellipsis and styling.
func MoreCount(n int, noun string) string {
	return fmt.Sprintf("%d more %s", n, pluralNoun(n, noun))
}

func pluralNoun(n int, noun string) string {
	if n == 1 {
		return noun
	}
	return noun + "s"
}

// DiffStatParts returns the non-zero halves of a diff stat as plain
// text, additions first. Callers style each part with their own token.
func DiffStatParts(added, removed int) []string {
	var parts []string
	if added > 0 {
		parts = append(parts, fmt.Sprintf("+%d", added))
	}
	if removed > 0 {
		parts = append(parts, fmt.Sprintf("-%d", removed))
	}
	return parts
}

// FormatDiffStat renders a diff stat as "+12 -3", empty when nothing
// changed.
func FormatDiffStat(added, removed int) string {
	switch parts := DiffStatParts(added, removed); len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	default:
		return parts[0] + " " + parts[1]
	}
}

// PadToWidth right-pads s with spaces to width, never truncating: a
// string already at or past width is returned unchanged. Padding is
// measured in cells, so ANSI sequences in s do not count.
func PadToWidth(s string, width int) string {
	if pad := width - ansi.StringWidth(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}
