package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFreshRescueRejectsOrphanLog(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.zip")
	target := filepath.Join(dir, "target.zip")
	log := target + ".rescue.log"
	for _, path := range []string{source, log} {
		if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := rescueChild(t, dir, "forward").CombinedOutput(); err == nil || !bytes.Contains(out, []byte("log")) {
		t.Fatalf("orphan log accepted: %v %s", err, out)
	}
	if got, err := os.ReadFile(log); err != nil || string(got) != "original" {
		t.Fatalf("orphan log changed: %q %v", got, err)
	}
	for _, path := range []string{target, target + ".rescue-state.json"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected output at %s: %v", path, err)
		}
	}
}

func TestResumeRejectsReplacedLogWithoutPublishingState(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.zip")
	target := filepath.Join(dir, "target.zip")
	log := target + ".rescue.log"
	path := target + ".rescue-state.json"
	if err := os.WriteFile(source, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := rescueChild(t, dir, "forward").CombinedOutput(); err != nil {
		t.Fatalf("initial rescue failed: %v %s", err, out)
	}
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(before, []byte("log_id")) {
		t.Fatalf("missing log identity: %v", err)
	}
	if err := os.Rename(log, log+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := rescueChild(t, dir, "forward").CombinedOutput(); err == nil || !bytes.Contains(out, []byte("log identity")) {
		t.Fatalf("replaced log accepted: %v %s", err, out)
	}
	if got, err := os.ReadFile(log); err != nil || string(got) != "unrelated" {
		t.Fatalf("replacement modified: %q %v", got, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(before, got) {
		t.Fatalf("checkpoint modified: %v", err)
	}
}

func TestLegacyLogRequiresMatchingRecordAndSingleLink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.log")
	state := &rescueState{Source: "archive.zip", Target: "recovered.zip", SourceSize: 32}
	if err := os.WriteFile(path, []byte("private content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if log, err := openRescueLog(path, state, true); err == nil {
		log.Close()
		t.Fatal("unrelated legacy log accepted")
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	logLine(f, "start source=%q target=%q size=%d resumed=false", state.Source, state.Target, state.SourceSize)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	log, err := openRescueLog(path, state, true)
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	if state.LogID == "" {
		t.Fatal("matching log was not bound")
	}
	if err := os.Link(path, path+".link"); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if log, err := openRescueLog(path, state, true); err == nil {
		log.Close()
		t.Fatal("accepted a log with another hard link")
	}
}
