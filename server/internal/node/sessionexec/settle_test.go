package sessionexec

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAtRest(t *testing.T) {
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted, proto.StatusOffline} {
		if !AtRest(status) {
			t.Errorf("AtRest(%q) = false, want true", status)
		}
	}
	for _, status := range []string{proto.StatusWorking, proto.StatusBlocked, proto.StatusUnknown, "starting", ""} {
		if AtRest(status) {
			t.Errorf("AtRest(%q) = true, want false", status)
		}
	}
}
