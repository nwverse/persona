//go:build persona_without_recording || persona_core_only

package all

// Wave C1a compile-time contract for the trimmed builds. The recording module's composition-root registration
// (recording.go) is excluded by either tag, so the recordinghost port has no provider and Builtin() omits the module.
// These assertions run ONLY under -tags persona_without_recording or -tags persona_core_only; the matching full-build
// behavior is locked by the untagged and !persona_* suites. They pin the "built out == switched off" seam that Wave C
// relies on while moving the runtime into the standard extension.

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// The recording module id must not be in the linked built-in list in either trimmed build.
func TestWaveC1aRecordingAbsentFromBuiltinUnderTrimTags(t *testing.T) {
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if slices.Contains(ids, "recording") {
		t.Fatalf("recording module linked under a trimmed build: %v", ids)
	}
}

func TestRecordingC5dTrimmed(t *testing.T) {
	store := &trimmedSelectionStore{}
	runtime, err := meetingbook.NewConfiguredRecordingRuntime(context.Background(), false, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.Enabled() || runtime.Ready() || store.calls != 0 {
		t.Fatalf("trimmed build enabled recording: enabled=%v ready=%v reads=%d", runtime.Enabled(), runtime.Ready(), store.calls)
	}
}

type trimmedSelectionStore struct{ calls int }

func (s *trimmedSelectionStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	s.calls++
	*(out.(*meetingbook.WriterSetting)) = meetingbook.WriterSetting{Mode: meetingbook.WriterCandidate}
	return true, nil
}

// The recording extension check reports not in this build under trim tags.
func TestWaveC1aRecordingHostSeamAbsentUnderTrimTags(t *testing.T) {
	set := moduleswitch.Set{}
	if meetingbook.RecordingInBuild(set) {
		t.Fatal("meetingbook.RecordingInBuild is true in a trimmed build")
	}
}
