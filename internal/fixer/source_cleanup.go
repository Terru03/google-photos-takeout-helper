package fixer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func CleanupSourceRootAfterSuccess(
	ctx context.Context,
	sourcePath string,
	outputPath string,
	report *RunReport,
	options ProcessOptions,
) SourceCleanupResult {
	options = options.Normalized()

	result := SourceCleanupResult{
		Enabled: options.DeleteSourceAfterSuccess,
		Status:  SourceCleanupStatusSkippedDisabled,
		Path:    sourcePath,
	}
	if !options.DeleteSourceAfterSuccess {
		return result
	}
	if options.DryRun {
		result.Status = SourceCleanupStatusSkippedDryRun
		result.Reason = "dry run keeps input untouched"
		return result
	}
	if ctx.Err() != nil {
		result.Status = SourceCleanupStatusSkippedCancelled
		result.Reason = "run was cancelled"
		return result
	}

	allowed, reason := report.CanDeleteSourceRoot()
	if !allowed {
		result.Status = SourceCleanupStatusSkippedProblems
		result.Reason = reason
		return result
	}

	sourceAbs, err := resolveSafeSourceCleanupPath(sourcePath, outputPath)
	if err != nil {
		result.Status = SourceCleanupStatusFailed
		result.Error = err.Error()
		return result
	}
	result.Path = sourceAbs

	if err := verifyCleanupFiles(ctx, sourceAbs, outputPath, report.Records); err != nil {
		result.Status = SourceCleanupStatusSkippedProblems
		result.Reason = fmt.Sprintf("kept input: %v", err)
		return result
	}
	if ctx.Err() != nil {
		result.Status = SourceCleanupStatusSkippedCancelled
		result.Reason = "run was cancelled"
		return result
	}

	if err := os.RemoveAll(sourceAbs); err != nil {
		result.Status = SourceCleanupStatusFailed
		result.Error = fmt.Sprintf("delete input folder %s: %v", sourceAbs, err)
		return result
	}

	result.Status = SourceCleanupStatusDeleted
	result.Reason = "deleted after clean run"
	return result
}

// RemoveAll would also delete skipped albums and files added after discovery.
// Require a complete, still-current inventory and verified outputs.
func verifyCleanupFiles(ctx context.Context, sourceRoot, outputRoot string, records []ProcessRecord) error {
	outputAbs, err := filepath.Abs(outputRoot)
	if err != nil {
		return err
	}
	outputReal, err := filepath.EvalSymlinks(outputAbs)
	if err != nil {
		return err
	}
	sourceReal, err := filepath.EvalSymlinks(sourceRoot)
	if err != nil {
		return err
	}
	if err := ValidateProcessPaths(sourceReal, outputReal); err != nil {
		return err
	}
	inputs := make(map[string]string, len(records)*2)
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !record.Successful() || record.Status == OperationDryRun || record.MatchStatus != MatchStatusMatched ||
			record.Error != "" || record.SourceHash == "" || record.SidecarHash == "" {
			return fmt.Errorf("incomplete import for %s", record.SourceRelPath)
		}
		if !verifiedCleanupOutput(outputReal, record.OutputPath, record.OutputHash) {
			return fmt.Errorf("cannot verify saved output %s", record.OutputPath)
		}
		if record.XMPHash != "" && !verifiedCleanupOutput(outputReal, record.OutputPath+".xmp", record.XMPHash) {
			return fmt.Errorf("cannot verify saved XMP for %s", record.OutputPath)
		}
		for path, hash := range map[string]string{record.SourcePath: record.SourceHash, record.SidecarPath: record.SidecarHash} {
			input, err := filepath.Abs(path)
			if err != nil || !isNestedPath(sourceRoot, input) || (inputs[input] != "" && inputs[input] != hash) {
				return fmt.Errorf("cannot verify input path %s", path)
			}
			inputs[input] = hash
		}
	}
	err = filepath.WalkDir(sourceRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() || !matchesFileHash(path, inputs[path]) {
			return fmt.Errorf("unprocessed or changed input %s", path)
		}
		delete(inputs, path)
		return nil
	})
	if err != nil {
		return err
	}
	if len(inputs) != 0 {
		return fmt.Errorf("%d input files missing since processing", len(inputs))
	}
	return nil
}

func verifiedCleanupOutput(root, path, hash string) bool {
	output, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(output)
	return err == nil && isNestedPath(root, target) && matchesFileHash(target, hash)
}

func resolveSafeSourceCleanupPath(sourcePath string, outputPath string) (string, error) {
	if err := ValidateProcessPaths(sourcePath, outputPath); err != nil {
		return "", err
	}

	sourceAbs, err := filepath.Abs(sourcePath)
	if err != nil {
		return "", fmt.Errorf("resolve input folder: %w", err)
	}

	cleanSource := filepath.Clean(sourceAbs)
	volumeName := filepath.VolumeName(cleanSource)
	if volumeName != "" {
		volumeRoot := filepath.Clean(volumeName + string(filepath.Separator))
		if strings.EqualFold(cleanSource, volumeRoot) {
			return "", fmt.Errorf("refuse to delete drive root %s", cleanSource)
		}
	}
	if filepath.Dir(cleanSource) == cleanSource {
		return "", fmt.Errorf("refuse to delete root-like path %s", cleanSource)
	}
	if strings.TrimSpace(filepath.Base(cleanSource)) == "" {
		return "", fmt.Errorf("refuse to delete empty input path")
	}

	return cleanSource, nil
}
