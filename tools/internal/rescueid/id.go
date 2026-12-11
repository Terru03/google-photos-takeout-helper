// Package rescueid identifies open files across recovery and processing.
package rescueid

import "fmt"

type Handle interface{ Fd() uintptr }

func ID(file Handle) (string, error) {
	id, _, err := inspect(file)
	return id, err
}

// SingleLinkID rejects writable files shared with another path.
func SingleLinkID(file Handle) (string, error) {
	id, links, err := inspect(file)
	if err != nil {
		return "", err
	}
	if links != 1 {
		return "", fmt.Errorf("expected exactly one hard link, found %d", links)
	}
	return id, nil
}
