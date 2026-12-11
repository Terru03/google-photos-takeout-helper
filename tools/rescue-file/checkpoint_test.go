package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

type checkpointSyncFunc func() error

func (f checkpointSyncFunc) ReadAt([]byte, int64) (int, error) {
	return 0, errors.New("unexpected read")
}

func (f checkpointSyncFunc) Sync() error { return f() }

func TestCheckpointDoesNotAdvanceOnTargetSyncFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	state := &rescueState{Version: 1, SourceSize: 65536, Phase: "coarse", BlockSize: 65536}
	ok := checkpointSyncFunc(func() error { return nil })
	if err := saveState(path, state, ok); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state.Offset = 65536
	syncErr := errors.New("simulated flush failure")
	if err := saveState(path, state, checkpointSyncFunc(func() error { return syncErr })); !errors.Is(err, syncErr) {
		t.Fatalf("expected sync error, got %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("checkpoint advanced despite failed target flush")
	}
	if err := saveState(path, state, ok); err != nil {
		t.Fatal(err)
	}
	after, err = os.ReadFile(path)
	if err != nil || bytes.Equal(before, after) {
		t.Fatalf("checkpoint replacement failed: %v", err)
	}
}

func TestCheckpointPublishesOnlyAfterTargetSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	state := &rescueState{Version: 1, SourceSize: 65536, Phase: "coarse", BlockSize: 65536}
	if err := saveState(path, state, checkpointSyncFunc(func() error {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("checkpoint visible before target sync: %v", err)
		}
		return nil
	})); err != nil {
		t.Fatal(err)
	}
}

type stoppingSource struct {
	*bytes.Reader
	stop *atomic.Bool
}

func (s stoppingSource) ReadAt(p []byte, off int64) (int, error) {
	n, err := s.Reader.ReadAt(p, off)
	s.stop.Store(true)
	return n, err
}

func (s stoppingSource) Close() error { return nil }

func TestCoarseStopAndResumeFromCheckpoint(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.zip")
	targetPath := filepath.Join(dir, "target.zip")
	statePath := filepath.Join(dir, "state.json")
	data := bytes.Repeat([]byte{0xAB, 0xCD, 0xEF}, 50000)
	if err := os.WriteFile(sourcePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	state, resumed, err := loadOrMakeState(statePath, sourcePath, targetPath, info, 65536)
	if err != nil || resumed {
		t.Fatalf("new state: resumed=%t err=%v", resumed, err)
	}
	dst, err := os.Create(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := bindRescueFiles(state, "test-source", dst, false); err != nil {
		t.Fatal(err)
	}
	if err := dst.Truncate(info.Size()); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "rescue.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if err := saveState(statePath, state, dst); err != nil {
		t.Fatal(err)
	}
	var progress progressState
	var stop atomic.Bool
	src := stoppingSource{bytes.NewReader(data), &stop}
	if err := runCoarse(src, dst, statePath, log, state, &progress, &stop, 65536); !errors.Is(err, errStopped) {
		t.Fatalf("expected requested stop, got %v", err)
	}
	if state.Offset != 65536 {
		t.Fatalf("unexpected stop offset %d", state.Offset)
	}
	if err := saveState(statePath, state, dst); err != nil {
		t.Fatal(err)
	}
	state, resumed, err = loadOrMakeState(statePath, sourcePath, targetPath, info, 65536)
	if err != nil || !resumed || state.Offset != 65536 {
		t.Fatalf("resume failed: state=%+v resumed=%t err=%v", state, resumed, err)
	}
	if err := bindRescueFiles(state, "test-source", dst, true); err != nil {
		t.Fatal(err)
	}
	stop.Store(false)
	// A real file reader does not request another stop.
	reader, err := os.Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := runRescue(reader, dst, statePath, log, state, &progress, &stop, blockSizes{coarse: 65536, reverse: 65536}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(targetPath)
	if err != nil || !bytes.Equal(got, data) || state.Phase != "done" {
		t.Fatalf("recovered file differs or incomplete: phase=%s err=%v", state.Phase, err)
	}
}

func TestValidateStateRejectsInvalidResume(t *testing.T) {
	valid := rescueState{Version: 1, SourceSize: 131072, Phase: "refine", BlockSize: 65536,
		Ranges: []byteRange{{Start: 65536, Size: 65536}, {Start: 0, Size: 65536}},
		RangeIndex: 1, NextRanges: []byteRange{{Start: 65536, Size: 65536}}}
	if err := validateState(&valid); err != nil {
		t.Fatalf("valid reverse-order ranges rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*rescueState)
	}{
		{"unknown phase", func(s *rescueState) { s.Phase = "mystery" }},
		{"negative index", func(s *rescueState) { s.RangeIndex = -1 }},
		{"cursor past range", func(s *rescueState) { s.RangeOffset = 65537 }},
		{"unknown refine block", func(s *rescueState) { s.BlockSize = 1024 }},
		{"out of bounds range", func(s *rescueState) { s.Ranges = []byteRange{{Start: 131071, Size: 2}} }},
		{"overlap", func(s *rescueState) { s.Ranges = []byteRange{{Start: 0, Size: 65536}, {Start: 0, Size: 65536}} }},
		{"unprocessed next range", func(s *rescueState) { s.NextRanges = []byteRange{{Start: 0, Size: 512}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := valid
			tc.edit(&state)
			if err := validateState(&state); err == nil {
				t.Fatal("invalid checkpoint accepted")
			}
		})
	}
}
