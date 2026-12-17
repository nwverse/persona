package admissionline

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const swapR1GiB = int64(1 << 30)

func TestSwapRuleCasesRelocatedFromRoot(t *testing.T) {
	cases := []struct {
		name, osName      string
		total, memUsed    int64
		swapUsed, swapCap int64
		want              string
	}{
		{"linux denies at 96% with 3GiB free", "linux", 16 * swapR1GiB, 13 * swapR1GiB, 58 * swapR1GiB / 10, 6 * swapR1GiB, "assistant-tasks.admission_swap"},
		{"below the line", "linux", 16 * swapR1GiB, 13 * swapR1GiB, 4 * swapR1GiB, 6 * swapR1GiB, ""},
		{"just below the line", "linux", 16 * swapR1GiB, 13 * swapR1GiB, 79 * swapR1GiB / 100, swapR1GiB, ""},
		{"stale swap with memory free", "linux", 16 * swapR1GiB, 6 * swapR1GiB, 6 * swapR1GiB, 6 * swapR1GiB, ""},
		{"a quarter free is enough", "linux", 16 * swapR1GiB, 12 * swapR1GiB, 6 * swapR1GiB, 6 * swapR1GiB, ""},
		{"no swap configured", "linux", 16 * swapR1GiB, 13 * swapR1GiB, 0, 0, ""},
		{"no swap reading", "linux", 16 * swapR1GiB, 13 * swapR1GiB, 5 * swapR1GiB, 0, ""},
		{"out of range reading", "linux", 16 * swapR1GiB, 13 * swapR1GiB, 7 * swapR1GiB, 6 * swapR1GiB, ""},
		{"negative reading", "linux", 16 * swapR1GiB, 13 * swapR1GiB, -1, 6 * swapR1GiB, ""},
		{"unused swap", "linux", 16 * swapR1GiB, 13 * swapR1GiB, 0, 6 * swapR1GiB, ""},
		{"36GiB normal dynamic swapfile", "darwin", 36 * swapR1GiB, 295 * swapR1GiB / 10, 6 * swapR1GiB, 7 * swapR1GiB, ""},
		{"36GiB after swapfile shrink", "darwin", 36 * swapR1GiB, 28 * swapR1GiB, 35 * swapR1GiB / 10, 4 * swapR1GiB, ""},
		{"36GiB moderate swap", "darwin", 36 * swapR1GiB, 30 * swapR1GiB, 9 * swapR1GiB, 10 * swapR1GiB, ""},
		{"16GiB normal swap", "darwin", 16 * swapR1GiB, 13 * swapR1GiB, 24 * swapR1GiB / 10, 3 * swapR1GiB, ""},
		{"16GiB just below 32% RAM", "darwin", 16 * swapR1GiB, 13 * swapR1GiB, 5 * swapR1GiB, 6 * swapR1GiB, ""},
		{"64GiB normal swap", "darwin", 64 * swapR1GiB, 52 * swapR1GiB, 8 * swapR1GiB, 9 * swapR1GiB, ""},
		{"uppercase Darwin", "darwin", 36 * swapR1GiB, 295 * swapR1GiB / 10, 6 * swapR1GiB, 7 * swapR1GiB, ""},
		{"quarter RAM free", "darwin", 16 * swapR1GiB, 12 * swapR1GiB, 6 * swapR1GiB, 6 * swapR1GiB, ""},
		{"no swapfiles", "darwin", 16 * swapR1GiB, 13 * swapR1GiB, 0, 0, ""},
		{"allocated but unused", "darwin", 16 * swapR1GiB, 13 * swapR1GiB, 0, swapR1GiB, ""},
		{"darwin out of range", "darwin", 16 * swapR1GiB, 13 * swapR1GiB, 7 * swapR1GiB, 6 * swapR1GiB, ""},
		{"darwin negative", "darwin", 16 * swapR1GiB, 13 * swapR1GiB, -1, 6 * swapR1GiB, ""},
		{"16GiB swapping hard", "darwin", 16 * swapR1GiB, 13 * swapR1GiB, 58 * swapR1GiB / 10, 6 * swapR1GiB, "assistant-tasks.admission_swap_memory"},
		{"exact 32% RAM boundary", "darwin", 25 * swapR1GiB, 21 * swapR1GiB, 8 * swapR1GiB, 9 * swapR1GiB, "assistant-tasks.admission_swap_memory"},
		{"36GiB heavy despite swapfile headroom", "darwin", 36 * swapR1GiB, 30 * swapR1GiB, 12 * swapR1GiB, 16 * swapR1GiB, "assistant-tasks.admission_swap_memory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			used, total := tc.swapUsed, tc.swapCap
			if total <= 0 || used < 0 || used > total {
				used, total = 0, 0 // the root facts omit invalid readings before calling Swap
			}
			key, _ := Swap(strings.ToLower(tc.osName), tc.total-tc.memUsed, tc.total, used, total, DefaultMaxSwapPercent)
			if key != tc.want {
				t.Fatalf("Swap(%s, total=%d used=%d) key = %q, want %q", tc.osName, tc.total, tc.memUsed, key, tc.want)
			}
		})
	}
}

func TestDirectionCapPureResolution(t *testing.T) {
	cfg := assistantwire.AdmissionSettings{
		DirectionCapByDirection: map[string]int{"dir-1": 2, "Infra": 3},
		DirectionCapByProject:   map[string]int{"persona": 8},
	}
	if got := DirectionCap(cfg, "dir-1", "", "persona"); got != 2 {
		t.Fatalf("id override = %d, want 2", got)
	}
	if got := DirectionCap(cfg, "dir-4", "Infra", ""); got != 3 {
		t.Fatalf("name override = %d, want 3", got)
	}
	if got := DirectionCap(cfg, "dir-2", "", "persona"); got != 8 {
		t.Fatalf("project fallback = %d, want 8", got)
	}
	if got := DirectionCap(cfg, "dir-3", "", "other"); got != 0 {
		t.Fatalf("unset cap = %d, want 0", got)
	}
}

func TestDirectionLineClearTable(t *testing.T) {
	for _, tc := range []struct {
		inFlight, limit int
		want            bool
	}{{0, 0, false}, {1, 0, false}, {0, -1, false}, {7, -1, false}, {0, 1, true}, {7, 8, true}, {1, 1, false}, {8, 8, false}, {9, 8, false}} {
		if got := DirectionLineClear(tc.inFlight, tc.limit); got != tc.want {
			t.Fatalf("DirectionLineClear(%d,%d) = %v, want %v", tc.inFlight, tc.limit, got, tc.want)
		}
	}
}
