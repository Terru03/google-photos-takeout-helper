//go:build linux

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func publishExclusive(temp, path string) error {
	err := unix.Renameat2(unix.AT_FDCWD, temp, unix.AT_FDCWD, path, unix.RENAME_NOREPLACE)
	// Older kernels and filesystems may support only hard-link publication.
	if err == unix.ENOSYS || err == unix.EINVAL || err == unix.EOPNOTSUPP {
		return os.Link(temp, path)
	}
	return err
}
