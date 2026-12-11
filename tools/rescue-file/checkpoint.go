package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type checkpointTarget interface {
	io.ReaderAt
	Sync() error
}

// saveState publishes a cursor only after its destination writes are durable.
// The temporary file lives on the same filesystem as the checkpoint and is
// flushed and closed before replacement. A failed data sync cannot advance
// the checkpoint, including at a phase boundary or a requested stop.
func saveState(path string, state *rescueState, dst checkpointTarget) error {
	if err := dst.Sync(); err != nil {
		return fmt.Errorf("sync target before checkpoint: %w", err)
	}
	if state.Version == stateVersion {
		digest, err := checkpointChecksum(*state, dst)
		if err != nil {
			return err
		}
		state.Checksum = digest
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return replaceCheckpoint(tmp.Name(), path)
}
