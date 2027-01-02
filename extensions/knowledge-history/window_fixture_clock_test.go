package main

import (
	"context"
	"time"
)

// These fixtures assert exact anchor-window queries. Keep the clock and the
// retained search horizon in the same year as every message, so unrelated empty
// years do not request a start probe or backward fallback. The partial-year and
// cutoff suites exercise those paths separately with their own strict assertions.
func pinWindowFixture(ht *historyTest, now time.Time) {
	ht.clock.t = now
	ht.selection(func(s *testSelection) {
		s.History[testSource] = testHistorySelection{BackDays: intPtr(30)}
	})
	ht.d.assets = func(context.Context) (Assets, error) {
		return fixedCutoffAssets{Assets: ht.e, base: now}, nil
	}
}
