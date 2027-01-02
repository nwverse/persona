package taskapp

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A launcher can advertise modes its agent does not take by default: the mode then runs, so no note says it was dropped.
func TestUnsupportedStartNoticesHonorAdvertisedModes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		modes proto.PermissionModeSet
		want  int
	}{
		{"no advertised modes", 0, 1},
		{"advertised modes", proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass), 0},
	} {
		got := UnsupportedStartNotices("en", "pi", models.StartAgent{Agent: "pi", PermissionModes: tc.modes}, proto.ModeDefault, "")
		if len(got) != tc.want || tc.want == 1 && got[0].Original != proto.ModeDefault {
			t.Fatalf("%s: notices = %+v, want %d", tc.name, got, tc.want)
		}
	}
}

func TestKeepStartNotices(t *testing.T) {
	dropped := UnsupportedStartNotices("en", "omp", models.StartAgent{Agent: "omp"}, "default", "high")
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
