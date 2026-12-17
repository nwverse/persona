package leaderdown

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func blockedInfo() Info {
	return NewInfo(true, "main-chat", i18n.En, "Growth", "", false)
}

func switchedBatch(outcome string, reset time.Time) (convswitch.ConversationSwitchBatch, convswitch.ConversationSwitchItem) {
	item := convswitch.ConversationSwitchItem{
		Machine: "server", ConversationID: "lead-chat", Outcome: outcome,
		Before: models.ConversationExecution{Launcher: "sub"}, Target: models.ConversationExecution{Launcher: "backup"}, Reason: "backup health usage_limit",
	}
	batch := convswitch.ConversationSwitchBatch{
		ID: "b1", Items: []convswitch.ConversationSwitchItem{item},
		Fallback: &convswitch.ConversationSwitchFallback{ResetsAt: reset, FailedTurnAt: reset.Add(-2 * time.Hour)},
	}
	return batch, batch.Items[0]
}

// M3: reset-less gateway failures of one outage share a stable category key across turns; a different category differs.
func TestCategoryKeyStableAcrossTurns(t *testing.T) {
	k1 := CategoryKey("lead-chat", Category(proto.Session{TurnErrorKind: proto.TurnErrorTransient}))
	k2 := CategoryKey("lead-chat", Category(proto.Session{TurnErrorKind: proto.TurnErrorTransient}))
	if k1 != k2 {
		t.Fatalf("same outage must share a key: %q vs %q", k1, k2)
	}
	if k1 == CategoryKey("lead-chat", SkipUsageLimit) {
		t.Fatal("different failure categories must differ")
	}
	// A reset-bearing failure keeps the timestamp key and changes with the reset.
	at := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	if Key("lead-chat", at) == Key("lead-chat", at.Add(time.Hour)) {
		t.Fatal("a new reset must be a new key")
	}
}

// E: repeated reset-less 503 turns carry different row timestamps but StretchKey must return one stable category key,
// so the outage notifies once. A per-turn timestamp key (the category-key-per-turn mutant) would split them into five.
func TestCategoryKeyStableAcrossDifferentTurnTimestamps(t *testing.T) {
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	first := StretchKey("lead-chat", proto.Session{TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: base}, time.Time{})
	for i := 1; i <= 5; i++ {
		row := proto.Session{TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: base.Add(time.Duration(i) * time.Minute)}
		if got := StretchKey("lead-chat", row, time.Time{}); got != first {
			t.Fatalf("turn %d must share the stable stretch key %q, got %q", i, first, got)
		}
	}
	// A known reset still keys on the reset, independent of the row timestamp.
	reset := base.Add(time.Hour)
	if got := StretchKey("lead-chat", proto.Session{UpdatedAt: base}, reset); got != Key("lead-chat", reset) {
		t.Fatalf("reset-bearing stretch must key on reset: %q", got)
	}
}

// M1-D: a queued switch the backup refused is reported.
func TestBlockedRefusedNotifies(t *testing.T) {
	h := &fakeHost{info: blockedInfo()}
	n := New(h)
	reset := time.Now().Add(2 * time.Hour)
	batch, item := switchedBatch(convswitch.Refused, reset)
	row := proto.Session{SessionID: "lead-chat", Launcher: "sub", TurnErrorKind: proto.TurnErrorUsageLimit}
	n.Blocked(context.Background(), "server", "lead-chat", row, *batch.Fallback, batch, item)
	if len(h.events) != 1 {
		t.Fatalf("refused backup must notify once, got %d", len(h.events))
	}
	if h.events[0].Report() != ReportDown || h.events[0].Detail() == "" {
		t.Fatalf("bad refused event: %+v", h.events[0])
	}
}

// M1-N: a completed switch onto the backup, followed by a newer backup failure, is reported as backup_down.
func TestBlockedSwitchedBackupAlsoDownNotifies(t *testing.T) {
	h := &fakeHost{info: blockedInfo()}
	n := New(h)
	oldReset := time.Now().Add(2 * time.Hour)
	newReset := time.Now().Add(3 * time.Hour)
	batch, item := switchedBatch(convswitch.Switched, oldReset)
	row := proto.Session{SessionID: "lead-chat", Launcher: "backup", TurnErrorKind: proto.TurnErrorUsageLimit}
	fb := convswitch.ConversationSwitchFallback{ResetsAt: newReset}
	n.Blocked(context.Background(), "server", "lead-chat", row, fb, batch, item)
	if len(h.events) != 1 {
		t.Fatalf("backup also down must notify, got %d", len(h.events))
	}
	if got := h.events[0].Detail(); !strings.Contains(got, "backup") {
		t.Fatalf("backup-down wording should name the backup: %q", got)
	}
}

