package cli

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Terru03/google-photos-takeout-helper/internal/fixer"
)

func TestParseWorkRootsUsesRepeatedFlagsAndPool(t *testing.T) {
	got := ParseWorkRoots(
		[]string{`C:\Takeout_Incoming`, " ", `E:\Takeout_Incoming`},
		`F:\Takeout_Incoming; ;G:\Takeout_Incoming`,
	)
	want := []string{
		`C:\Takeout_Incoming`,
		`E:\Takeout_Incoming`,
		`F:\Takeout_Incoming`,
		`G:\Takeout_Incoming`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v want %#v", got, want)
	}
}

func TestFirstCLIWorkRootKeepsSingleWorkBehavior(t *testing.T) {
	if got := firstCLIWorkRoot([]string{`C:\Takeout_Incoming`}); got != `C:\Takeout_Incoming` {
		t.Fatalf("got %q", got)
	}
}

func TestProfilesRespectExplicitDryRun(t *testing.T) {
	for _, name := range []string{"recommended-safe", "immich", "audit-only"} {
		options := fixer.ProcessOptions{DryRun: true}
		if err := applyOutputProfile(name, &options); err != nil || !options.DryRun {
			t.Fatalf("%s override of explicit dry run: %+v %v", name, options, err)
		}
	}
}

func TestFolderMotionPhotos(t *testing.T) {
	// Main uses global flags and exits the process on errors.
	if os.Getenv("GTF_TEST_FOLDER_CLI") == "1" {
		os.Args = append([]string{"gtf-cli"}, flag.Args()...)
		flag.CommandLine = flag.NewFlagSet("gtf-cli", flag.ExitOnError)
		Main()
		return
	}

	input := t.TempDir()
	if err := os.WriteFile(filepath.Join(input, "IMG_0001.jpg"), []byte("image"), 0o644); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		flags     []string
		wantMerge bool
	}{
		{"dry-run", []string{"--dry-run"}, false},
		{"audit-only", []string{"--profile", "audit-only"}, false},
		{"normal", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := t.TempDir()
			args := []string{"-test.run=^TestFolderMotionPhotos$", "--",
				"--input", input, "--output", output, "--metadata-mode", "none", "--restore-mov=false",
				"--motion-photos", "--motionphoto2", filepath.Join(output, "missing-tool.exe")}
			cmd := exec.CommandContext(t.Context(), exe, append(args, tc.flags...)...)
			cmd.Env = append(os.Environ(), "GTF_TEST_FOLDER_CLI=1")
			log, err := cmd.CombinedOutput()
			if tc.wantMerge {
				if err == nil || !strings.Contains(string(log), "MotionPhoto2 not found") {
					t.Fatalf("expected missing motion tool error, got %v\n%s", err, log)
				}
				return
			}
			if err != nil || !strings.Contains(string(log), "Done") {
				t.Fatalf("expected preview to finish without MotionPhoto2, got %v\n%s", err, log)
			}
			if _, err := os.Stat(filepath.Join(output, ".gtf", "reports", "latest.json")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
