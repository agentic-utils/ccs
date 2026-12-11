package transcript

import (
	"slices"
	"testing"
)

// A conversation ccs launched is resumed with its launch folder and ccs's
// settings folder again, so it keeps its name (and the parent recorded under
// it) and sessions.Named finds it; any other resumes bare.
func TestAgyResumeArgsKeepLaunchFolder(t *testing.T) {
	old := agyLaunchDirs
	t.Cleanup(func() { agyLaunchDirs = old })
	agyLaunchDirs = func(id string) []string {
		if id == "c-launched" {
			return []string{"/l/agy-test", "/s"}
		}
		return nil
	}
	got := AgyResumeArgs("agy", Conversation{SessionID: "c-launched"})
	want := []string{"agy", "--conversation", "c-launched", "--add-dir", "/l/agy-test", "--add-dir", "/s"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := AgyResumeArgs("agy", Conversation{SessionID: "c-other"}); !slices.Equal(got, []string{"agy", "--conversation", "c-other"}) {
		t.Errorf("got %v", got)
	}
}
