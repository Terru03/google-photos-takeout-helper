package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// runCommand logs the invocation just before starting the child process.
type processorStartHook func()

func (hook processorStartHook) Write(p []byte) (int, error) {
	hook()
	return len(p), nil
}

func TestProcessorFailureOnlyCleansOwnedDirectories(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replace=%t", replace), func(t *testing.T) {
			cfg := config{
				workDir:    t.TempDir(),
				stagingDir: t.TempDir(),
				cliTool:    filepath.Join(t.TempDir(), "missing-processor.exe"),
			}
			var keep, remove []string
			write := func(path string) {
				t.Helper()
				if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			onStart := processorStartHook(func() {
				for _, root := range []string{cfg.workDir, cfg.stagingDir} {
					entries, err := os.ReadDir(root)
					if err != nil || len(entries) != 1 || !entries[0].IsDir() {
						t.Fatalf("missing private folder in %s: %v", root, err)
					}
					sibling := filepath.Join(root, "unrelated.txt")
					write(sibling)
					keep = append(keep, sibling)
					child := filepath.Join(root, entries[0].Name())
					write(filepath.Join(child, "partial"))
					if replace && root == cfg.workDir {
						moved := child + ".old"
						if err := os.Rename(child, moved); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(child, 0o700); err != nil {
							t.Fatal(err)
						}
						file := filepath.Join(child, "unrelated.txt")
						write(file)
						keep = append(keep, file, filepath.Join(moved, "partial"))
					} else {
						remove = append(remove, child)
					}
				}
			})

			err := runZipProcessor(context.Background(), cfg, onStart, "test.zip")
			if err == nil || errors.Is(err, errDeferZip) == replace || len(keep) == 0 {
				t.Fatalf("expected deferral only with safe cleanup, got %v", err)
			}
			for _, path := range keep {
				if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
					t.Errorf("unrelated file changed at %s: %v", path, err)
				}
			}
			for _, path := range remove {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("owned temporary folder left at %s: %v", path, err)
				}
			}
		})
	}
}

func TestSuccessfulProcessorPreservesUnexpectedOutput(t *testing.T) {
	dir, err := newProcessorDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir.path, "output")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dir.cleanup(false); err == nil {
		t.Fatal("non-empty success folder silently removed")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatalf("unexpected output lost: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := dir.cleanup(false); err != nil {
		t.Fatalf("empty folder cleanup failed: %v", err)
	}
}
