package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReleaseFromPolicyKeepsOnlyValuesInRange(t *testing.T) {
	for _, c := range []struct {
		minutes, tokens int
		want            Release
	}{
		{0, 0, Release{}},
		{4, 9999, Release{}},
		{56, 10000001, Release{}},
		{-1, -1, Release{}},
		{5, 10000, Release{After: 5 * time.Minute, CompactAt: 10000}},
		{55, 10000000, Release{After: 55 * time.Minute, CompactAt: 10000000}},
		{45, 0, Release{After: 45 * time.Minute}},
		{0, 200000, Release{CompactAt: 200000}},
	} {
		got := ReleaseFromPolicy(assistantwire.IdleCompaction{ReleaseMinutes: c.minutes, ReleaseTokens: c.tokens})
		if got != c.want {
			t.Fatalf("ReleaseFromPolicy(%d, %d) = %+v, want %+v", c.minutes, c.tokens, got, c.want)
		}
	}
}

func TestReleaseThresholdDecisions(t *testing.T) {
	r := Release{After: 45 * time.Minute, CompactAt: 200000}
	if !r.ReapAfter(46*time.Minute) || r.ReapAfter(44*time.Minute) {
		t.Fatal("ReapAfter must be strictly past the release window")
	}
	if !r.Compactable(200000) || r.Compactable(199999) {
		t.Fatal("Compactable is an at-or-above threshold")
	}
	var zero Release
	if zero.ReapAfter(time.Hour) || zero.Compactable(1) {
		t.Fatal("zero release keeps the caller defaults")
	}
}
