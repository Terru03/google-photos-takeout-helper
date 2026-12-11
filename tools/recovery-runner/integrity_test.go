package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProcessZipRevalidatesCompletedTarget(t *testing.T) {
	cfg := config{
		recoveryDir: t.TempDir(),
		workDir:     t.TempDir(),
		stagingDir:  t.TempDir(),
		outputDir:   t.TempDir(),
		rescueTool:  filepath.Join(t.TempDir(), "rescue-file.exe"),
		cliTool:     filepath.Join(t.TempDir(), "missing-processor.exe"),
		coarseBlock: "64K",
		readTimeout: 5 * time.Second,
		stallLimit:  30 * time.Second,
		zipLimit:    time.Minute,
		stopGrace:   5 * time.Second,
	}
	if output, err := exec.Command("go", "build", "-o", cfg.rescueTool, "../rescue-file").CombinedOutput(); err != nil {
		t.Fatalf("build rescue-file: %v\n%s", err, output)
	}
	source := filepath.Join(t.TempDir(), "takeout-test.zip")
	target := filepath.Join(cfg.recoveryDir, "takeout-test.recovered.zip")
	archive := t.TempDir()
	data := bytes.Repeat([]byte{0x81, 0x42}, 40000)
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	job := zipJob{Index: 1, Total: 1, Attempt: 1, Source: source}
	var out bytes.Buffer
	if err := runRescueCommand(ctx, cfg, &out, job, source, target, "", false); err != nil {
		t.Fatalf("initial rescue: %v\n%s", err, out.String())
	}

	// A valid completed target reaches processing. The intentionally absent
	// processor stops the test there and leaves the rescue for a second run.
	out.Reset()
	err := processZip(ctx, cfg, archive, &out, job)
	if !errors.Is(err, errDeferZip) || !strings.Contains(out.String(), "mode=resume-done") ||
		!strings.Contains(out.String(), "RUN "+cfg.cliTool+" ") {
		t.Fatalf("valid rescue did not reach processor: %v\n%s", err, out.String())
	}

	// Keep the old file alive so the filesystem cannot recycle its ID.
	original := target + ".original"
	if err := os.Rename(target, original); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, bytes.Repeat([]byte{0x3F}, len(data)), 0o600); err != nil {
		t.Fatal(err)
	}
	before := make(map[string][]byte)
	for _, path := range []string{source, original, target, target + ".rescue-state.json", target + ".rescue.log"} {
		before[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(before[original], data) {
		t.Fatal("initial rescue differs from source")
	}
	out.Reset()
	err = processZip(ctx, cfg, archive, &out, job)
	if !errors.Is(err, errDeferZip) || !strings.Contains(out.String(), "mode=resume-done") ||
		strings.Contains(out.String(), "PROCESS ") || strings.Contains(out.String(), cfg.cliTool) {
		t.Fatalf("replacement was not deferred before processing: %v\n%s", err, out.String())
	}
	for path, want := range before {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Errorf("changed %s after rejection: %v", path, err)
		}
	}
	if err := requireEmptyDir(archive); err != nil {
		t.Fatal(err)
	}
}

func TestManifestSuccessfulRequiresCompleteRead(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".gtf", "batch", "manifest.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const success = `{"zipPath":"test.zip","status":"completed"}` + "\n"
	for _, tc := range []struct {
		name string
		rows string
		want bool
	}{
		{"completed", success, true},
		{"review", `{"zipPath":"test.zip","status":"completed_with_review"}`, true},
		{"different case", `{"zipPath":"TEST.zip","status":"completed"}`, runtime.GOOS == "windows"},
		{"later failure", success + `{"zipPath":"test.zip","status":"failed"}`, false},
		{"truncated", success + `{"zipPath":`, false},
		{"missing path", success + `{"status":"failed"}`, false},
		{"missing status", success + `{"zipPath":"test.zip"}`, false},
		{"scanner error", success + strings.Repeat(" ", 4*1024*1024) + `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.rows), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := manifestSuccessful(root, "test.zip", nil); got != tc.want {
				t.Fatalf("manifestSuccessful = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCleanupRequiresCurrentManifestAndUnchangedTarget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "test.zip")
	path := filepath.Join(root, ".gtf", "batch", "manifest.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := snapshotFile(target)
	if err != nil {
		t.Fatal(err)
	}
	row := manifestEntry{ZipPath: target, ZipSize: info.Size(), ZipModified: info.ModTime().UTC(), Status: "completed"}
	check := func(entry manifestEntry, want bool) {
		t.Helper()
		data, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if manifestSuccessful(root, target, info) != want {
			t.Fatalf("unexpected cleanup decision for %+v", entry)
		}
	}
	check(row, true)
	old := row
	old.ZipModified = old.ZipModified.Add(-time.Hour)
	check(old, false)
	old = row
	old.ZipSize++
	check(old, false)

	if err := os.Rename(target, target+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(target, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if unchangedFile(target, info) {
		t.Fatal("same-size replacement is eligible for cleanup")
	}
}

func TestArchiveCannotOverwriteItsOwnSource(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.json")
	if err := os.WriteFile(path, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(path, path); err == nil {
		t.Fatal("archive accepted its own source")
	}
	archive := filepath.Join(root, "archived.json")
	if err := copyFile(path, archive); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(archive); err != nil || string(got) != "preserve" {
		t.Fatalf("archive content mismatch: %q %v", got, err)
	}
}

func TestArchivedRescueMustMatchCurrentSource(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "original.zip")
	target := filepath.Join(dir, "recovered.zip")
	if err := os.WriteFile(source, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	state := rescueState{Version: 1, Phase: "done", Source: source, Target: target,
		SourceModTime: info.ModTime().UnixNano(), SourceSize: info.Size()}
	if !state.matchesSource(source, target) || state.matchesSource(source, target+".other") {
		t.Fatal("incorrect archived path decision")
	}
	if err := os.WriteFile(source, []byte("different source"), 0o600); err != nil {
		t.Fatal(err)
	}
	if state.matchesSource(source, target) {
		t.Fatal("archived success would skip a different source")
	}
}
