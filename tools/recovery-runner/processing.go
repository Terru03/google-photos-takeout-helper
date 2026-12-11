package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type processorDir struct {
	path string
	info os.FileInfo
}

func newProcessorDir(parent string) (processorDir, error) {
	path, err := os.MkdirTemp(parent, "gtf-run-")
	if err != nil {
		return processorDir{}, err
	}
	// Capture the ID from an open handle. A path-only stat on Windows can
	// defer the ID lookup until cleanup, after the path has been replaced.
	dir, err := os.Open(path)
	if err != nil {
		return processorDir{}, err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return processorDir{}, err
	}
	return processorDir{path: path, info: info}, nil
}

func (d processorDir) cleanup(failed bool) error {
	current, err := os.Lstat(d.path)
	if err != nil {
		return err
	}
	if !current.IsDir() || !os.SameFile(d.info, current) {
		return fmt.Errorf("refusing to remove replaced processor directory %s", d.path)
	}
	if failed {
		return os.RemoveAll(d.path)
	}
	// The processor should leave empty folders on success. Stop the queue
	// and retain any unexpected output for review.
	return os.Remove(d.path)
}

func runZipProcessor(ctx context.Context, cfg config, out io.Writer, target string) error {
	work, err := newProcessorDir(cfg.workDir)
	if err != nil {
		return err
	}
	staging, err := newProcessorDir(cfg.stagingDir)
	if err != nil {
		return errors.Join(err, work.cleanup(false))
	}
	cfg.workDir, cfg.stagingDir = work.path, staging.path
	err = runCommand(ctx, out, cfg.cliTool, buildZipProcessArgs(cfg, target)...)
	cleanupErr := errors.Join(work.cleanup(err != nil), staging.cleanup(err != nil))
	if cleanupErr != nil {
		// A cleanup error must halt the queue even when processing failed.
		return fmt.Errorf("processor cleanup for %s: %w", filepath.Base(target), errors.Join(err, cleanupErr))
	}
	if err != nil {
		return fmt.Errorf("%w: process %s: %v", errDeferZip, filepath.Base(target), err)
	}
	return nil
}
