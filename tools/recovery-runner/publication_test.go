package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunnerOutputPathsPairDistinctRunsWithinOneSecond(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	log, report := runnerOutputPaths(dir, now)
	otherLog, otherReport := runnerOutputPaths(dir, now)
	id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(log), "runner-"), ".log")
	if log == otherLog || report == otherReport || report != filepath.Join(dir, "queue-"+id+".json") {
		t.Fatalf("unexpected output paths %q %q %q %q", log, report, otherLog, otherReport)
	}
}

func TestPublicationPreservesLateConflictsAndCleansFailedWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "queue.json")
	failed := errors.New("simulated disk failure")
	err := publishNewFile(path, func(output *os.File) error {
		if _, err := output.WriteString("partial"); err != nil {
			return err
		}
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("failed write left files behind: %v %v", entries, err)
	}
	err = publishNewFile(path, func(output *os.File) error {
		if _, err := output.WriteString("complete"); err != nil {
			return err
		}
		return os.WriteFile(path, []byte("another run"), 0o600)
	})
	if data, readErr := os.ReadFile(path); err == nil || readErr != nil || string(data) != "another run" {
		t.Fatalf("overwrote late destination: %q %v %v", data, err, readErr)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("conflict left temporary files behind: %v %v", entries, err)
	}
}

func TestReportAndArchiveRefuseOccupiedPaths(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "state")
	writeIdentifiedFile(t, source, []byte("new state"))
	for _, name := range []string{"queue.json", "archive.json"} {
		path := filepath.Join(dir, name)
		writeIdentifiedFile(t, path, []byte("unrelated"))
		var err error
		if name == "queue.json" {
			err = writeJSONFile(path, deferredReport{})
		} else {
			err = copyFile(source, path)
		}
		if got, readErr := os.ReadFile(path); err == nil || readErr != nil || string(got) != "unrelated" {
			t.Errorf("%s conflict: write=%v read=%v content=%q", name, err, readErr, got)
		}
	}
}

func TestQueueReportDoesNotTouchPredictableTemporaryPath(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "queue.json")
	private := filepath.Join(dir, "original")
	writeIdentifiedFile(t, private, []byte("keep"))
	if err := os.Link(private, report+".tmp"); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := writeJSONFile(report, deferredReport{Processed: 2}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{private, report + ".tmp"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
			t.Errorf("modified %s: %q %v", path, data, err)
		}
	}
	if data, err := os.ReadFile(report); err != nil || !bytes.Contains(data, []byte(`"processed": 2`)) {
		t.Fatalf("missing report: %q %v", data, err)
	}
}

func TestArchiveConflictRetainsRecoverySet(t *testing.T) {
	for _, suffix := range []string{".rescue-state.json", ".rescue.log"} {
		t.Run(suffix, func(t *testing.T) {
			dir, archive := t.TempDir(), t.TempDir()
			source := filepath.Join(t.TempDir(), "original.zip")
			target := filepath.Join(dir, "recovered.zip")
			id := writeIdentifiedFile(t, source, []byte("zip"))
			info, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			state := rescueState{Version: 2, Phase: "done", Source: source, Target: target,
				SourceID: id, SourceSize: info.Size(), SourceModTime: info.ModTime().UnixNano()}
			files := []recoveryFile{{path: target}, {path: target + ".rescue-state.json"}, {path: target + ".rescue.log"}}
			for i := range files {
				files[i].id = writeIdentifiedFile(t, files[i].path, []byte("zip"))
			}
			conflict := filepath.Join(archive, filepath.Base(target)+suffix)
			writeIdentifiedFile(t, conflict, []byte("preserve"))
			if err := archiveAndClean(dir, archive, source, state, files); err == nil {
				t.Fatal("removed recovery files despite an archive conflict")
			}
			if data, err := os.ReadFile(conflict); err != nil || string(data) != "preserve" {
				t.Fatalf("overwrote conflict: %q %v", data, err)
			}
			if entries, err := os.ReadDir(archive); err != nil || len(entries) != 1 {
				t.Fatalf("unexpected partial archive: %v %v", entries, err)
			}
			for i := range files {
				if err := files[i].check(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
