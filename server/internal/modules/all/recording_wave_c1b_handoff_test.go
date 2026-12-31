//go:build !persona_without_recording && !persona_core_only

package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestRecordingMetadataRetainedAfterStandardRetirement pins the post-#51770 state:
// the duplicate bundled server/extensions/recording program is retired while
// recordingMetadata continues announcing the module.recording feature flag and
// retired_manifests/recording.json remains registered for upgrade takeover.
func TestRecordingC5eHandoffSealedAndLegacyRollbackLinked(t *testing.T) {
	set := moduleswitch.Set{} // zero set: every linked module on

	for _, candidate := range builtinext.StandardExtensions(set) {
		if candidate.Subcommand == "recording" {
			t.Fatal("retired bundled recording standard extension must not be registered")
		}
	}
	if meetingbook.RecordingCompiled() {
		t.Fatal("meetingbook.RecordingCompiled must be false after bundled recording retirement")
	}
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if !slices.Contains(ids, "recording") {
		t.Fatalf("recording metadata missing from the linked built-in modules: %v", ids)
	}
}
