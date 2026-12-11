//go:build !windows && !linux

package main

import "os"

func publishExclusive(temp, path string) error {
	// Linking the completed file fails atomically if a destination exists.
	// Filesystems without this guarantee must retain the live recovery set.
	return os.Link(temp, path)
}
