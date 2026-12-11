package dispatchworkspaceadapt_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchworkspace/dispatchworkspaceadapt"
)

func TestResolveRecord(t *testing.T) {
	got := dispatchworkspaceadapt.Resolve(dispatchworkspaceadapt.Record{
		CallerSpace: "example-space",
		SpaceDir:    "/state/tracks/example-space",
		Cwd:         `/state/tracks/example-space/trips`,
	})
	if got.Failure != "" || got.Mode != "space" || got.Space != "example-space" || got.TargetSubpath != "trips" {
		t.Fatalf("Resolve = %+v", got)
	}
}

func TestResolveRecordMapsFailureCode(t *testing.T) {
	got := dispatchworkspaceadapt.Resolve(dispatchworkspaceadapt.Record{
		CallerSpace:   "example-space",
		SpaceDir:      "/state/tracks/example-space",
		Cwd:           "/state/assistant",
		MainAssistant: true,
	})
	if got.Failure != "dispatchworkspace.cwd.main_assistant" {
		t.Fatalf("Failure = %q", got.Failure)
	}
}
