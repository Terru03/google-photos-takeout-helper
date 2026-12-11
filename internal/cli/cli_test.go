package cli

import (
	"reflect"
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
