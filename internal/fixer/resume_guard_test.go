package fixer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestFolderResumeChecksFileContents(t *testing.T) {
	const original = "image-1"
	const edited = "image-2"
	const sidecar = `{"title":"IMG_0001.jpg","photoTakenTime":{"timestamp":"1704067200"}}`
	for _, tc := range []struct {
		name         string
		changeSource bool
		changeOutput bool
		deleteSource bool
		deduplicate  bool
	}{
		{name: "unchanged"},
		{name: "unchanged with cleanup", deleteSource: true},
		{name: "changed source", changeSource: true},
		{name: "changed source with cleanup", changeSource: true, deleteSource: true},
		{name: "changed output with cleanup", changeOutput: true, deleteSource: true},
		{name: "changed output with deduplication", changeOutput: true, deleteSource: true, deduplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sourceRoot := filepath.Join(t.TempDir(), "Google Photos")
			outputRoot := filepath.Join(t.TempDir(), "fixed")
			yearDir := filepath.Join(sourceRoot, "Photos from 2024")
			if err := os.MkdirAll(yearDir, 0o755); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(yearDir, "IMG_0001.jpg")
			writeTestFile(t, source, original)
			writeTestFile(t, source+".json", sidecar)

			options := ProcessOptions{Deduplicate: tc.deduplicate}
			first := processResumeFixture(t, sourceRoot, outputRoot, options)
			output := first.Records[0].OutputPath
			if got := readFileString(t, output); got != original {
				t.Fatalf("first output = %q, want %q", got, original)
			}
			wantSource, wantOutput := original, original
			if tc.changeSource {
				replaceKeepingModTime(t, source, edited)
				wantSource = edited
			}
			if tc.changeOutput {
				replaceKeepingModTime(t, output, edited)
				wantOutput = edited
			}

			options.DeleteSourceAfterSuccess = tc.deleteSource
			report := processResumeFixture(t, sourceRoot, outputRoot, options)
			record := report.Records[0]
			if !tc.changeSource && !tc.changeOutput {
				requireResumedPhoto(t, record, output, original)
				if tc.deleteSource && (report.SourceCleanup == nil ||
					report.SourceCleanup.Status != SourceCleanupStatusDeleted || FileExists(sourceRoot)) {
					t.Errorf("expected cleanup after verified resume, got %+v", report.SourceCleanup)
				}
				return
			}
			if record.Status == OperationSkippedResume || !record.Successful() {
				t.Errorf("expected a fresh copy, got %s", record.Status)
			}
			if got := readFileString(t, record.OutputPath); got != wantSource {
				t.Errorf("new output = %q, want %q", got, wantSource)
			}
			if got := readFileString(t, output); got != wantOutput {
				t.Errorf("previous output was overwritten with %q", got)
			}
			if tc.deleteSource && (report.SourceCleanup == nil || report.SourceCleanup.Status != SourceCleanupStatusSkippedProblems) {
				t.Errorf("expected cleanup to be skipped, got %+v", report.SourceCleanup)
			}
			if got := readFileString(t, source); got != wantSource {
				t.Errorf("source = %q, want %q", got, wantSource)
			}
			if got := readFileString(t, source+".json"); got != sidecar {
				t.Errorf("changed sidecar = %q", got)
			}
			if tc.changeSource && !tc.deleteSource {
				third := processResumeFixture(t, sourceRoot, outputRoot, options).Records[0]
				requireResumedPhoto(t, third, record.OutputPath, edited)
			}
		})
	}
}

func TestFolderReuseHonoursMetadataSettings(t *testing.T) {
	for _, tc := range []struct {
		name     string
		previous *ProcessOptions
	}{
		{"enable XMP", &ProcessOptions{}},
		{"untracked matching output", nil},
		{"change conflict policy", &ProcessOptions{WriteXMPSidecars: true, ConflictPolicy: ConflictPreferEmbedded}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFakeExifTool(t, map[string]string{"FAKE_EXIFTOOL_JSON": `[{"Description":"embedded caption"}]`})
			input, output := t.TempDir(), t.TempDir()
			source := filepath.Join(input, "photo.jpg")
			writeTestFile(t, source, "photo")
			writeTestFile(t, source+".json", `{"title":"photo.jpg","description":"Takeout caption"}`)
			old := filepath.Join(output, "Albums", "photo.jpg")
			var originalXMP string
			if tc.previous == nil {
				if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, old, "photo")
			} else {
				old = processResumeFixture(t, input, output, *tc.previous).Records[0].OutputPath
				if tc.previous.WriteXMPSidecars {
					originalXMP = readFileString(t, old+".xmp")
					requireNotContains(t, originalXMP, "Takeout caption")
				}
			}

			report := processResumeFixture(t, input, output, ProcessOptions{
				WriteXMPSidecars: true, ConflictPolicy: ConflictPreferJSON, DeleteSourceAfterSuccess: true, Deduplicate: true,
			})
			if tc.previous != nil && (report.SourceCleanup == nil || report.SourceCleanup.Status != SourceCleanupStatusSkippedProblems ||
				!FileExists(source) || !FileExists(source+".json")) {
				t.Errorf("expected changed settings to retain input, got %+v", report.SourceCleanup)
			}
			if readFileString(t, old) != "photo" || (originalXMP != "" && readFileString(t, old+".xmp") != originalXMP) {
				t.Fatal("previous output changed")
			}
			requireContains(t, readFileString(t, report.Records[0].OutputPath+".xmp"), "Takeout caption")
		})
	}
}

