// Package worktest opens the task/work owner state to root integration tests. It is the only test-only surface for
// the white-box lifecycle mutations task/work deliberately does not export; production code never imports it.
//
//persona:layer testkit
package worktest

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	taskwork "github.com/nwverse/persona/server/internal/assistant/task/work"
	"github.com/nwverse/persona/server/internal/assistant/task/work/internal/door"
)

// SettingStore is the settings surface the sends-out row is aged through. It matches the owner's unexported store
// interface, so the root test passes its concrete Store without any untyped handle.
type SettingStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// ClearStretch removes the live work start and receipt reservation (a lost start hook).
func ClearStretch(s *taskwork.State, id string) {
	s.Look(door.Key{}).ClearStretch(id)
}

// ResetOutcomes clears retained outcome keys (a manager restart's in-memory loss).
func ResetOutcomes(s *taskwork.State) {
	s.Look(door.Key{}).ResetOutcomes()
}

// MarkAwaitingAnswer records that a stopped status still ends in a tool.
func MarkAwaitingAnswer(s *taskwork.State, machine, session string) {
	s.Look(door.Key{}).MarkAwaitingAnswer(machine, session)
}

// AgeSends shifts the owner's in-memory send notes and, when st is non-nil, the persisted sends-out JSON back by by,
// so a restart fixture sees older sends without changing the stored shape.
func AgeSends(t *testing.T, s *taskwork.State, by time.Duration, st SettingStore) {
	t.Helper()
	if err := s.Look(door.Key{}).AgeSends(by, st); err != nil {
		t.Fatal(err)
	}
}

// AssertTimerGroup holds the root recheck timer group to wantCount pending timers whose earliest fire time is
// wantAt within tolerance. Root tests observe the armed group through its exported Lookup instead of reading the
// owner's private claim map; the work owner itself stays unobservable from the root package.
func AssertTimerGroup(t *testing.T, timers *taskapp.TimerGroup, wantCount int, wantAt time.Time, tolerance time.Duration) {
	t.Helper()
	count, earliest, ok := timers.Lookup()
	if !ok || count != wantCount {
		t.Fatalf("timer group has %d pending timers (present=%v), want %d", count, ok, wantCount)
	}
	if d := earliest.Sub(wantAt); d < -tolerance || d > tolerance {
		t.Fatalf("earliest timer fires at %v, want %v within %s", earliest, wantAt, tolerance)
	}
}
