//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

// seedWatchPark creates an open supervised task parked on a command watch with one successful
// observation, and returns its id and park time.
func seedWatchPark(t *testing.T, s *Service, obsAt time.Time, hash string, w parkWatch) (string, time.Time) {
	t.Helper()
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "CI replay watch", "wait for replay", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, todo.ID, "conv1", []string{"replays submitted"}, 0); err != nil {
		t.Fatal(err)
	}
	assignSupervisor(t, s, todo.ID, "conv_lead")
	parkAt := obsAt.Add(-5 * time.Hour)
	obs := parkWatchObservation{
		CheckedAt:    obsAt,
		LastChangeAt: obsAt,
		Result:       proto.RoutineCheckResult{ExitCode: 0, OutputHash: hash, Summary: "status: running"},
	}
	if w.Trigger == "" {
		w.Trigger = "changed"
	}
	if w.Machine == "" {
		w.Machine = "box"
	}
	if w.Command == "" {
		w.Command = "ci-job status"
	}
	_, _, err = s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{
			At: parkAt, Verdict: reviewParked, Reason: "Wait for CI replays",
			Until: obsAt.Add(12 * time.Hour), WaitingOn: parkExternalEvent,
			Evidence:         &ParkEvidence{Kind: "watch", Target: "ci-replay", Wake: "done", NextActor: nextActorExternal, Watch: &w},
			WatchObservation: &obs,
		})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	return todo.ID, parkAt
}

func watchStallSignals(list []superviseSignal) []superviseSignal {
	var out []superviseSignal
	for _, g := range list {
		if g.Kind == sigStuck || g.Kind == sigStuckEscalated {
			out = append(out, g)
		}
	}
	return out
}

// A watch past its max_wait wakes the supervisor once; no action for the configured window
// escalates to the main conversation once, and a further pass does not repeat either.
func TestWatchStallMaxWaitWakesSupervisorThenEscalates(t *testing.T) {
	s, _ := newQuietService(t)
	stopSupervisionTimers(s)
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.WatchStallEscalateMinutes = intPtr(1)
	})
	now := time.Now().UTC()
	id, parkAt := seedWatchPark(t, s, now.Add(-5*time.Hour), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", parkWatch{MaxWaitS: 4 * 3600})
	ctx := context.Background()

	got := s.stuckWatch(ctx, parkAt.Add(4*time.Hour+time.Minute), nil)
	var wake *superviseSignal
	for i := range got {
		if got[i].Todo == id && got[i].Kind == sigStuck {
			wake = &got[i]
		}
	}
	if wake == nil {
		t.Fatalf("max-wait wake missing: %+v", got)
	}
	if wake.Detail == "" || !strings.Contains(wake.Detail, "maximum wait") {
		t.Fatalf("detail lacks bound explanation: %q", wake.Detail)
	}
	if to := s.digestTo(ctx, s.settings(ctx), *wake); to != "conv_lead" {
		t.Fatalf("wake routed to %q, want conv_lead", to)
	}
	if !s.stuckSignalHolds(ctx, *wake) {
		t.Fatal("the live watch stall must still hold for digest delivery")
	}
	if _, ok := s.digestEntry(ctx, *wake, ""); !ok {
		t.Fatal("the watch stall wake must render a digest entry")
	}
	wakeAt := parkAt.Add(4*time.Hour + time.Minute)
	// Before the escalation window: nothing.
	if up := s.stuckWatch(ctx, wakeAt.Add(30*time.Second), nil); len(watchStallSignals(up)) != 0 {
		t.Fatalf("escalated too early: %+v", up)
	}
	// Past the one-minute window: one escalation to main.
	up := s.stuckWatch(ctx, wakeAt.Add(2*time.Minute), nil)
	var esc *superviseSignal
	for i := range up {
		if up[i].Todo == id && up[i].Kind == sigStuckEscalated {
			esc = &up[i]
		}
	}
	if esc == nil {
		t.Fatalf("escalation missing: %+v", up)
	}
	if esc.To != "conv1" || esc.Recipient != "conv_lead" {
		t.Fatalf("escalation routing = %+v", esc)
	}
	// The same frozen stretch must not wake or escalate again on the next pass.
	if again := s.stuckWatch(ctx, wakeAt.Add(3*time.Minute), nil); len(watchStallSignals(again)) != 0 {
		t.Fatalf("repeat signals for the same stretch: %+v", again)
	}
}

