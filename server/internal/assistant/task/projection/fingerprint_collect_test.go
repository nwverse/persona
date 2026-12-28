package projection_test

import (
	"testing"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCollectFingerprintsReusesCachedDigests(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	s1 := assistantwire.TaskSummary{ID: "t1", Manager: assistantwire.AssistantID, Title: "One", Phase: assistantwire.CoreTaskPhaseDone, UpdatedAt: now}
	s2 := assistantwire.TaskSummary{ID: "t2", Manager: assistantwire.AssistantID, Title: "Two", Phase: assistantwire.CoreTaskPhaseWorking, UpdatedAt: now}
	fp1 := taskview.Fingerprint(s1)
	fp2 := taskview.Fingerprint(s2)

	rows := []struct {
		inc bool
		fp  [32]byte
		sum assistantwire.TaskSummary
	}{
		{true, fp1, s1},
		{false, [32]byte{}, s1},
		{true, [32]byte{}, s2},
	}
	got := taskview.CollectFingerprints(len(rows), func(i int) (bool, [32]byte, assistantwire.TaskSummary) {
		return rows[i].inc, rows[i].fp, rows[i].sum
	})
	if len(got) != 2 || got[0] != fp1 || got[1] != fp2 {
		t.Fatalf("CollectFingerprints = %x, want [%x %x]", got, fp1, fp2)
	}
}
