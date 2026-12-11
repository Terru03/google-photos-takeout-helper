package fixer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type SidecarBackfillRecord struct {
	SourceRelPath string      `json:"sourceRelPath"`
	OldOutputPath string      `json:"oldOutputPath"`
	NewOutputPath string      `json:"newOutputPath,omitempty"`
	SidecarPath   string      `json:"sidecarPath,omitempty"`
	OldStatus     MatchStatus `json:"oldStatus"`
	NewStatus     MatchStatus `json:"newStatus"`
	Updated       bool        `json:"updated"`
	Error         string      `json:"error,omitempty"`
}

type SidecarBackfillResult struct {
	StartedAt  time.Time               `json:"startedAt"`
	FinishedAt time.Time               `json:"finishedAt"`
	Checked    int                     `json:"checked"`
	Matched    int                     `json:"matched"`
	Updated    int                     `json:"updated"`
	Unmatched  int                     `json:"unmatched"`
	Ambiguous  int                     `json:"ambiguous"`
	Failed     int                     `json:"failed"`
	ReportPath string                  `json:"reportPath,omitempty"`
	Records    []SidecarBackfillRecord `json:"records,omitempty"`
}

func BackfillIndexedSidecars(
	ctx context.Context,
	outputRoot string,
	index *SidecarIndex,
	options ProcessOptions,
) (SidecarBackfillResult, error) {
	result := SidecarBackfillResult{StartedAt: time.Now().UTC()}
	if index == nil || index.Count() == 0 {
		result.FinishedAt = time.Now().UTC()
		return result, nil
	}
	options = options.Normalized()
	if options.DryRun {
		result.FinishedAt = time.Now().UTC()
		return result, nil
	}

	runtimePaths, err := ResolveRuntimePaths(outputRoot)
	if err != nil {
		return result, err
	}
	store, err := OpenStateStore(filepath.Join(runtimePaths.StateDir, "state.jsonl"))
	if err != nil {
		return result, err
	}
	defer func() {
		_ = store.Close()
	}()

	outputAbs, err := filepath.Abs(outputRoot)
	if err != nil {
		return result, err
	}
	root, err := os.OpenRoot(outputAbs)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }()

	if options.WriteMetadata {
		if _, err := ValidateProcessingDependencies(options); err != nil {
			return result, err
		}
		if err := InitializeExifTool(); err != nil {
			return result, err
		}
		defer CloseExifTool()
	}

	records := store.Records()
	// Do not move a file out from under a second import or a linked copy.
	inUse := make(map[string]int)
	for _, r := range records {
		if !r.Successful() || r.OutputPath == "" {
			continue
		}
		inUse[strings.ToLower(filepath.Clean(r.OutputPath))]++
		if r.DuplicateOf != "" {
			inUse[strings.ToLower(filepath.Clean(r.DuplicateOf))]++
		}
	}
	for _, oldRecord := range records {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if oldRecord.MatchStatus == MatchStatusMatched ||
			!oldRecord.Successful() ||
			strings.TrimSpace(oldRecord.OutputPath) == "" ||
			!FileExists(oldRecord.OutputPath) {
			continue
		}

		result.Checked++
		plan := resolveIndexedRecordPlan(outputRoot, oldRecord.SourceRelPath, index)
		if plan.MatchStatus != MatchStatusMatched && oldRecord.PartnerRelPath != "" {
			partnerPlan := resolveIndexedRecordPlan(outputRoot, oldRecord.PartnerRelPath, index)
			if partnerPlan.MatchStatus == MatchStatusMatched {
				plan.SidecarPath = partnerPlan.SidecarPath
				plan.Metadata = partnerPlan.Metadata
				plan.MatchStatus = MatchStatusMatched
				plan.MatchStrategy = MatchStrategyPartner
				plan.MatchCandidates = partnerPlan.MatchCandidates
			}
		}

		audit := SidecarBackfillRecord{
			SourceRelPath: oldRecord.SourceRelPath,
			OldOutputPath: oldRecord.OutputPath,
			SidecarPath:   plan.SidecarPath,
			OldStatus:     oldRecord.MatchStatus,
			NewStatus:     plan.MatchStatus,
		}
		switch plan.MatchStatus {
		case MatchStatusUnmatched:
			result.Unmatched++
			result.Records = append(result.Records, audit)
			continue
		case MatchStatusAmbiguous:
			result.Ambiguous++
			result.Records = append(result.Records, audit)
			continue
		}

		result.Matched++
		if inUse[strings.ToLower(filepath.Clean(oldRecord.OutputPath))] > 1 {
			result.Failed++
			audit.Error = "shared output needs review before backfill"
			result.Records = append(result.Records, audit)
			continue
		}
		updated, updateErr := backfillRecord(root, oldRecord, plan, options)
		if updateErr != nil {
			result.Failed++
			audit.Error = updateErr.Error()
			result.Records = append(result.Records, audit)
			continue
		}
		if err := store.Put(updated); err != nil {
			result.Failed++
			audit.Error = err.Error()
			result.Records = append(result.Records, audit)
			continue
		}
		result.Updated++
		audit.Updated = true
		audit.NewOutputPath = updated.OutputPath
		result.Records = append(result.Records, audit)
	}
	if err := store.Flush(); err != nil {
		return result, err
	}

	result.FinishedAt = time.Now().UTC()
	reportPath, err := writeSidecarBackfillReport(runtimePaths.StateDir, result)
	if err != nil {
		return result, err
	}
	result.ReportPath = reportPath
	return result, nil
}

