//go:build !windows

package main

import (
	"os"
	"time"
)

func openRescueSource(path string, _ time.Duration) (*os.File, error) {
	return os.Open(path)
}
