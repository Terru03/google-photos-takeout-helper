package main

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

func runnerOutputPaths(dir string, now time.Time) (string, string) {
	id := now.UTC().Format("20060102-150405") + "-" + rand.Text()
	return filepath.Join(dir, "runner-"+id+".log"), filepath.Join(dir, "queue-"+id+".json")
}

// Publish only complete, flushed files. Never truncate a path supplied by
// another run or follow a predictable temporary filename.
func publishNewFile(path string, write func(*os.File) error) error {
	output, err := os.CreateTemp(filepath.Dir(path), ".recovery-*")
	if err != nil {
		return err
	}
	temp := output.Name()
	owned, err := output.Stat()
	if err != nil {
		output.Close()
		return err
	}
	stillOwned := func() bool {
		current, err := os.Lstat(temp)
		return err == nil && current.Mode().IsRegular() && os.SameFile(owned, current)
	}
	defer func() {
		output.Close()
		if stillOwned() {
			os.Remove(temp)
		}
	}()
	if err := write(output); err != nil {
		return err
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	if !stillOwned() {
		return fmt.Errorf("temporary file changed before publishing %s", path)
	}
	if err := publishExclusive(temp, path); err != nil {
		return fmt.Errorf("cannot publish new recovery file %s: %w", path, err)
	}
	if runtime.GOOS == "windows" {
		return nil // MoveFileEx already requested write-through.
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