func TestEmbeddedWritesRespectDistinctSidecars(t *testing.T) {
	args := filepath.Join(t.TempDir(), "writes.txt")
	withFakeExifTool(t, map[string]string{"FAKE_EXIFTOOL_ARGS_FILE": args})
	input, output := t.TempDir(), t.TempDir()
	for _, name := range []string{"first", "second"} {
		source := filepath.Join(input, name+".jpg")
		writeTestFile(t, source, "identical photo")
		writeTestFile(t, source+".json", `{"description":"`+name+` caption"}`)
	}
	options := ProcessOptions{WriteMetadata: true, Deduplicate: true}
	if err := Process(t.Context(), input, output, make(chan Progress, 3), options); err != nil {
		t.Fatal(err)
	}
	writes := readFileString(t, args)
	requireContains(t, writes, "first caption")
	requireContains(t, writes, "second caption")
	first, err := os.Stat(filepath.Join(output, "Albums", "first.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.Stat(filepath.Join(output, "Albums", "second.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(first, second) {
		t.Fatal("different embedded captions must use separate output files")
	}
}

func TestResumePreservesChangedXMP(t *testing.T) {
	root := t.TempDir()
	sourceRoot, outputRoot := filepath.Join(root, "input"), filepath.Join(root, "output")
	if err := os.Mkdir(sourceRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(sourceRoot, "photo.jpg")
	writeTestFile(t, source, "photo")
	writeTestFile(t, source+".json", `{"title":"photo.jpg"}`)
	options := ProcessOptions{WriteXMPSidecars: true}
	first := processResumeFixture(t, sourceRoot, outputRoot, options)
	previous := first.Records[0].OutputPath + ".xmp"
	original := readFileString(t, previous)
	writeTestFile(t, previous, "user edit")
	options.DeleteSourceAfterSuccess = true
	next := processResumeFixture(t, sourceRoot, outputRoot, options)
	if next.SourceCleanup == nil || next.SourceCleanup.Status != SourceCleanupStatusSkippedProblems || !FileExists(source) {
		t.Fatalf("unexpected cleanup after XMP changed: %+v", next.SourceCleanup)
	}
	if readFileString(t, previous) != "user edit" || readFileString(t, next.Records[0].OutputPath+".xmp") != original {
		t.Fatal("expected the previous XMP and a newly generated copy")
	}
}

func TestSourceCleanupRechecksFilesAfterProcessing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		path     func(ProcessRecord) string
		contents string
	}{
		{"changed media", func(r ProcessRecord) string { return r.SourcePath }, "image-2"},
		{"changed sidecar", func(r ProcessRecord) string { return r.SidecarPath }, `{"title":"IMG_0002.jpg"}`},
		{"changed output", func(r ProcessRecord) string { return r.OutputPath }, "image-2"},
		{"changed XMP", func(r ProcessRecord) string { return r.OutputPath + ".xmp" }, "edited"},
		{"new unknown file", func(r ProcessRecord) string { return filepath.Join(filepath.Dir(r.SourcePath), "notes.txt") }, "keep me"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sourceRoot := filepath.Join(t.TempDir(), "Google Photos")
			outputRoot := filepath.Join(t.TempDir(), "fixed")
			yearDir := filepath.Join(sourceRoot, "Photos from 2024")
			if err := os.MkdirAll(yearDir, 0o755); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(yearDir, "IMG_0001.jpg")
			writeTestFile(t, source, "image-1")
			writeTestFile(t, source+".json", `{"title":"IMG_0001.jpg"}`)
			report := processResumeFixture(t, sourceRoot, outputRoot, ProcessOptions{WriteXMPSidecars: true})
			changed := tc.path(report.Records[0])
			writeTestFile(t, changed, tc.contents)

			result := CleanupSourceRootAfterSuccess(context.Background(), sourceRoot, outputRoot, report,
				ProcessOptions{DeleteSourceAfterSuccess: true})
			if result.Status != SourceCleanupStatusSkippedProblems {
				t.Errorf("expected cleanup to be skipped, got %+v", result)
			}
			if !FileExists(source) || !FileExists(source+".json") || readFileString(t, changed) != tc.contents {
				t.Fatal("cleanup removed or modified files")
			}
		})
	}
}

func requireResumedPhoto(t *testing.T, record ProcessRecord, path, contents string) {
	t.Helper()
	if record.Status != OperationSkippedResume || record.OutputPath != path {
		t.Fatalf("expected resume from %q, got %s at %q", path, record.Status, record.OutputPath)
	}
	if got := readFileString(t, path); got != contents {
		t.Errorf("resumed output = %q, want %q", got, contents)
	}
}

func processResumeFixture(t *testing.T, sourceRoot, outputRoot string, options ProcessOptions) *RunReport {
	t.Helper()
	progress := make(chan Progress)
	SafeGo("resume-test-progress", func() {
		for range progress {
		}
	})
	if err := Process(context.Background(), sourceRoot, outputRoot, progress, options); err != nil {
		t.Fatal(err)
	}
	var report RunReport
	data := readFileString(t, filepath.Join(outputRoot, ".gtf", "reports", "latest.json"))
	if err := json.Unmarshal([]byte(data), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Records) != 1 || report.Summary.Matched != 1 {
		t.Fatalf("expected a single matched photo, got %+v", report.Summary)
	}
	return &report
}

func replaceKeepingModTime(t *testing.T, path, contents string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, contents)
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
}
