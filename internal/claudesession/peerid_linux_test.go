//go:build linux

package claudesession

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadIdentityReportsWhyTheMachineIDIsUnreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	preferred := filepath.Join(dir, "machine-id")
	fallback := filepath.Join(dir, "dbus-machine-id")

	_, _, err := readIdentity([]string{preferred, fallback}, "/proc/self/ns/pid", os.Getpid())

	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorContains(t, err, "reading the machine id")
	require.ErrorContains(t, err, preferred)
	require.ErrorContains(t, err, fallback)
}

func TestReadIdentityFallsBackToTheSecondMachineID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fallback := filepath.Join(dir, "dbus-machine-id")
	require.NoError(t, os.WriteFile(fallback, []byte("0123abcd\n"), 0o600))

	domain, start, err := readIdentity([]string{filepath.Join(dir, "machine-id"), fallback}, "/proc/self/ns/pid", os.Getpid())

	require.NoError(t, err)
	require.True(t, strings.HasPrefix(domain, "linux:0123abcd:pid:["), domain)
	require.NotEmpty(t, start)
}

func TestReadIdentityReportsWhyThePIDNamespaceIsUnreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	machineID := filepath.Join(dir, "machine-id")
	require.NoError(t, os.WriteFile(machineID, []byte("0123abcd\n"), 0o600))
	link := filepath.Join(dir, "missing-ns")

	_, _, err := readIdentity([]string{machineID}, link, os.Getpid())

	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorContains(t, err, "reading the pid namespace")
	require.ErrorContains(t, err, link)
}

func TestReadIdentityReportsWhyTheStartTimeIsUnreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	machineID := filepath.Join(dir, "machine-id")
	require.NoError(t, os.WriteFile(machineID, []byte("0123abcd\n"), 0o600))

	_, _, err := readIdentity([]string{machineID}, "/proc/self/ns/pid", -1)

	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorContains(t, err, "start time of pid -1")
}
