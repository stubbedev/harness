//go:build linux

package procstart

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadMatchesProcSelfStat(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("/proc/self/stat")
	require.NoError(t, err)
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	want, err := strconv.ParseUint(fields[19], 10, 64)
	require.NoError(t, err)

	got, err := Read(os.Getpid())
	require.NoError(t, err)
	require.Equal(t, strconv.FormatUint(want, 10), got.String())
}

func TestParseStatCountsFieldsAfterTheLastParenthesis(t *testing.T) {
	t.Parallel()
	line := "42 (a) b (c)) S 1 42 42 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 987654 1000 10 18446744073709551615\n"
	got, err := parseStat([]byte(line))
	require.NoError(t, err)
	require.Equal(t, Time{ticks: 987654}, got)
}

func TestParseStatRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{
		"no parenthesis": "42 comm S 1",
		"too few fields": "42 (comm) S 1 42",
		"non-numeric":    "42 (comm) S 1 42 42 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 soon 1000",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := parseStat([]byte(line))
			require.Error(t, err)
		})
	}
}
