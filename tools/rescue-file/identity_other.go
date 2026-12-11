//go:build !unix && !windows

package main

import "errors"

func rescueID(file interface{ Fd() uintptr }) (string, error) {
	return "", errors.New("persistent rescue file identity is unavailable on this platform")
}
