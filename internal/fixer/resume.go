package fixer

import (
	"os"
	"path/filepath"
)

// Older records can only prove a byte-for-byte copy.
func (r ProcessRecord) expectedOutputHash() string {
	if r.OutputHash == "" {
		return r.SourceHash
	}
	return r.OutputHash
}

func matchesFileHash(path, expected string) bool {
	if path == "" || expected == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	actual, err := HashFile(path)
	return err == nil && actual == expected
}

func (r *ProcessRecord) setMetadataOptions(options ProcessOptions) {
	r.MetadataMode = MetadataOutputModeForOptions(options)
	r.ConflictPolicy = options.ConflictPolicy
	r.VerifyWrites = options.VerifyWrites
}

func (r ProcessRecord) sameMetadataOptions(other ProcessRecord) bool {
	return r.MetadataMode == other.MetadataMode && r.ConflictPolicy == other.ConflictPolicy &&
		r.VerifyWrites == other.VerifyWrites
}

// XMP is written for each path. Embedded metadata is shared by every link.
func (r ProcessRecord) canReuseMediaFrom(other ProcessRecord) bool {
	if !r.MetadataMode.WritesFiles() || r.MatchStatus != MatchStatusMatched {
		return other.expectedOutputHash() == r.SourceHash
	}
	return r.SidecarHash != "" && r.SidecarHash == other.SidecarHash &&
		other.MatchStatus == MatchStatusMatched && r.sameMetadataOptions(other)
}

func (r *ProcessRecord) resumeFrom(previous ProcessRecord, requested string) bool {
	if previous.Status == OperationDryRun || previous.Error != "" || previous.SourceHash != r.SourceHash ||
		previous.MatchStatus != r.MatchStatus || previous.SidecarHash != r.SidecarHash || !r.sameMetadataOptions(previous) {
		return false
	}
	// Remember the requested path when a collision produced a numbered copy.
	if previous.OutputPath != requested && (previous.RequestedOutput != requested ||
		filepath.Dir(previous.OutputPath) != filepath.Dir(requested)) {
		return false
	}
	if !matchesFileHash(previous.OutputPath, previous.expectedOutputHash()) {
		return false
	}
	if previous.XMPHash != "" && !matchesFileHash(previous.OutputPath+".xmp", previous.XMPHash) {
		return false
	}
	// Keep this run's source and match details, even if the input root moved.
	r.OutputPath = previous.OutputPath
	r.RequestedOutput = previous.RequestedOutput
	r.OutputHash = previous.expectedOutputHash()
	r.XMPHash = previous.XMPHash
	r.MetadataWritten = previous.MetadataWritten
	r.MetadataVerified = previous.MetadataVerified
	r.UsedXMPSidecar = previous.UsedXMPSidecar
	r.Conflicts = previous.Conflicts
	r.DuplicateOf = previous.DuplicateOf
	r.ExistingOutput = previous.ExistingOutput || previous.Status == OperationSkippedExisting
	r.Status = OperationSkippedResume
	return true
}

func (r ProcessRecord) verifiedDuplicate(workingRoot, finalRoot string) bool {
	if r.Status == OperationDryRun || r.Error != "" || r.OutputPath == "" {
		return false
	}
	path := r.OutputPath
	if !sameOutputRoot(workingRoot, finalRoot) && !FileExists(path) {
		staged, err := mapOutputPath(finalRoot, workingRoot, path)
		if err != nil || r.StagedPath != staged {
			return false
		}
		path = staged
	}
	return matchesFileHash(path, r.expectedOutputHash())
}
