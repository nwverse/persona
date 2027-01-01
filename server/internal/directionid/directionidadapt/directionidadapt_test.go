package directionidadapt_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

func TestStoredIDsReplayUnchanged(t *testing.T) {
	for _, raw := range []string{"", "conversation-1", "dir_1"} {
		r := directionidadapt.Record{ID: raw}
		if got := directionidadapt.Store(directionidadapt.Restore(r)); got != r {
			t.Errorf("stored %q came back as %q", raw, got.ID)
		}
	}
}
