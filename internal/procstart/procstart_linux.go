//go:build linux

package procstart

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
)

// Time is when a process started, in clock ticks since boot. Two
// processes that share a pid never share a start time.
type Time struct{ ticks uint64 }

// String formats the start time as /proc/<pid>/stat writes it.
func (t Time) String() string { return strconv.FormatUint(t.ticks, 10) }

// Read returns the start time of the process with this pid, from field
// 22 of /proc/<pid>/stat.
func Read(pid int) (Time, error) {
	path := "/proc/" + strconv.Itoa(pid) + "/stat"
	data, err := os.ReadFile(path)
	if err != nil {
		return Time{}, fmt.Errorf("reading start time of pid %d: %w", pid, err)
	}
	t, err := parseStat(data)
	if err != nil {
		return Time{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	return t, nil
}

func parseStat(data []byte) (Time, error) {
	_, rest, found := bytes.CutLast(data, []byte(")"))
	if !found {
		return Time{}, fmt.Errorf("no closing parenthesis after the command name in %q", data)
	}
	const startTimeField = 22 - 3
	fields := bytes.Fields(rest)
	if len(fields) <= startTimeField {
		return Time{}, fmt.Errorf("%d fields after the command name, want more than %d", len(fields), startTimeField)
	}
	ticks, err := strconv.ParseUint(string(fields[startTimeField]), 10, 64)
	if err != nil {
		return Time{}, fmt.Errorf("start time field: %w", err)
	}
	return Time{ticks: ticks}, nil
}