// While the switch is still queued/running, or the post-switch row is still the same stretch on the primary, stay silent.
func TestBlockedInFlightAndSameStretchSilent(t *testing.T) {
	for _, outcome := range []string{convswitch.Queued, convswitch.Switching} {
		h := &fakeHost{info: blockedInfo()}
		n := New(h)
		reset := time.Now().Add(2 * time.Hour)
		batch, item := switchedBatch(outcome, reset)
		row := proto.Session{SessionID: "lead-chat", Launcher: "sub", TurnErrorKind: proto.TurnErrorUsageLimit}
		n.Blocked(context.Background(), "server", "lead-chat", row, *batch.Fallback, batch, item)
		if len(h.events) != 0 {
			t.Fatalf("%s must stay silent, got %+v", outcome, h.events)
		}
	}
	// Switched but the row still reports the original launcher and the same reset: the switch is handling that stretch.
	h := &fakeHost{info: blockedInfo()}
	n := New(h)
	reset := time.Now().Add(2 * time.Hour)
	batch, item := switchedBatch(convswitch.Switched, reset)
	row := proto.Session{SessionID: "lead-chat", Launcher: "sub", TurnErrorKind: proto.TurnErrorUsageLimit}
	n.Blocked(context.Background(), "server", "lead-chat", row, *batch.Fallback, batch, item)
	if len(h.events) != 0 {
		t.Fatalf("same stretch after switch must stay silent, got %+v", h.events)
	}
}

// Q1: once the row names the backup, a repeated settle of the SAME failed turn (unchanged reset/failedAt) must not
// report backup_down; only a strictly newer anchor is a new backup failure generation.
func TestBlockedBackupSameStretchRepeatSilent(t *testing.T) {
	h := &fakeHost{info: blockedInfo()}
	n := New(h)
	reset := time.Now().Add(2 * time.Hour)
	batch, item := switchedBatch(convswitch.Switched, reset)
	row := proto.Session{SessionID: "lead-chat", Launcher: "backup", TurnErrorKind: proto.TurnErrorUsageLimit}
	// current fb carries the identical reset the stored batch already handled.
	n.Blocked(context.Background(), "server", "lead-chat", row, *batch.Fallback, batch, item)
	if len(h.events) != 0 {
		t.Fatalf("same failed turn re-settled on the backup must not re-report backup_down: %+v", h.events)
	}
	// A gateway-style repeat with an unchanged failed-turn anchor is likewise not a new generation.
	failedAt := time.Now().Add(-time.Minute)
	gwBatch := convswitch.ConversationSwitchBatch{Items: []convswitch.ConversationSwitchItem{item}}
	gwBatch.Fallback = &convswitch.ConversationSwitchFallback{FailedTurnAt: failedAt}
	gwRow := proto.Session{SessionID: "lead-chat", Launcher: "backup", UpdatedAt: failedAt}
	n.Blocked(context.Background(), "server", "lead-chat", gwRow, *gwBatch.Fallback, gwBatch, item)
	if len(h.events) != 0 {
		t.Fatalf("same gateway turn re-settled on the backup must stay silent: %+v", h.events)
	}
}

