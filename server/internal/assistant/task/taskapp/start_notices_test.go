package taskapp

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestKeepStartNotices(t *testing.T) {
	dropped := UnsupportedStartNotices("en", "omp", "omp", "default", "high")
	if len(dropped) != 2 {
		t.Fatalf("dropped notices = %+v, want the mode and the effort", dropped)
	}
	swapped := assistantwire.LaunchNoticeWire{Kind: assistantwire.LaunchNoticeNote, Text: "another launcher was used"}
	prev := &assistantwire.ResolvedLaunchWire{LegacyLauncher: "omp", Notices: append([]assistantwire.LaunchNoticeWire{swapped}, dropped...)}
	next := assistantwire.ResolvedLaunchWire{Runtime: "omp"}

	next.Notices = KeepStartNotices(prev, next)
	if !slices.Equal(next.Notices, dropped) {
		t.Fatalf("kept %+v, want only the dropped options %+v", next.Notices, dropped)
	}
	if again := KeepStartNotices(prev, next); !slices.Equal(again, dropped) {
		t.Fatalf("resolving again repeated a notice: %+v", again)
	}
	for name, from := range map[string]*assistantwire.ResolvedLaunchWire{"no earlier resolution": nil, "another launcher": {LegacyLauncher: "traex", Notices: dropped}} {
		if got := KeepStartNotices(from, assistantwire.ResolvedLaunchWire{LegacyLauncher: "omp"}); len(got) != 0 {
			t.Fatalf("%s: kept %+v", name, got)
		}
	}
}
