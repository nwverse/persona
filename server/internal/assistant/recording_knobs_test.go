package assistant

import (
	"maps"
	"testing"
	"time"
)

// The recording module's knobs in the core's tests (Options.RecordingTimings, through its Host): its times by name
// (its timings.go), its clock and the feeder's timer. Each lasts one test.

// needsRecordingModule skips legacy in-process recording module tests now that Wave C7 retired server/internal/modules/recording.
func needsRecordingModule(t testing.TB) {
	t.Helper()
	t.Skip("legacy in-process recording module retired in Wave C7 (#36339); recording runs in extensions/recording")
}

// recTimings sets s's recording times by name, over those set before; the lists likewise.
func recTimings(t testing.TB, s *Service, one map[string]time.Duration, lists map[string][]time.Duration) {
	t.Helper()
	s.recOpts.MergeTimings(one, lists)
}

// recClock gives s's recording module the clock now (nil: the real one).
func recClock(s *Service, now func() time.Time) {
	s.recOpts.SetNow(now)
}

// recAfter gives s's attending feeder the timer after (nil: the real one).
func recAfter(s *Service, after func(time.Duration, func()) func() bool) {
	s.recOpts.SetAfter(after)
}

// recWait ends the module's hub runs and waits for its background work.
func recWait(t testing.TB, _ *Service) {
	t.Helper()
}

// recTimes are the recording module's times a test sets before its service is made.
type recTimes struct {
	one   map[string]time.Duration
	lists map[string][]time.Duration
}

// shortRec are the times set for the test running before its service is made (nil: none); the meeting fixture hands
// them to its service (applyShortRec).
var shortRec *recTimes

// pendingRec adds one and lists to the times the next meeting fixture's service gets, for one test.
func pendingRec(t testing.TB, one map[string]time.Duration, lists map[string][]time.Duration) {
	t.Helper()
	if shortRec == nil {
		shortRec = &recTimes{one: map[string]time.Duration{}, lists: map[string][]time.Duration{}}
		t.Cleanup(func() { shortRec = nil })
	}
	maps.Copy(shortRec.one, one)
	maps.Copy(shortRec.lists, lists)
}

// applyShortRec hands s the times set before it was made, if any.
func applyShortRec(t testing.TB, s *Service) {
	if shortRec != nil {
		recTimings(t, s, shortRec.one, shortRec.lists)
	}
}

// recTiming is the time name s's recording module runs with as the test set it (0: not set).
func recTiming(s *Service, name string) time.Duration {
	return s.recOpts.Timing(name)
}
