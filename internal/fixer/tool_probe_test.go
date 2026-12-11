package fixer

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestToolProbeStopsHungProcess(t *testing.T) {
	const child = "GTF_TEST_STALLED_PROBE"
	if os.Getenv(child) == "1" {
		time.Sleep(15 * time.Second)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(child, "1")
	start := time.Now()
	_, err = probeTool(500*time.Millisecond, exe, "-test.run=^TestToolProbeStopsHungProcess$")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung tool returned %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("timed out probe took %s", elapsed)
	}
}