// An unchanged reading past stall_after wakes before max_wait and names the frozen hash.
func TestWatchStallUnchangedReadingWakesBeforeMaxWait(t *testing.T) {
	s, _ := newQuietService(t)
	stopSupervisionTimers(s)
	now := time.Now().UTC()
	changeAt := now.Add(-2 * time.Hour)
	id, _ := seedWatchPark(t, s, changeAt, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", parkWatch{
		MaxWaitS:    24 * 3600, // far in the future
		StallAfterS: 3600,      // 1h
	})
	got := s.stuckWatch(t.Context(), now, nil)
	var wake *superviseSignal
	for i := range got {
		if got[i].Todo == id && got[i].Kind == sigStuck {
			wake = &got[i]
		}
	}
	if wake == nil {
		t.Fatalf("unchanged wake missing: %+v", got)
	}
	if wake.Key[:len("watch_stall@")] != "watch_stall@" {
		t.Fatalf("key = %q, want watch_stall key", wake.Key)
	}
	if !strings.Contains(wake.Detail, "unchanged") || !strings.Contains(wake.Detail, "running") {
		t.Fatalf("detail lacks unchanged reading explanation: %q", wake.Detail)
	}
}

// The master switch off keeps the old behavior: no signal and no ledger incident even far past bounds.
func TestWatchStallDisabledBySettingRaisesNothing(t *testing.T) {
	s, _ := newQuietService(t)
	stopSupervisionTimers(s)
	off := false
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.WatchStallGuard = &off })
	now := time.Now().UTC()
	id, parkAt := seedWatchPark(t, s, now.Add(-10*time.Hour), "cccccccccccccccccccccccccccccccc", parkWatch{
		MaxWaitS: 3600, StallAfterS: 600,
	})
	if got := s.stuckWatch(t.Context(), parkAt.Add(12*time.Hour), nil); len(watchStallSignals(got)) != 0 {
		t.Fatalf("guard off still signaled: %+v", got)
	}
	s.readStuckLedger(t.Context(), func(doc *stuckLedger) {
		if _, ok := doc.Incidents[id]; ok {
			t.Fatalf("ledger incident written while guard off: %+v", doc.Incidents[id])
		}
	})
}

// A supervisor that acts on the wake within the window is not escalated.
func TestWatchStallHandledBySupervisorDoesNotEscalate(t *testing.T) {
	s, _ := newQuietService(t)
	stopSupervisionTimers(s)
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.WatchStallEscalateMinutes = intPtr(1) })
	now := time.Now().UTC()
	id, parkAt := seedWatchPark(t, s, now.Add(-5*time.Hour), "dddddddddddddddddddddddddddddddd", parkWatch{MaxWaitS: 4 * 3600})
	ctx := t.Context()
	if got := s.stuckWatch(ctx, parkAt.Add(4*time.Hour+time.Minute), nil); len(watchStallSignals(got)) != 1 {
		t.Fatalf("initial wake = %+v", got)
	}
	acted := parkAt.Add(4*time.Hour + 10*time.Minute)
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		v.FollowedUpAt = &acted
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if up := s.stuckWatch(ctx, parkAt.Add(6*time.Hour), nil); len(watchStallSignals(up)) != 0 {
		t.Fatalf("handled stall escalated: %+v", up)
	}
}

