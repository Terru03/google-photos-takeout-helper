package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Terru03/google-photos-takeout-helper/tools/internal/rescueid"
)

const testBlock = 64 * 1024

type interruptedReader struct{ *os.File }

func (r interruptedReader) ReadAt(p []byte, off int64) (int, error) {
	switch off {
	case testBlock:
		// A bad block forces a real checkpoint with a pending retry.
		return 0, errors.New("simulated transient error")
	case 3 * testBlock:
		// Another block has been written since publication. Wait for the
		// parent to kill this process without a graceful shutdown.
		fmt.Println("KILL-HERE")
		time.Sleep(time.Minute)
	}
	return r.File.ReadAt(p, off)
}

func TestRescueChild(t *testing.T) {
	mode := os.Getenv("RESCUE_TEST_MODE")
	if mode == "" {
		return
	}
	dir := os.Getenv("RESCUE_TEST_DIRECTORY")
	source := filepath.Join(dir, "source.zip")
	target := filepath.Join(dir, "target.zip")
	if mode != "interrupt" {
		flag.CommandLine = flag.NewFlagSet("rescue-file", flag.ExitOnError)
		os.Args = []string{"rescue-file", "-source", source, "-target", target, "-coarse-block", "64K"}
		if mode == "reverse" || mode == "accept-legacy-state" {
			os.Args = append(os.Args, "-"+mode)
		}
		main()
		return
	}

	src, err := os.Open(source)
	check(err)
	info, err := src.Stat()
	check(err)
	id, err := rescueid.ID(src)
	check(err)
	path := target + ".rescue-state.json"
	dst, _, err := openRescueTarget(target, path, target+".rescue.log")
	check(err)
	check(dst.Truncate(info.Size()))
	log, err := os.Create(target + ".rescue.log")
	check(err)
	state, _, err := loadOrMakeState(path, source, target, info, testBlock)
	check(err)
	check(bindRescueFiles(state, id, dst, false))
	state.LogID, err = rescueid.SingleLinkID(log)
	check(err)
	check(saveState(path, state, dst))
	check(runCoarse(interruptedReader{src}, dst, path, log, state, &progressState{}, &atomic.Bool{}, testBlock))
	t.Fatal("expected child process to be killed")
}

func rescueChild(t *testing.T, dir, mode string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRescueChild$")
	cmd.Env = append(os.Environ(), "RESCUE_TEST_MODE="+mode, "RESCUE_TEST_DIRECTORY="+dir)
	return cmd
}

func TestResumeAfterProcessKill(t *testing.T) {
	for _, mode := range []string{"forward", "reverse"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "source.zip")
			target := filepath.Join(dir, "target.zip")
			path := target + ".rescue-state.json"
			data := bytes.Repeat([]byte{1, 2, 3}, testBlock+17)
			if err := os.WriteFile(source, data, 0o600); err != nil {
				t.Fatal(err)
			}
			child := rescueChild(t, dir, "interrupt")
			child.Stderr = os.Stderr
			out, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			scanner := bufio.NewScanner(out)
			for scanner.Scan() && scanner.Text() != "KILL-HERE" {
			}
			if scanner.Text() == "KILL-HERE" {
				checkCompetingResume(t, dir, mode, target)
			}
			killErr := child.Process.Kill()
			waitErr := child.Wait()
			if scanner.Text() != "KILL-HERE" || killErr != nil || waitErr == nil {
				t.Fatalf("interruption failed: kill=%v wait=%v", killErr, waitErr)
			}
			info, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			state, resumed, err := loadOrMakeState(path, source, target, info, testBlock)
			if err != nil || !resumed || state.Offset != 2*testBlock || len(state.Ranges) != 1 {
				t.Fatalf("unexpected checkpoint: %+v %v", state, err)
			}
			// Model a torn write in the region beyond the saved cursor.
			dst, err := os.OpenFile(target, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = dst.WriteAt([]byte{0xFE}, state.Offset)
			closeErr := dst.Close()
			if err != nil || closeErr != nil {
				t.Fatalf("simulate torn write: %v %v", err, closeErr)
			}
			if output, err := rescueChild(t, dir, mode).CombinedOutput(); err != nil {
				t.Fatalf("resume failed: %v\n%s", err, output)
			}
			state, resumed, err = loadOrMakeState(path, source, target, info, testBlock)
			if err != nil || !resumed || state.Phase != "done" || len(state.FinalBad) != 0 {
				t.Fatalf("incomplete after resume: %+v %v", state, err)
			}
			for _, name := range []string{source, target} {
				if got, err := os.ReadFile(name); err != nil || !bytes.Equal(got, data) {
					t.Fatalf("%s differs from original: %v", name, err)
				}
			}
		})
	}
}

