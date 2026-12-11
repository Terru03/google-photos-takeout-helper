package fixer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackfillIndexedSidecarsMovesAndUpdatesOldOutput(t *testing.T) {
	withFakeExifTool(t, map[string]string{
		"FAKE_EXIFTOOL_JSON": `[{"DateTimeOriginal":"2020:01:02 03:04:05","OffsetTimeOriginal":"+00:00","Title":"IMG_0001.jpg"}]`,
	})
	outputRoot := filepath.Join(t.TempDir(), "output")
	oldPath := filepath.Join(outputRoot, "Photos from 2024", "7 - July", "IMG_0001.jpg")
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, oldPath, "image")
	hash, err := HashFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}

	runtimePaths, err := ResolveRuntimePaths(outputRoot)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenStateStore(filepath.Join(runtimePaths.StateDir, "state.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ProcessRecord{
		SourceID:      "zip-001",
		SourceRelPath: filepath.Join("Photos from 2024", "IMG_0001.jpg"),
		OutputPath:    oldPath,
		SourceHash:    hash,
		MatchStatus:   MatchStatusUnmatched,
		Status:        OperationCopiedWithoutMeta,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	index := NewSidecarIndex()
	if err := index.AddJSON(
		filepath.Join("Photos from 2024", "IMG_0001.jpg.json"),
		"takeout-002.zip::IMG_0001.jpg.json",
		[]byte(`{"title":"IMG_0001.jpg","photoTakenTime":{"timestamp":"1577934245"}}`),
	); err != nil {
		t.Fatal(err)
	}

	result, err := BackfillIndexedSidecars(context.Background(), outputRoot, index, ProcessOptions{
		WriteMetadata:   true,
		VerifyWrites:    true,
		AlbumMode:       AlbumModeTimelineOnly,
		MonthSubfolders: true,
		ConflictPolicy:  ConflictMerge,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Checked != 1 || result.Matched != 1 || result.Updated != 1 || result.Failed != 0 {
		t.Fatalf("unexpected backfill result: %#v", result)
	}

	newPath := filepath.Join(outputRoot, "Photos from 2020", "1 - January", "IMG_0001.jpg")
	if !FileExists(newPath) {
		t.Fatalf("new output missing: %s", newPath)
	}
	if FileExists(oldPath) {
		t.Fatalf("old output still exists: %s", oldPath)
	}

	store, err = OpenStateStore(filepath.Join(runtimePaths.StateDir, "state.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = store.Close()
	}()
	record, ok := store.GetForSource("zip-001", filepath.Join("Photos from 2024", "IMG_0001.jpg"))
	if !ok {
		t.Fatal("updated state record missing")
	}
	if record.MatchStatus != MatchStatusMatched || record.OutputPath != newPath || !record.MetadataVerified {
		t.Fatalf("bad updated record: %#v", record)
	}
}

func TestBackfillProtectsSavedOutputs(t *testing.T) {
	for _, name := range []string{
		"same size edit", "added XMP", "missing hash", "outside library", "pre-existing media",
		"resumed existing media", "shared media", "alias", "destination alias", "orphan XMP",
		"edited during metadata write", "unchanged",
	} {
		t.Run(name, func(t *testing.T) {
			output := t.TempDir()
			original := filepath.Join(output, "Photos from 2024", "Unknown month", "photo.jpg")
			target := filepath.Join(output, "Photos from 2020", "1 - January", "photo.jpg")
			outside := t.TempDir()
			if name == "outside library" {
				original = filepath.Join(outside, "photo.jpg")
			}
			for _, path := range []string{original, target} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if name == "destination alias" {
				if err := os.Remove(filepath.Dir(target)); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Dir(target)); err != nil {
					t.Skip(err)
				}
			}
			if name == "alias" {
				realPath := filepath.Join(outside, "photo.jpg")
				writeTestFile(t, realPath, "image")
				if err := os.Symlink(realPath, original); err != nil {
					t.Skip(err)
				}
			} else {
				writeTestFile(t, original, "image")
			}
			hash, err := HashFile(original)
			if err != nil {
				t.Fatal(err)
			}
			rel := filepath.Join("Photos from 2024", "photo.jpg")
			record := ProcessRecord{SourceID: "zip-001", SourceRelPath: rel, OutputPath: original,
				MatchStatus: MatchStatusUnmatched, Status: OperationCopiedWithoutMeta, OutputHash: hash, SourceHash: hash}
			options := ProcessOptions{WriteXMPSidecars: true, AlbumMode: AlbumModeTimelineOnly, ConflictPolicy: ConflictPreferJSON}
			wantOriginal := "image"
			switch name {
			case "same size edit":
				replaceKeepingModTime(t, original, "other")
				wantOriginal = "other"
			case "missing hash":
				record.OutputHash, record.SourceHash = "", ""
			case "added XMP":
				writeTestFile(t, original+".xmp", "edited")
			case "orphan XMP":
				writeTestFile(t, target+".xmp", "manual")
			case "pre-existing media":
				record.Status = OperationSkippedExisting
			case "resumed existing media":
				record.Status = OperationSkippedExisting
				if !record.resumeFrom(record, original) {
					t.Fatal("failed to resume fixture")
				}
			case "edited during metadata write":
				withFakeExifTool(t, map[string]string{"FAKE_EXIFTOOL_MUTATE_FILE": original})
				options.WriteMetadata = true
			}
			statePath := filepath.Join(output, ".gtf", "state.jsonl")
			store, err := OpenStateStore(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Put(record); err != nil {
				t.Fatal(err)
			}
			if name == "shared media" {
				duplicate := record
				duplicate.SourceID = "another-zip"
				duplicate.MatchStatus = MatchStatusMatched
				if err := store.Put(duplicate); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			before := readFileString(t, statePath)
			index := NewSidecarIndex()
			if err := index.AddJSON(rel+".json", "zip-002::photo.jpg.json", []byte(`{"title":"photo.jpg","photoTakenTime":{"timestamp":"1577934245"}}`)); err != nil {
				t.Fatal(err)
			}
			r, err := BackfillIndexedSidecars(t.Context(), output, index, options)
			if err != nil {
				t.Fatal(err)
			}
			if name == "unchanged" || name == "orphan XMP" {
				if r.Matched != 1 || r.Updated != 1 || r.Failed != 0 || FileExists(original) {
					t.Fatalf("unchanged backfill: %+v", r)
				}
				if name == "orphan XMP" {
					if readFileString(t, target+".xmp") != "manual" || FileExists(target) {
						t.Fatal("orphan XMP was overwritten or claimed")
					}
					target = filepath.Join(filepath.Dir(target), "photo (2).jpg")
				}
				if readFileString(t, target) != "image" || !FileExists(target+".xmp") {
					t.Fatal("expected repaired pair")
				}
				store, err := OpenStateStore(statePath)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				updated, ok := store.GetForSource("zip-001", rel)
				if !ok || updated.OutputPath != target || !matchesFileHash(target+".xmp", updated.XMPHash) {
					t.Fatalf("bad updated state: %+v", updated)
				}
				if name == "orphan XMP" && updated.RequestedOutput != filepath.Join(filepath.Dir(target), "photo.jpg") {
					t.Fatal("numbered repair cannot resume")
				}
				return
			}
			if r.Failed != 1 || r.Updated != 0 || len(r.Records) != 1 || r.Records[0].Error == "" {
				t.Fatalf("unsafe update not reported: %+v", r)
			}
			if readFileString(t, statePath) != before || FileExists(target) || FileExists(target+".xmp") {
				t.Fatal("unsafe update changed state or published output")
			}
			if name == "edited during metadata write" {
				if !strings.Contains(readFileString(t, original), "MUTATED") {
					t.Fatal("in-flight edit was lost")
				}
			} else if readFileString(t, original) != wantOriginal {
				t.Fatal("saved media was changed")
			}
			if name == "added XMP" && readFileString(t, original+".xmp") != "edited" {
				t.Fatal("local XMP overwritten")
			}
		})
	}
}
