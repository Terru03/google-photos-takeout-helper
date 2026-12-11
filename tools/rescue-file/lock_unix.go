//go:build unix

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockTarget(dst *os.File) error {
	return unix.FcntlFlock(dst.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK})
}
