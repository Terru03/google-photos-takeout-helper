package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Terru03/google-photos-takeout-helper/internal/fixer"
)

func TestPreviewAndImportHaveIndependentHistory(t *testing.T) {
	source, work, staging, output := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	zipPath := filepath.Join(source, "takeout-001.zip")
	writeTestZip(t, zipPath, map[string]string{
		"Takeout/Google Photos/Photos from 2024/image.jpg": "test image",
	})
	opts := Options{ZipRoots: []string{source}, WorkDir: work, StagingOutputDir: staging,
		OutputDir: output, SafetyMarginBytes: 1}
	run := func(dry bool) Result {
		t.Helper()
		opts.ProcessOptions.DryRun = dry
		opts.ProcessOptions.CreateMotionPhotos = dry // a preview cannot launch a merge
		r, err := Run(t.Context(), opts)
		if err != nil {
			t.Fatalf("dry=%v: %v", dry, err)
		}
		if dry && (r.Planned != 1 || r.Skipped != 0 || r.Processed+r.CompletedWithReview != 0 || r.MotionMerge != nil) {
			t.Fatalf("unexpected preview: %+v", r)
		}
		return r
	}
	mediaCount := func() int {
		t.Helper()
		n := 0
		err := filepath.WalkDir(output, func(path string, d os.DirEntry, err error) error {
			if err == nil && filepath.Ext(path) == ".jpg" {
				data, readErr := os.ReadFile(path)
				if readErr != nil || string(data) != "test image" {
					t.Fatalf("wrong media at %s: %v", path, readErr)
				}
				n++
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	manifest := manifestPath(output)
	state := filepath.Join(output, ".gtf", "state.jsonl")
	for range 2 {
		r := run(true)
		if r.ManifestPath == manifest || readLatestManifestEntry(t, r.ManifestPath).Status != statusDryRun || mediaCount() != 0 {
			t.Fatal("preview created media or recorded an import")
		}
		for _, path := range []string{manifest, state} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("preview touched %s: %v", path, err)
			}
		}
	}
	if r := run(false); r.Processed+r.CompletedWithReview != 1 || r.Skipped != 0 || mediaCount() != 1 {
		t.Fatalf("real import did not produce exactly one file: %+v", r)
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			t.Fatalf("missing %s: %v", path, err)
		}
		return data
	}
	oldManifest, oldState := read(manifest), read(state)
	run(true)
	if !bytes.Equal(oldManifest, read(manifest)) || !bytes.Equal(oldState, read(state)) {
		t.Fatal("preview changed a previous import")
	}
	if r := run(false); r.Skipped != 1 || mediaCount() != 1 {
		t.Fatalf("repeat import duplicated media: %+v", r)
	}
	assertNoTempDirs(t, work)
	assertNoTempDirs(t, staging)
}

func TestLegacyPreviewCannotSkipImport(t *testing.T) {
	item := ZipItem{Fingerprint: "archive"}
	for _, status := range []string{statusCompleted, statusCompletedReview} {
		entry := manifestEntryFor(item, "output", status)
		entry.Summary = &fixer.RunReportSummary{TotalMedia: 1}
		m := Manifest{latest: map[string]ManifestEntry{item.Fingerprint: entry}}
		if m.AlreadySuccessful(item) {
			t.Fatal("an old preview with zero outputs authorised a skip")
		}
		entry.Summary.OutputMedia = 1
		if !m.AlreadySuccessful(item) {
			t.Fatal("a completed import should resume")
		}
	}
}

func TestRealImportRejectsStaleReport(t *testing.T) {
	for _, preview := range []bool{true, false} {
		source, work, output := t.TempDir(), t.TempDir(), t.TempDir()
		writeTestZip(t, filepath.Join(source, "takeout-001.zip"), map[string]string{
			"Takeout/Google Photos/Photos from 2024/image.jpg": "test image",
		})
		report := filepath.Join(output, ".gtf", "reports", "latest.json")
		if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
			t.Fatal(err)
		}
		wrong := fixer.RunReport{SourceRoot: "old-extraction"}
		if preview {
			wrong.SourceRoot = ""
			wrong.Options.DryRun = true
		}
		data, err := json.Marshal(&wrong)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(report, data, 0o600); err != nil {
			t.Fatal(err)
		}
		opts := Options{ZipRoots: []string{source}, WorkDir: work, OutputDir: output, SafetyMarginBytes: 1,
			Process: func(_ context.Context, _, _ string, progress chan<- fixer.Progress, _ fixer.ProcessOptions) error {
				close(progress)
				return nil
			},
		}
		r, err := Run(t.Context(), opts)
		if err == nil || r.Failed != 1 || readLatestManifestEntry(t, manifestPath(output)).Status != statusFailed {
			t.Fatalf("stale report accepted (preview=%t): %+v %v", preview, r, err)
		}
	}
}

func TestLegacyPreviewIgnoredByStateStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.jsonl")
	record := fixer.ProcessRecord{Status: fixer.OperationDryRun, SourceRelPath: "image.jpg",
		SourceHash: "planned", OutputPath: "other.jpg"}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := fixer.OpenStateStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, found := store.Get(record.SourceRelPath); found {
		t.Fatal("preview used as a completed file")
	}
	if _, found := store.CanonicalByHash(record.SourceHash); found {
		t.Fatal("preview used as a duplicate source")
	}
}
