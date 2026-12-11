package fixer

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type AlbumCleanupStatus string

const (
	AlbumCleanupStatusSkipped AlbumCleanupStatus = "skipped"
	AlbumCleanupStatusDryRun  AlbumCleanupStatus = "dry-run"
	AlbumCleanupStatusDone    AlbumCleanupStatus = "completed"
	AlbumCleanupStatusFailed  AlbumCleanupStatus = "failed"
)

type AlbumCleanupResult struct {
	Enabled               bool               `json:"enabled"`
	Status                AlbumCleanupStatus `json:"status"`
	TimelineHashes        int                `json:"timelineHashes"`
	AlbumFilesScanned     int                `json:"albumFilesScanned"`
	DuplicateFilesRemoved int                `json:"duplicateFilesRemoved"`
	EmptyDirsRemoved      int                `json:"emptyDirsRemoved"`
	BytesMatched          int64              `json:"bytesMatched"`
	ReportPath            string             `json:"reportPath,omitempty"`
	Errors                []string           `json:"errors,omitempty"`
}

func CleanupDuplicateAlbumFiles(outputRoot string, options ProcessOptions) (AlbumCleanupResult, error) {
	options = options.Normalized()
	result := AlbumCleanupResult{
		Enabled: options.AlbumMode == AlbumModeUniqueOnly,
		Status:  AlbumCleanupStatusSkipped,
	}
	if options.AlbumMode != AlbumModeUniqueOnly {
		return result, nil
	}
	if options.DryRun {
		result.Status = AlbumCleanupStatusDryRun
	}

	outputAbs, err := filepath.Abs(outputRoot)
	if err != nil {
		result.Status = AlbumCleanupStatusFailed
		return result, err
	}
	statePath := filepath.Join(outputAbs, ".gtf", "state.jsonl")
	stateStore, err := OpenStateStore(statePath)
	if err != nil {
		result.Status = AlbumCleanupStatusFailed
		return result, err
	}
	defer func() {
		if closeErr := stateStore.Close(); closeErr != nil {
			Log(LoggerWarn, "Close state store after album cleanup: %v", closeErr)
		}
	}()

	root, err := os.OpenRoot(outputAbs)
	if err != nil {
		result.Status = AlbumCleanupStatusFailed
		return result, err
	}
	defer func() { _ = root.Close() }()

	timelineHashes := make(map[string][]string)
	timelinePaths := make(map[string]bool)
	records := stateStore.Records()
	for _, record := range records {
		if !recordIsTimeline(record) {
			continue
		}
		path := outputChild(outputAbs, record.OutputPath)
		if path == "" {
			continue
		}
		timelinePaths[strings.ToLower(path)] = true
		if record.Successful() && record.Error == "" && record.SourceHash != "" && FileExists(record.OutputPath) {
			timelineHashes[record.SourceHash] = append(timelineHashes[record.SourceHash], path)
		}
	}
	result.TimelineHashes = len(timelineHashes)

	dirsToPrune := make(map[string]struct{})
	for _, record := range records {
		if !record.Successful() || record.SourceHash == "" || record.OutputPath == "" || recordIsTimeline(record) {
			continue
		}
		result.AlbumFilesScanned++
		candidates := timelineHashes[record.SourceHash]
		if len(candidates) == 0 || record.Error != "" {
			continue
		}
		outputPath := outputChild(outputAbs, record.OutputPath)
		if outputPath == "" || timelinePaths[strings.ToLower(outputPath)] || isTimelineOutput(outputPath) {
			continue
		}
		// Source hashes predate metadata repair. Compare the actual saved pair.
		album, ok := readSavedOutput(root, outputPath)
		if !ok || (record.OutputHash != "" && (record.OutputHash != album.media || record.XMPHash != album.xmp)) {
			continue
		}
		if !matchesTimelineOutput(root, candidates, album) {
			continue
		}
		result.BytesMatched += album.size
		if options.DryRun {
			result.DuplicateFilesRemoved++
			continue
		}
		if err := root.Remove(outputPath); err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("remove album duplicate %s: %v", outputPath, err))
			continue
		}
		result.DuplicateFilesRemoved++
		dirsToPrune[filepath.Dir(outputPath)] = struct{}{}
		if album.xmp != "" {
			if err := root.Remove(outputPath + ".xmp"); err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("remove album sidecar %s: %v", outputPath, err))
			}
		}
	}

	if !options.DryRun {
		result.EmptyDirsRemoved += pruneAlbumDirs(root, dirsToPrune, &result)
	}
	if result.Status != AlbumCleanupStatusDryRun {
		result.Status = AlbumCleanupStatusDone
	}
	if len(result.Errors) > 0 {
		result.Status = AlbumCleanupStatusFailed
	}
	reportPath, reportErr := writeAlbumCleanupReport(outputAbs, result)
	if reportErr != nil {
		result.Status = AlbumCleanupStatusFailed
		result.Errors = append(result.Errors, reportErr.Error())
		return result, reportErr
	}
	result.ReportPath = reportPath
	if len(result.Errors) > 0 {
		return result, errors.New(strings.Join(result.Errors, "; "))
	}
	return result, nil
}

