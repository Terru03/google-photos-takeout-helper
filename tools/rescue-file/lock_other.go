//go:build !windows && !unix

package main

import (
	"errors"
	"os"
)

func lockTarget(*os.File) error {
	return errors.New("target locking is unavailable on this platform")
}