func resolveIndexedRecordPlan(outputRoot string, relativePath string, index *SidecarIndex) MediaPlan {
	relativePath = filepath.Clean(relativePath)
	relativeDir := filepath.Dir(relativePath)
	if relativeDir == "." {
		relativeDir = ""
	}
	topLevelDir := relativePath
	if relativeDir != "" {
		topLevelDir = strings.Split(relativeDir, string(filepath.Separator))[0]
	}
	isYearFolder, _ := IsYearFolder(topLevelDir)
	fakeRoot := filepath.Join(outputRoot, ".gtf", "sidecar-match")
	fakePath := filepath.Join(fakeRoot, relativePath)
	bundle := &folderCatalog{
		relativeDir:  relativeDir,
		topLevelDir:  topLevelDir,
		isYearFolder: isYearFolder,
		sidecars:     index.candidatesForDir(relativeDir),
	}
	return resolveDirectMatch(fakeRoot, bundle, fakePath)
}

func backfillRecord(
	root *os.Root,
	record ProcessRecord,
	plan MediaPlan,
	options ProcessOptions,
) (ProcessRecord, error) {
	if plan.Metadata == nil {
		return record, fmt.Errorf("matched sidecar has no usable metadata")
	}
	outputRoot := root.Name()
	currentRel := outputChild(outputRoot, record.OutputPath)
	// Unmatched imports never generate XMP. A sidecar at this path belongs
	// to a different run or the user, even when the media still matches.
	if currentRel == "" || record.Error != "" || record.Status == OperationSkippedExisting || record.ExistingOutput ||
		record.expectedOutputHash() == "" || record.XMPHash != "" || !plainOutputParents(root, currentRel) {
		return record, fmt.Errorf("cannot verify ownership of saved output")
	}
	info, err := root.Lstat(currentRel)
	if err != nil || !info.Mode().IsRegular() {
		return record, fmt.Errorf("saved media is not a regular file")
	}
	if _, err := root.Lstat(currentRel + ".xmp"); !os.IsNotExist(err) {
		return record, fmt.Errorf("check existing XMP before backfill")
	}
	currentPath := filepath.Join(outputRoot, currentRel)
	desiredDir, dateSelection, err := resolveOutputDirWithDateSource(outputRoot, plan, options)
	if err != nil {
		return record, err
	}
	requested := filepath.Join(desiredDir, filepath.Base(currentPath))
	desiredRel := outputChild(outputRoot, requested)
	if desiredRel == "" {
		return record, fmt.Errorf("unsafe backfill destination: %s", requested)
	}
	if err := root.MkdirAll(filepath.Dir(desiredRel), 0o755); err != nil {
		return record, err
	}
	if !plainOutputParents(root, desiredRel) {
		return record, fmt.Errorf("backfill destination uses a directory alias: %s", requested)
	}
	desiredPath := requested
	if requested != currentPath && outputOccupied(requested) {
		desiredPath = makeUniqueAcrossRoots(requested, outputRoot, outputRoot)
		desiredRel = outputChild(outputRoot, desiredPath)
		record.RequestedOutput = requested
	} else if requested != currentPath {
		record.RequestedOutput = ""
	}

	tempFile, err := os.CreateTemp(filepath.Dir(currentPath), ".gtf-backfill-*"+filepath.Ext(currentPath))
	if err != nil {
		return record, err
	}
	tempPath := tempFile.Name()
	tempRel := outputChild(outputRoot, tempPath)
	defer func() {
		_ = root.Remove(tempRel)
		_ = root.Remove(tempRel + ".xmp")
	}()
	copyErr := copyBackfillSource(root, currentRel, tempFile, info, record.expectedOutputHash())
	closeErr := tempFile.Close()
	if copyErr != nil {
		return record, copyErr
	}
	if closeErr != nil {
		return record, closeErr
	}

	metadataResult := MetadataApplyResult{}
	if options.WriteMetadata {
		metadataResult, err = ApplyMetadata(tempPath, *plan.Metadata, options.ConflictPolicy)
		if err != nil {
			return record, fmt.Errorf("write metadata: %w", err)
		}
		if options.VerifyWrites && metadataResult.MetadataWritten {
			if err := VerifyMetadata(tempPath, metadataResult.MetadataPlan); err != nil {
				return record, fmt.Errorf("verify metadata: %w", err)
			}
		}
	}
	if options.WriteXMPSidecars {
		xmpResult, xmpErr := WriteMetadataXMPSidecar(tempPath, *plan.Metadata, options.ConflictPolicy)
		if xmpErr != nil {
			return record, fmt.Errorf("write XMP sidecar: %w", xmpErr)
		}
		metadataResult.MetadataWritten = metadataResult.MetadataWritten || xmpResult.MetadataWritten
		metadataResult.UsedXMPSidecar = xmpResult.UsedXMPSidecar
		metadataResult.XMPHash = xmpResult.XMPHash
		if len(metadataResult.Conflicts) == 0 {
			metadataResult.Conflicts = xmpResult.Conflicts
		}
	}

	// ExifTool can run for some time. Recheck the saved pair before replacing
	// media or moving the original to a different date folder.
	updatedHash := record.expectedOutputHash()
	if options.WriteMetadata {
		updatedHash, err = HashFile(tempPath)
		if err != nil {
			return record, fmt.Errorf("hash updated output: %w", err)
		}
	}
	saved, ok := readSavedOutput(root, currentRel)
	if !ok || saved.media != record.expectedOutputHash() || saved.xmp != "" || !plainOutputParents(root, desiredRel) ||
		(currentRel != desiredRel && outputOccupied(desiredPath)) {
		return record, fmt.Errorf("saved media or destination changed during backfill")
	}
	if currentRel != desiredRel || updatedHash != saved.media {
		if err := root.Rename(tempRel, desiredRel); err != nil {
			return record, fmt.Errorf("publish repaired output: %w", err)
		}
	}
	if metadataResult.XMPHash != "" {
		if err := root.Rename(tempRel+".xmp", desiredRel+".xmp"); err != nil {
			return record, fmt.Errorf("publish new XMP sidecar: %w", err)
		}
	}
	if currentRel != desiredRel {
		if err := root.Remove(currentRel); err != nil {
			return record, fmt.Errorf("remove old output after move: %w", err)
		}
	}
	record.OutputHash = updatedHash

	record.SidecarPath = plan.SidecarPath
	record.SidecarHash = plan.Metadata.sidecarHash
	record.setMetadataOptions(options)
	record.MatchStatus = MatchStatusMatched
	record.MatchStrategy = plan.MatchStrategy
	record.MatchCandidates = plan.MatchCandidates
	record.UsedPartnerSidecar = plan.MatchStrategy == MatchStrategyPartner
	record.OutputPath = desiredPath
	record.StagedPath = ""
	record.MetadataWritten = metadataResult.MetadataWritten
	record.MetadataVerified = options.VerifyWrites && metadataResult.MetadataWritten && !metadataResult.UsedXMPSidecar
	record.UsedXMPSidecar = metadataResult.UsedXMPSidecar
	record.XMPHash = metadataResult.XMPHash
	record.Conflicts = metadataResult.Conflicts
	record.Error = ""
	record.UpdatedAt = time.Now().UTC()
	if metadataResult.MetadataWritten {
		record.Status = OperationCopiedWithMetadata
	}
	if dateSelection.Source != "" {
		record.FolderDateSource = dateSelection.Source
		record.FolderYear = dateSelection.Time.UTC().Year()
		if dateSelection.MonthKnown {
			record.FolderMonth = int(dateSelection.Time.UTC().Month())
		}
	}
	return record, nil
}

// Verify the bytes being copied without a separate full read of a large video.
func copyBackfillSource(root *os.Root, path string, temp *os.File, info os.FileInfo, expected string) error {
	src, err := root.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(temp, hash), src); err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != expected {
		return fmt.Errorf("saved media has changed")
	}
	return temp.Chmod(info.Mode().Perm())
}

func writeSidecarBackfillReport(stateDir string, result SidecarBackfillResult) (string, error) {
	reportDir := filepath.Join(stateDir, "reports")
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return "", err
	}
	timestamped := filepath.Join(reportDir, "sidecar-backfill-"+result.FinishedAt.Format("20060102-150405")+".json")
	result.ReportPath = timestamped
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(timestamped, data, 0o644); err != nil {
		return "", err
	}
	latest := filepath.Join(reportDir, "sidecar-backfill-latest.json")
	if err := os.WriteFile(latest, data, 0o644); err != nil {
		return "", err
	}
	return timestamped, nil
}
