//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func lockTarget(dst *os.File) error {
	// Lock one byte beyond the maximum addressable content. Windows enforces
	// byte locks on reads too, so leave the ZIP itself available to readers.
	at := windows.Overlapped{OffsetHigh: 0x7fffffff, Offset: 0xffffffff}
	return windows.LockFileEx(windows.Handle(dst.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &at)
}
