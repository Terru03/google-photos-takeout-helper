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

	"github.com/Terru03/google-photos-takeout-helper/tools/internal/rescueid"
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
		{"date warning", `{"zipPath":"test.zip","status":"completed_with_review","summary":{"totalMedia":1,"outputMedia":1,"suspiciousDates":1}}`, true},
		{"old preview", `{"zipPath":"test.zip","status":"completed","summary":{"totalMedia":1,"outputMedia":0}}`, false},
		{"failed verification", `{"zipPath":"test.zip","status":"completed_with_review","summary":{"metadataVerificationFailures":1}}`, false},
		{"failed output", `{"zipPath":"test.zip","status":"completed_with_review","summary":{"errors":1}}`, false},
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
	file := recoveryFile{path: target}
	if err := file.check(); err != nil {
		t.Fatal(err)
	}
	info := file.info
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
	check(row, false)
	row.Summary = &manifestSummary{TotalMedia: 1, OutputMedia: 1}
	check(row, true)
	review := row
	review.Status = "completed_with_review"
	review.Summary = &manifestSummary{TotalMedia: 1}
	check(review, false)
	review.Summary.OutputMedia = 1
	check(review, true)
	review.Summary.TotalMedia = 2
	check(review, false)
	review.Summary.TotalMedia = 1
	review.Summary.Errors = 1
	check(review, false)
	review.Summary.Errors = 0
	review.Error = "write failed"
	check(review, false)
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
	if err := file.check(); err == nil {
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

func writeIdentifiedFile(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	id, err := rescueid.ID(f)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestArchivedSkipChecksSourceIdentity(t *testing.T) {
	cfg := config{recoveryDir: t.TempDir(), outputDir: t.TempDir()}
	archive := t.TempDir()
	source := filepath.Join(t.TempDir(), "takeout-A.zip")
	target := filepath.Join(cfg.recoveryDir, "takeout-A.recovered.zip")
	id := writeIdentifiedFile(t, source, []byte("original"))
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	state := rescueState{Version: 2, Phase: "done", Source: source, SourceID: id, Target: target,
		TargetID: "archived", SourceSize: info.Size(), SourceModTime: info.ModTime().UnixNano()}
	if err := writeJSONFile(filepath.Join(archive, filepath.Base(target)+".rescue-state.json"), state); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(cfg.outputDir, ".gtf", "batch")
	if err := os.MkdirAll(batch, 0o700); err != nil {
		t.Fatal(err)
	}
	row, err := json.Marshal(manifestEntry{ZipPath: target, Status: "completed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(batch, "manifest.jsonl"), row, 0o600); err != nil {
		t.Fatal(err)
	}
	job := zipJob{Source: source}
	if err := processZip(t.Context(), cfg, archive, ioDiscard{}, job); err != nil {
		t.Fatalf("original archive was not recognised: %v", err)
	}
	if err := os.Rename(source, source+".original"); err != nil {
		t.Fatal(err)
	}
	writeIdentifiedFile(t, source, []byte("replaced"))
	if err := os.Chtimes(source, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := processZip(t.Context(), cfg, archive, ioDiscard{}, job); !errors.Is(err, errDeferZip) {
		t.Fatalf("same-size source replacement was not deferred: %v", err)
	}
}

func TestRecoveryCleanupRechecksAllFiles(t *testing.T) {
	for _, change := range []string{"none", "missing source", "source", "target", "log", "legacy log"} {
		t.Run(change, func(t *testing.T) {
			dir, archive := t.TempDir(), t.TempDir()
			source := filepath.Join(t.TempDir(), "original.zip")
			target := filepath.Join(dir, "recovered.zip")
			state := rescueState{Version: 2, Phase: "done", Source: source, Target: target}
			state.SourceID = writeIdentifiedFile(t, source, []byte("original"))
			state.TargetID = writeIdentifiedFile(t, target, []byte("original"))
			state.LogID = writeIdentifiedFile(t, target+".rescue.log", []byte("original"))
			info, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			state.SourceSize, state.SourceModTime = info.Size(), info.ModTime().UnixNano()
			if change == "legacy log" {
				state.LogID = ""
			}
			if err := writeJSONFile(target+".rescue-state.json", state); err != nil {
				t.Fatal(err)
			}
			files := []recoveryFile{
				{path: target, id: state.TargetID},
				{path: target + ".rescue-state.json"},
				{path: target + ".rescue.log", id: state.LogID},
			}
			for i := range files {
				if err := files[i].check(); err != nil {
					t.Fatal(err)
				}
			}
			if change == "none" {
				if err := archiveAndClean(dir, archive, source, state, files); err != nil {
					t.Fatal(err)
				}
				if err := requireEmptyDir(dir); err != nil || !fileExists(source) {
					t.Fatalf("unexpected cleanup result: %v", err)
				}
				return
			}
			path := source
			switch change {
			case "target":
				path = target
			case "log", "legacy log":
				path = target + ".rescue.log"
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path, path+".original"); err != nil {
				t.Fatal(err)
			}
			if change != "missing source" {
				writeIdentifiedFile(t, path, []byte("replaced"))
				if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			if err := archiveAndClean(dir, archive, source, state, files); err == nil {
				t.Fatal("unsafe cleanup succeeded")
			}
			if err := requireEmptyDir(archive); err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				if !fileExists(file.path) {
					t.Fatalf("removed %s after a change", file.path)
				}
				if file.path == path && file.id != "" {
					fresh := recoveryFile{path: file.path, id: file.id}
					if err := fresh.check(); err == nil {
						t.Fatal("fresh snapshot accepted a replacement despite the saved ID")
					}
				}
			}
		})
	}
}
