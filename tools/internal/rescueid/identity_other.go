//go:build !unix && !windows

package rescueid

import "errors"

func inspect(file Handle) (string, uint64, error) {
	return "", 0, errors.New("persistent rescue file identity is unavailable on this platform")
}