// Q1R3: after a completed switch, the backup's OWN new failure must notify even when its quota reset is earlier
// than or exactly equal to the primary's. Reset windows are per-launcher and are not a cross-launcher generation;
// the failure-turn anchor / batch creation separates a new backup turn from a repeated old turn.
func TestBackupAlsoDownOwnTurnAcrossResetWindows(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	batchCreated := base.Add(time.Minute)
	newTurn := base.Add(10 * time.Minute)
	item := convswitch.ConversationSwitchItem{
		Before: models.ConversationExecution{Launcher: "sub"}, Target: models.ConversationExecution{Launcher: "backup"},
	}
	primaryReset := base.Add(6 * time.Hour)
	cases := []struct {
		name    string
		row     proto.Session
		current convswitch.ConversationSwitchFallback
		batch   convswitch.ConversationSwitchBatch
		want    bool
	}{
		{
			name:    "earlier backup reset on a new turn notifies",
			row:     proto.Session{Launcher: "backup", UpdatedAt: newTurn},
			current: convswitch.ConversationSwitchFallback{ResetsAt: base.Add(time.Hour)},
			batch: convswitch.ConversationSwitchBatch{CreatedAt: batchCreated, Items: []convswitch.ConversationSwitchItem{item},
				Fallback: &convswitch.ConversationSwitchFallback{ResetsAt: primaryReset}},
			want: true,
		},
		{
			name:    "equal reset on a new backup turn notifies",
			row:     proto.Session{Launcher: "backup", UpdatedAt: newTurn},
			current: convswitch.ConversationSwitchFallback{ResetsAt: primaryReset},
			batch: convswitch.ConversationSwitchBatch{CreatedAt: batchCreated, Items: []convswitch.ConversationSwitchItem{item},
				Fallback: &convswitch.ConversationSwitchFallback{ResetsAt: primaryReset}},
			want: true,
		},
		{
			name:    "same failure turn repeated settlement stays silent",
			row:     proto.Session{Launcher: "backup", UpdatedAt: base.Add(2 * time.Minute)},
			current: convswitch.ConversationSwitchFallback{FailedTurnAt: base.Add(2 * time.Minute)},
			batch: convswitch.ConversationSwitchBatch{CreatedAt: batchCreated, Items: []convswitch.ConversationSwitchItem{item},
				Fallback: &convswitch.ConversationSwitchFallback{ResetsAt: primaryReset, FailedTurnAt: base.Add(2 * time.Minute)}},
			want: false,
		},
		{
			name:    "later reset control notifies without a turn anchor",
			row:     proto.Session{Launcher: "backup"},
			current: convswitch.ConversationSwitchFallback{ResetsAt: base.Add(3 * time.Hour)},
			batch: convswitch.ConversationSwitchBatch{CreatedAt: batchCreated, Items: []convswitch.ConversationSwitchItem{item},
				Fallback: &convswitch.ConversationSwitchFallback{ResetsAt: base.Add(2 * time.Hour)}},
			want: true,
		},
		{
			name:    "stale primary turn at or before batch creation stays silent",
			row:     proto.Session{Launcher: "backup", UpdatedAt: base},
			current: convswitch.ConversationSwitchFallback{ResetsAt: base.Add(time.Hour)},
			batch: convswitch.ConversationSwitchBatch{CreatedAt: batchCreated, Items: []convswitch.ConversationSwitchItem{item},
				Fallback: &convswitch.ConversationSwitchFallback{ResetsAt: primaryReset}},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := backupAlsoDown(tc.row, tc.current, tc.batch, item); got != tc.want {
				t.Fatalf("backupAlsoDown=%v want %v", got, tc.want)
			}
		})
	}
}

// Q1R3 end to end at the component boundary: an earlier/equal backup reset on a new turn still emits backup_down.
func TestBlockedBackupOwnNewTurnEmitsRegardlessOfResetOrder(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	for _, reset := range []time.Time{base.Add(time.Hour), base.Add(6 * time.Hour)} {
		h := &fakeHost{info: blockedInfo()}
		n := New(h)
		item := convswitch.ConversationSwitchItem{
			Outcome: convswitch.Switched,
			Before:  models.ConversationExecution{Launcher: "sub"}, Target: models.ConversationExecution{Launcher: "backup"},
		}
		batch := convswitch.ConversationSwitchBatch{
			ID: "b1", CreatedAt: base.Add(time.Minute), Items: []convswitch.ConversationSwitchItem{item},
			Fallback: &convswitch.ConversationSwitchFallback{ResetsAt: base.Add(6 * time.Hour)},
		}
		row := proto.Session{SessionID: "lead-chat", Launcher: "backup", UpdatedAt: base.Add(10 * time.Minute), TurnErrorKind: proto.TurnErrorUsageLimit}
		fb := convswitch.ConversationSwitchFallback{ResetsAt: reset}
		n.Blocked(context.Background(), "server", "lead-chat", row, fb, batch, item)
		if len(h.events) != 1 || h.events[0].Report() != ReportDown || !strings.Contains(h.events[0].Detail(), "backup") {
			t.Fatalf("reset %v: want one backup_down event naming the backup, got %+v", reset, h.events)
		}
	}
}

// M5-O: a private entry carries no machine/session location at all.
func TestPrivateEntryHasNoLocation(t *testing.T) {
	ev := NewEvent(ReportDown, "main-chat", "space-lead", "secret-space", "server", "space-lead", "x", "k", "detail", time.Now())
	info := NewInfo(true, "main-chat", i18n.En, "Secret direction", "secret-space", true)
	e := Entry(ev, info, "Private space")
	if e.Machine != "" || e.Session != "" {
		t.Fatalf("private entry must clear machine/session, got %q/%q", e.Machine, e.Session)
	}
}
