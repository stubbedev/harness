//go:build windows

package procalive

import "golang.org/x/sys/windows"

// Alive reports whether a process with this id is running: one that
// has exited but whose handle is still held elsewhere opens, so its
// handle is also checked for being signaled.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}
