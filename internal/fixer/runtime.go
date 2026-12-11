package fixer

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

const toolProbeTimeout = 30 * time.Second

// A stalled version or help command must not block the recovery queue before
// processing starts. Limit pipe draining if a wrapper leaves a child running.
func probeTool(timeout time.Duration, path, flag string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := newHiddenCommandContext(ctx, path, flag)
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() != nil {
		return output, fmt.Errorf("tool check timed out after %s: %w", timeout, ctx.Err())
	}
	return output, err
}

var exifToolVersionPattern = regexp.MustCompile(`^\d+(\.\d+)+$`)

type ExifToolInfo struct {
	Path    string
	Version string
}

var exifToolPathOverride string

func SafeGo(name string, fn func()) {
	go func() {
		defer RecoverPanic(name)
		fn()
	}()
}

func RecoverPanic(component string) {
	if recovered := recover(); recovered != nil {
		Log(LoggerError, "Panic recovered in %s: %v\n%s", component, recovered, string(debug.Stack()))
	}
}

func ValidateProcessingDependencies(options ProcessOptions) (*ExifToolInfo, error) {
	if !needsExifTool(options) {
		return nil, nil
	}
	return DetectExifTool()
}

func needsExifTool(options ProcessOptions) bool {
	options = options.Normalized()
	return options.WriteMetadata ||
		options.VerifyWrites ||
		options.RestoreMOVExtension ||
		options.MonthSubfolders ||
		options.AlbumMode == AlbumModeTimelineOnly
}

func DetectExifTool() (*ExifToolInfo, error) {
	path, err := exec.LookPath(getExifToolPath())
	if err != nil {
		return nil, fmt.Errorf("ExifTool is required for metadata, verification, and MOV restoration. Install it or use a bundled release: %w", err)
	}

	output, err := probeTool(toolProbeTimeout, path, "-ver")
	if err != nil {
		return nil, fmt.Errorf("ExifTool was found at %s but could not be executed: %w: %s", path, err, strings.TrimSpace(string(output)))
	}

	version := ""
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		line = strings.TrimSpace(line)
		if exifToolVersionPattern.MatchString(line) {
			version = line
		}
	}
	if version == "" {
		version = strings.TrimSpace(string(output))
	}
	if version == "" {
		return nil, fmt.Errorf("ExifTool was found at %s but returned an empty version string", path)
	}

	return &ExifToolInfo{
		Path:    path,
		Version: version,
	}, nil
}
