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

// M5-O: a private entry carries no machine/session location at all.
func TestPrivateEntryHasNoLocation(t *testing.T) {
	ev := NewEvent(ReportDown, "main-chat", "space-lead", "secret-space", "server", "space-lead", "x", "k", "detail", time.Now())
	info := NewInfo(true, "main-chat", i18n.En, "Secret direction", "secret-space", true)
	e := Entry(ev, info, "Private space")
	if e.Machine != "" || e.Session != "" {
		t.Fatalf("private entry must clear machine/session, got %q/%q", e.Machine, e.Session)
	}
}