func recordIsTimeline(record ProcessRecord) bool {
	top := topLevelFromRelPath(record.SourceRelPath)
	ok, _ := IsYearFolder(top)
	return ok
}

func topLevelFromRelPath(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	path = strings.Trim(path, "/")
	if path == "" {
		return ""
	}
	if index := strings.IndexByte(path, '/'); index >= 0 {
		return path[:index]
	}
	return path
}

func outputChild(outputAbs, path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(outputAbs, abs)
	if err != nil || !filepath.IsLocal(rel) || rel == "." || strings.EqualFold(topLevelFromRelPath(rel), ".gtf") {
		return ""
	}
	return rel
}

func isTimelineOutput(path string) bool {
	year, _ := IsYearFolder(topLevelFromRelPath(path))
	return year
}

type albumOutput struct {
	size       int64
	media, xmp string
}

func hashAlbumFile(root *os.Root, path string) (string, error) {
	file, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// Even an in-tree directory alias can point to an unrelated folder.
func plainOutputParents(root *os.Root, path string) bool {
	for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func readSavedOutput(root *os.Root, path string) (albumOutput, bool) {
	if !plainOutputParents(root, path) {
		return albumOutput{}, false
	}
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return albumOutput{}, false
	}
	media, err := hashAlbumFile(root, path)
	if err != nil {
		return albumOutput{}, false
	}
	out := albumOutput{size: info.Size(), media: media}
	sidecar := path + ".xmp"
	info, err = root.Lstat(sidecar)
	if os.IsNotExist(err) {
		return out, true
	}
	if err != nil || !info.Mode().IsRegular() {
		return albumOutput{}, false
	}
	out.xmp, err = hashAlbumFile(root, sidecar)
	return out, err == nil
}

func matchesTimelineOutput(root *os.Root, paths []string, album albumOutput) bool {
	for _, path := range paths {
		if timeline, ok := readSavedOutput(root, path); ok && timeline == album {
			return true
		}
	}
	return false
}

func pruneAlbumDirs(root *os.Root, dirs map[string]struct{}, result *AlbumCleanupResult) int {
	ordered := make([]string, 0, len(dirs))
	for dir := range dirs {
		ordered = append(ordered, dir)
	}
	sort.SliceStable(ordered, func(i int, j int) bool {
		return len(ordered[i]) > len(ordered[j])
	})

	removed := 0
	for _, dir := range ordered {
		for dir != "." && !isTimelineOutput(dir) {
			info, err := root.Lstat(dir)
			if err != nil || !info.IsDir() {
				break
			}
			err = root.Remove(dir)
			if err == nil {
				removed++
				dir = filepath.Dir(dir)
				continue
			}
			if os.IsNotExist(err) || directoryNotEmpty(err) {
				break
			}
			result.Errors = append(result.Errors, fmt.Sprintf("remove empty album folder %s: %v", dir, err))
			break
		}
	}
	return removed
}

func directoryNotEmpty(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "directory not empty") ||
		strings.Contains(text, "not empty") ||
		strings.Contains(text, "the directory is not empty")
}

func writeAlbumCleanupReport(outputAbs string, result AlbumCleanupResult) (string, error) {
	reportDir := filepath.Join(outputAbs, ".gtf", "reports")
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return "", err
	}
	latest := filepath.Join(reportDir, "album_cleanup_latest.json")
	result.ReportPath = latest
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(latest, data, 0o644); err != nil {
		return "", err
	}
	stamped := filepath.Join(reportDir, "album_cleanup_"+time.Now().Format("2006-01-02_15-04-05")+".json")
	if err := os.WriteFile(stamped, data, 0o644); err != nil {
		return "", err
	}
	return latest, nil
}
