package history

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRepairDropsWholeDamagedQuietIntervals(t *testing.T) {
	raw := []byte(`{"pace":{"quiet":[["","2026-07-01T13:00:00Z"],["2026-07-01T12:00:00Z","bad"],[null,"2026-07-01T13:00:00Z"],["2026-07-01T14:00:00Z","2026-07-01T13:00:00Z"],["2026-07-01T12:00:00Z","2026-07-01T13:00:00Z"]]},"calls":9}`)
	fixed, count, err := RepairStatusTimes(raw)
	if err != nil || count != 4 {
		t.Fatalf("repairs=%d error=%v", count, err)
	}
	var st struct {
		Pace  struct{ Quiet [][2]time.Time }
		Calls int
	}
	if err := json.Unmarshal(fixed, &st); err != nil || len(st.Pace.Quiet) != 1 || st.Calls != 9 || st.Pace.Quiet[0][0].IsZero() {
		t.Fatal("repair kept a fabricated interval", string(fixed), err)
	}
	if _, again, err := RepairStatusTimes(fixed); err != nil || again != 0 {
		t.Fatal("repair is not idempotent", err)
	}
}
