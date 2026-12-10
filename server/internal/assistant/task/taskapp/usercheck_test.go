package taskapp

import (
	"testing"
	"time"
)

func TestRestartWorkTime(t *testing.T) {
	base := time.Date(2026, 12, 10, 10, 52, 57, 342284401, time.UTC)
	now := base.Add(2 * time.Minute)

	t.Run("now after anchors is kept", func(t *testing.T) {
		got := RestartWorkTime(now, base, base.Add(time.Second))
		if !got.Equal(now.Truncate(time.Microsecond)) {
			t.Fatalf("got %v, want %v", got, now.Truncate(time.Microsecond))
		}
	})

	t.Run("anchors in the future push one microsecond past", func(t *testing.T) {
		// The review/ask can share the commit's microsecond or land later than the
		// wall clock captured before the write; the restart must stay strictly after.
		anchor := now
		got := RestartWorkTime(now, anchor)
		want := anchor.Truncate(time.Microsecond).Add(time.Microsecond)
		if !got.Equal(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if !got.After(anchor.Truncate(time.Microsecond)) {
			t.Fatal("restart time must be strictly after the anchor")
		}
	})

	t.Run("zero anchors ignored", func(t *testing.T) {
		got := RestartWorkTime(now, time.Time{}, time.Time{})
		if !got.Equal(now.Truncate(time.Microsecond)) {
			t.Fatalf("got %v, want truncated now", got)
		}
	})
}
