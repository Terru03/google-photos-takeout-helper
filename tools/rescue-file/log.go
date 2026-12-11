package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Terru03/google-photos-takeout-helper/tools/internal/rescueid"
)

func openRescueLog(path string, state *rescueState, resumed bool) (*os.File, error) {
	log, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_APPEND|os.O_RDWR, 0o644)
	existing := errors.Is(err, os.ErrExist)
	if existing && resumed {
		log, err = os.OpenFile(path, os.O_APPEND|os.O_RDWR, 0)
	}
	if err != nil {
		return nil, err
	}
	id, err := rescueid.SingleLinkID(log)
	if err == nil && existing {
		switch {
		case state.LogID != "" && state.LogID != id:
			err = errors.New("rescue log identity changed since checkpoint")
		case state.LogID == "" && !legacyLogMatches(log, state):
			err = errors.New("unrecognised rescue log, preserve it separately before resuming")
		}
	}
	if err != nil {
		log.Close()
		return nil, err
	}
	state.LogID = id
	return log, nil
}

// Older checkpoints lack a log ID. Only accept the original start record for
// the same source, target and size before binding an existing log.
func legacyLogMatches(log *os.File, state *rescueState) bool {
	scanner := bufio.NewScanner(log)
	if !scanner.Scan() {
		return false
	}
	stamp, record, ok := strings.Cut(scanner.Text(), " ")
	if !ok {
		return false
	}
	prefix := fmt.Sprintf("start source=%q target=%q size=%d ", state.Source, state.Target, state.SourceSize)
	_, err := time.Parse(time.RFC3339Nano, stamp)
	return err == nil && strings.HasPrefix(record, prefix)
}
