package fixer

import "testing"

func TestProcessClosesProgressOnInvalidInput(t *testing.T) {
	progress := make(chan Progress)
	root := t.TempDir()
	if err := Process(t.Context(), root, root, progress, ProcessOptions{}); err == nil {
		t.Fatal("expected invalid path")
	}
	select {
	case _, ok := <-progress:
		if ok {
			t.Fatal("unexpected progress on failed validation")
		}
	default:
		t.Fatal("caller would block waiting for progress after validation failed")
	}
}