func checkCompetingResume(t *testing.T, dir, mode, target string) {
	t.Helper()
	before := make(map[string][]byte)
	for _, path := range []string{target, target + ".rescue-state.json", target + ".rescue.log"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("snapshot %s: %v", path, err)
			return
		}
		before[path] = data
	}
	if out, err := rescueChild(t, dir, mode).CombinedOutput(); err == nil || !bytes.Contains(out, []byte("lock rescue target")) {
		t.Errorf("second writer was not refused: %v %s", err, out)
	}
	for path, previous := range before {
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, previous) {
			t.Errorf("competing resume changed %s: %v", path, err)
		}
	}
}

func TestLegacyCheckpointRequiresExplicitUpgrade(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.zip")
	target := filepath.Join(dir, "target.zip")
	path := target + ".rescue-state.json"
	for _, file := range []string{source, target} {
		if err := os.WriteFile(file, []byte("takeout"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	legacy := rescueState{Version: 1, Source: source, Target: target, SourceSize: info.Size(),
		SourceModTime: info.ModTime().UnixNano(), Phase: "done", BlockSize: 512}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := rescueChild(t, dir, "forward").CombinedOutput(); err == nil || !bytes.Contains(out, []byte("accept-legacy-state")) {
		t.Fatalf("legacy state was not deferred: %v %s", err, out)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("legacy state was overwritten")
	}
	if out, err := rescueChild(t, dir, "accept-legacy-state").CombinedOutput(); err != nil {
		t.Fatalf("legacy upgrade failed: %v %s", err, out)
	}
	state, resumed, err := loadOrMakeState(path, source, target, info, testBlock)
	if err != nil || !resumed || state.Version != stateVersion || state.Checksum == "" || state.TargetID == "" || state.SourceID == "" {
		t.Fatalf("identity missing after upgrade: %+v %v", state, err)
	}
	if err := os.WriteFile(target, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := rescueChild(t, dir, "accept-legacy-state").CombinedOutput(); err == nil || !bytes.Contains(out, []byte("target identity")) {
		t.Fatalf("same-size edit accepted: %v %s", err, out)
	}
}

func TestCheckpointProtectsCommittedDataOnly(t *testing.T) {
	state := rescueState{Version: stateVersion, Phase: "refine", BlockSize: testBlock,
		SourceSize: testBlock * 2, Ranges: []byteRange{{Start: 0, Size: testBlock}}}
	dst, err := os.Create(filepath.Join(t.TempDir(), "target"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := dst.Truncate(state.SourceSize); err != nil {
		t.Fatal(err)
	}
	if err := bindRescueFiles(&state, "original", dst, false); err != nil {
		t.Fatal(err)
	}
	if err := saveState(filepath.Join(t.TempDir(), "state"), &state, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.WriteAt([]byte{1}, 0); err != nil {
		t.Fatal(err)
	}
	if err := bindRescueFiles(&state, "original", dst, true); err != nil {
		t.Fatalf("rejected a legitimate uncheckpointed retry: %v", err)
	}
	if err := bindRescueFiles(&state, "different", dst, true); err == nil {
		t.Fatal("accepted a replaced source")
	}
	edited := state
	edited.RangeOffset = testBlock
	if err := bindRescueFiles(&edited, "original", dst, true); err == nil {
		t.Fatal("accepted a changed but structurally valid cursor")
	}
	if _, err := dst.WriteAt([]byte{2}, state.SourceSize-1); err != nil {
		t.Fatal(err)
	}
	if err := bindRescueFiles(&state, "original", dst, true); err == nil {
		t.Fatal("accepted changed committed bytes")
	}
}

func TestRejectAliasedRescuePaths(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "source"), filepath.Join(dir, "target")
	state, log := target+".rescue-state.json", target+".rescue.log"
	if err := os.WriteFile(source, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{source, target, log} {
		if err := checkRescuePaths(source, target, alias, log); err == nil {
			t.Fatalf("accepted checkpoint alias %s", alias)
		}
	}
	if err := os.Link(source, log); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := checkRescuePaths(source, target, state, log); err == nil {
		t.Fatal("accepted hard-linked log pointing to source")
	}
}
