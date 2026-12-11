package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Terru03/google-photos-takeout-helper/tools/internal/rescueid"
)

func sameRescuePath(a, b string) bool {
	return a == b || (runtime.GOOS == "windows" && strings.EqualFold(a, b))
}

// The target stays open across checkpoint replacements. The OS releases its
// lock on process exit, including a watchdog kill, without a stale lock file.
func openRescueTarget(target, statePath, logPath string) (*os.File, bool, error) {
	_, err := os.Lstat(statePath)
	existing := err == nil
	if !existing && !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	flags := os.O_RDWR
	if !existing {
		if _, err := os.Lstat(logPath); !errors.Is(err, os.ErrNotExist) {
			return nil, false, fmt.Errorf("cannot start a new rescue with an existing or inaccessible log: %s", logPath)
		}
		flags |= os.O_CREATE | os.O_EXCL
	}
	dst, err := os.OpenFile(target, flags, 0o644)
	if err != nil {
		return nil, false, err
	}
	if err := lockTarget(dst); err != nil {
		dst.Close()
		return nil, false, fmt.Errorf("cannot lock rescue target %s for exclusive recovery: %w", target, err)
	}
	return dst, existing, nil
}

// Resolve parent aliases even when the target and checkpoint do not exist yet.
// Existing writable paths must be ordinary files and distinct from each other.
func checkRescuePaths(source, target, state, log string) error {
	var paths []string
	var infos []os.FileInfo
	for i, path := range []string{source, target, state, log} {
		parent, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return err
		}
		canonical := filepath.Join(parent, filepath.Base(path))
		var info os.FileInfo
		if i == 0 {
			info, err = os.Stat(path)
		} else {
			info, err = os.Lstat(path)
		}
		if err != nil && (i == 0 || !errors.Is(err, os.ErrNotExist)) {
			return err
		}
		if info != nil && !info.Mode().IsRegular() {
			return fmt.Errorf("unsafe rescue path: %s", path)
		}
		for j, previous := range paths {
			if sameRescuePath(canonical, previous) || (info != nil && infos[j] != nil && os.SameFile(info, infos[j])) {
				return errors.New("source, target, state and log must be distinct files")
			}
		}
		paths = append(paths, canonical)
		infos = append(infos, info)
	}
	return nil
}

// A crash may leave writes beyond the last checkpoint. The target's mtime
// therefore cannot be used to reject a resume.
func bindRescueFiles(state *rescueState, sourceID string, dst *os.File, resumed bool) error {
	targetID, err := rescueid.SingleLinkID(dst)
	if err != nil {
		return err
	}
	if sourceID == targetID {
		return errors.New("source and target refer to the same file")
	}
	if resumed && state.Version == stateVersion {
		if sourceID != state.SourceID {
			return errors.New("source identity changed since checkpoint")
		}
		if targetID != state.TargetID {
			return errors.New("target identity changed since checkpoint")
		}
		digest, err := checkpointChecksum(*state, dst)
		if err != nil {
			return err
		}
		if digest != state.Checksum {
			return errors.New("checkpoint or target identity checksum mismatch")
		}
		return nil
	}
	state.Version = stateVersion
	state.SourceID, state.TargetID = sourceID, targetID
	return nil
}

// Cover the state and bounded samples of committed bytes. Sampling supplements
// the OS file IDs on filesystems that reuse them. Never sample pending writes,
// which may already have succeeded before an interrupted checkpoint.
func checkpointChecksum(state rescueState, dst io.ReaderAt) (string, error) {
	state.Checksum = ""
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(state); err != nil {
		return "", err
	}
	spans := []byteRange{{Size: state.SourceSize}}
	if state.Phase == "coarse" || state.Phase == "reverse" {
		spans[0].Size = state.Offset
		if state.Phase == "reverse" {
			spans = append(spans, byteRange{Start: state.ReverseOffset, Size: state.SourceSize - state.ReverseOffset})
		}
	}
	var buf [4096]byte
	for _, span := range spans {
		n := min64(int64(len(buf)), span.Size)
		if n == 0 {
			continue
		}
		last := span.Start + span.Size - n
		previous := int64(-1)
		for _, at := range []int64{span.Start, span.Start + (span.Size-n)/2, last} {
			if at == previous {
				continue
			}
			previous = at
			if state.Phase == "refine" && overlapsPending(state.Ranges[state.RangeIndex:], at, n) {
				continue
			}
			if _, err := dst.ReadAt(buf[:n], at); err != nil {
				return "", fmt.Errorf("read target checkpoint sample at %d: %w", at, err)
			}
			h.Write(buf[:n])
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func overlapsPending(ranges []byteRange, at, size int64) bool {
	for _, r := range ranges {
		if at < r.Start+r.Size && at+size > r.Start {
			return true
		}
	}
	return false
}
