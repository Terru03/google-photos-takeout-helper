package batch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Terru03/google-photos-takeout-helper/internal/fixer"
)

func TestRecoveryRetriesIncompleteZIP(t *testing.T) {
	for name, summary := range map[string]fixer.RunReportSummary{
		"partial preview": {TotalMedia: 2, OutputMedia: 1},
		"verification":    {TotalMedia: 1, OutputMedia: 1, MetadataVerificationFailures: 1},
		"write failure":   {TotalMedia: 1, OutputMedia: 1, Errors: 1},
		"empty report":    {},
	} {
		t.Run(name, func(t *testing.T) {
			source, output := t.TempDir(), t.TempDir()
			zipPath := filepath.Join(source, "takeout-001.zip")
			writeTestZip(t, zipPath, map[string]string{"Takeout/Google Photos/Photos from 2024/photo.jpg": "preserve me"})
			options := Options{ZipRoots: []string{source}, WorkDir: t.TempDir(), OutputDir: output, SafetyMarginBytes: 1}
			options.Process = func(_ context.Context, sourcePath, outputPath string, progress chan<- fixer.Progress, _ fixer.ProcessOptions) error {
				defer close(progress)
				report := fixer.NewRunReport(sourcePath, outputPath, fixer.ProcessOptions{})
				report.Summary = summary
				return report.Write(filepath.Join(outputPath, ".gtf"))
			}
			first, err := Run(t.Context(), options)
			if err == nil || first.Failed != 1 || first.Processed+first.CompletedWithReview != 0 {
				t.Errorf("incomplete ZIP counted as successful: %+v, %v", first, err)
			}
			// Older versions already wrote completed_with_review for these failures.
			entry := readLatestManifestEntry(t, manifestPath(output))
			if entry.Status != statusFailed || entry.Summary == nil || *entry.Summary != summary {
				t.Errorf("incomplete ZIP was not recorded as a failure: %+v", entry)
			}
			entry.Status = statusCompletedReview
			entry.Error = ""
			m, err := OpenManifest(manifestPath(output))
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Append(entry); err != nil {
				t.Fatal(err)
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}

			options.Process = nil
			second, err := Run(t.Context(), options)
			if err != nil || second.CompletedWithReview != 1 || second.Skipped != 0 {
				t.Fatalf("retry skipped missing output: %+v, %v", second, err)
			}
			if got, err := os.ReadFile(filepath.Join(output, "Photos from 2024", "photo.jpg")); err != nil || string(got) != "preserve me" {
				t.Fatalf("retry output: %q %v", got, err)
			}
			third, err := Run(t.Context(), options)
			if err != nil || third.Skipped != 1 {
				t.Fatalf("verified review was not skipped: %+v, %v", third, err)
			}
		})
	}
}

func TestContinueAfterFailureDoesNotTurnFailureIntoSuccess(t *testing.T) {
	for _, answer := range []string{"yes", "no"} {
		t.Run(answer, func(t *testing.T) {
			source := t.TempDir()
			for _, name := range []string{"takeout-001.zip", "takeout-002.zip"} {
				writeTestZip(t, filepath.Join(source, name), map[string]string{"Takeout/Google Photos/Photos from 2024/photo.jpg": "photo"})
			}
			calls, prompts := 0, 0
			result, err := Run(t.Context(), Options{
				ZipRoots: []string{source}, WorkDir: t.TempDir(), OutputDir: t.TempDir(), SafetyMarginBytes: 1,
				AskOnAmbiguous: true,
				Prompt: func(_ string, _ []string, _ bool) (string, error) {
					prompts++
					return answer, nil
				},
				Process: func(ctx context.Context, src, dst string, progress chan<- fixer.Progress, options fixer.ProcessOptions) error {
					calls++
					if calls == 1 {
						close(progress)
						return errors.New("forced failure")
					}
					return fixer.Process(ctx, src, dst, progress, options)
				},
			})
			wantProcessed := 0
			if answer == "yes" {
				wantProcessed = 1
			}
			if err == nil || prompts != 1 || calls != 1+wantProcessed || result.Stopped != (answer == "no") ||
				result.Failed != 1 || result.Processed+result.CompletedWithReview != wantProcessed {
				t.Fatalf("calls=%d prompts=%d result=%+v err=%v", calls, prompts, result, err)
			}
		})
	}
}