// A reading that moves after the first stall starts a new stretch and can alert again under a new key.
func TestWatchStallChangedReadingStartsNewStretch(t *testing.T) {
	s, _ := newQuietService(t)
	stopSupervisionTimers(s)
	now := time.Now().UTC()
	first := now.Add(-3 * time.Hour)
	id, _ := seedWatchPark(t, s, first, "11111111111111111111111111111111", parkWatch{MaxWaitS: 24 * 3600, StallAfterS: 3600})
	ctx := t.Context()
	got := s.stuckWatch(ctx, now, nil)
	if len(watchStallSignals(got)) != 1 {
		t.Fatalf("first stall = %+v", got)
	}
	// The hash changes and the observation clock moves: the old key is gone and no new stall yet.
	moved := now.Add(-time.Minute)
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		p := v.parking()
		if p == nil || p.WatchObservation == nil {
			return false
		}
		p.WatchObservation.Result.OutputHash = "22222222222222222222222222222222"
		p.WatchObservation.LastChangeAt = moved
		p.WatchObservation.CheckedAt = moved
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if got := s.stuckWatch(ctx, now.Add(time.Minute), nil); len(watchStallSignals(got)) != 0 {
		t.Fatalf("fresh reading stalled immediately: %+v", got)
	}
}

// When a watch omits per-watch bounds, the configured settings defaults drive detection: a custom
// 30-minute max wait fires at 31 minutes, while the built-in 4h default would not.
func TestWatchStallSettingDefaultsDriveDetection(t *testing.T) {
	s, _ := newQuietService(t)
	stopSupervisionTimers(s)
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.WatchMaxWaitMinutes = intPtr(30)
		v.WatchStallAfterMinutes = intPtr(0) // isolate the max-wait rule
	})
	now := time.Now().UTC()
	id, parkAt := seedWatchPark(t, s, now.Add(-2*time.Hour), "33333333333333333333333333333333", parkWatch{})
	ctx := t.Context()
	// Before the configured 30m bound: no case.
	if got := s.stuckWatch(ctx, parkAt.Add(29*time.Minute), nil); len(watchStallSignals(got)) != 0 {
		t.Fatalf("setting default fired early: %+v", got)
	}
	// Past it: the setting value is the effective bound.
	got := s.stuckWatch(ctx, parkAt.Add(31*time.Minute), nil)
	var wake *superviseSignal
	for i := range got {
		if got[i].Todo == id && got[i].Kind == sigStuck {
			wake = &got[i]
		}
	}
	if wake == nil {
		t.Fatalf("setting-driven max-wait wake missing: %+v", got)
	}
	if wake.Key[:len(supervisequeue.StuckWatchMaxWait)] != supervisequeue.StuckWatchMaxWait {
		t.Fatalf("key = %q, want %s", wake.Key, supervisequeue.StuckWatchMaxWait)
	}
}

// A per-watch value wins over the configured default: settings say 30 minutes but the watch asks for
// 2 hours, so at 31 minutes nothing fires; at 2h01m the watch's own bound fires.
func TestWatchStallPerWatchOverridesSettingDefault(t *testing.T) {
	s, _ := newQuietService(t)
	stopSupervisionTimers(s)
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.WatchMaxWaitMinutes = intPtr(30)
		v.WatchStallAfterMinutes = intPtr(0)
	})
	now := time.Now().UTC()
	id, parkAt := seedWatchPark(t, s, now.Add(-3*time.Hour), "44444444444444444444444444444444",
		parkWatch{MaxWaitS: 2 * 3600})
	ctx := t.Context()
	if got := s.stuckWatch(ctx, parkAt.Add(31*time.Minute), nil); len(watchStallSignals(got)) != 0 {
		t.Fatalf("per-watch bound did not override the 30m setting: %+v", got)
	}
	got := s.stuckWatch(ctx, parkAt.Add(2*time.Hour+time.Minute), nil)
	var wake *superviseSignal
	for i := range got {
		if got[i].Todo == id && got[i].Kind == sigStuck {
			wake = &got[i]
		}
	}
	if wake == nil {
		t.Fatalf("per-watch max-wait wake missing: %+v", got)
	}
}
