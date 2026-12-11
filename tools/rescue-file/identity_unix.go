//go:build unix

package main

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/unix"
)

func rescueID(file interface{ Fd() uintptr }) (string, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &st)
	runtime.KeepAlive(file)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("unix:%x:%x", st.Dev, st.Ino), nil
}
