package turnresume

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSweepPrefersExactOwnerOverEarlierIdenticalText(t *testing.T) {
	now := time.Now()
	for _, oldText := range []string{"different", "check logs"} {
		h := longTurn(now, 2*time.Minute, time.Minute)
		h.fh.items = append([]proto.Item{
			{ID: "old", Seq: 1, Role: "user", Kind: proto.KindText, Text: oldText, TS: now.Add(-10 * time.Minute)},
			{ID: "reply", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Old result", TS: now.Add(-9 * time.Minute)},
			{ID: "other", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Other request", ClientMsgID: "other", TS: now.Add(-8 * time.Minute)},
			{ID: "reply2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Other result", TS: now.Add(-7 * time.Minute)},
		}, h.fh.items...)
		h.sweepTwice(t, now)
		t.Logf("old text=%q", oldText)
		h.expect(t, db.TurnResuming, 1, 0)
	}
}

// The only readable input predates this admission. A matching string alone
// must not turn that earlier request into the new request's checkpoint.
func TestSweepWaitsInsteadOfResumingOldIdenticalText(t *testing.T) {
	now := time.Now()
	for _, oldText := range []string{"different", "check logs"} {
		h := longTurn(now, 2*time.Minute, time.Minute)
		h.fh.items[0].ClientMsgID = ""
		h.fh.items[0].Text = oldText
		for i := range h.fh.items {
			h.fh.items[i].TS = now.Add(-20*time.Minute + time.Duration(i)*time.Second)
		}
		h.sweepTwice(t, now)
		t.Logf("old text=%q checkpoint=%d", oldText, h.row().CheckpointSeq)
		h.expect(t, db.TurnPending, 0, 0)
	}
}

func TestSweepOwnerTextAdmission(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name                       string
		offset                     time.Duration
		queued, missing, duplicate bool
		want                       string
	}{
		{name: "slow clock", offset: -4 * time.Second, want: db.TurnResuming},
		{name: "outside clock tolerance", offset: -6 * time.Second, want: db.TurnPending},
		{name: "long queue", offset: 2 * time.Hour, queued: true, want: db.TurnResuming},
		{name: "unknown timestamp", missing: true, want: db.TurnResuming},
		{name: "ambiguous repetition", duplicate: true, want: db.TurnPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := longTurn(now, 2*time.Hour+time.Minute, 30*time.Second)
			input := &h.fh.items[0]
			input.ClientMsgID = ""
			input.TS = h.row().CreatedAt.Add(tc.offset)
			input.Queued = tc.queued
			if tc.missing {
				input.TS = time.Time{}
			}
			if tc.duplicate {
				earlier := *input
				earlier.ID, earlier.Seq = "another", 9
				earlier.TS = input.TS.Add(-time.Second)
				h.fh.items = append([]proto.Item{earlier}, h.fh.items...)
			}
			h.sweepTwice(t, now)
			if tc.want == db.TurnPending {
				h.expect(t, tc.want, 0, 0)
				if h.row().Reason != inputMissing {
					t.Fatalf("not waiting for the original input: %q", h.row().Reason)
				}
			} else {
				h.expect(t, tc.want, 1, 0)
			}
		})
	}
}

func TestSweepClaimedOwnerKeepsExactIdentity(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Minute, time.Minute)
	h.sweep(t, now)
	h.expect(t, db.TurnResuming, 1, 0)
	deliveredContinuation(h)
	old := h.fh.items[0]
	old.ID, old.Seq, old.ClientMsgID, old.Withdrawn = "withdrawn", 1, "", true
	h.fh.items = append([]proto.Item{old}, h.fh.items...)
	h.fh.items = append(h.fh.items, proto.Item{ID: "final", Seq: 14, Kind: proto.KindText, Role: "assistant", Text: "Finished."})
	h.sweepTwice(t, time.Now())
	h.expect(t, db.TurnDone, 1, 0)
}

func TestSweepOldTextYieldsToLateUntaggedOwner(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Hour, time.Minute)
	h.fh.items[0].ClientMsgID = ""
	h.fh.items[0].TS = now.Add(-2 * time.Minute)
	old := h.fh.items[0]
	old.ID, old.Seq, old.TS, old.Withdrawn = "old", 1, now.Add(-3*time.Hour), true
	delivered := h.fh.items
	h.fh.items = []proto.Item{old}
	h.sweep(t, now)
	h.expect(t, db.TurnPending, 0, 0)
	h.fh.items = append(h.fh.items, delivered...)
	h.sweep(t, now)
	h.expect(t, db.TurnResuming, 1, 0)
}

func TestSweepOldTextDoesNotPreventMissingInputNotice(t *testing.T) {
	now := time.Now()
	h, _ := unreadInput(now)
	h.fh.items[0].Text = "check logs"
	h.sweepTwice(t, now)
	h.expect(t, db.TurnPending, 0, 0)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, now)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

func TestSweepUndatedOwnerWithAnotherTextMatch(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		earlier time.Time
		want    string
	}{
		{"earlier input predates admission", now.Add(-time.Hour), db.TurnResuming},
		{"both inputs undated", time.Time{}, db.TurnPending},
		{"both inputs plausible", now.Add(-time.Minute), db.TurnPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := longTurn(now, 2*time.Minute, 30*time.Second)
			h.fh.items[0].ClientMsgID = ""
			h.fh.items[0].TS = time.Time{}
			earlier := h.fh.items[0]
			earlier.ID, earlier.Seq, earlier.TS = "earlier", 9, tc.earlier
			// Choosing this earlier entry would cancel the current request.
			earlier.Withdrawn = true
			h.fh.items = append([]proto.Item{earlier}, h.fh.items...)
			h.sweepTwice(t, now)
			if tc.want == db.TurnPending {
				h.expect(t, db.TurnPending, 0, 0)
				if h.row().Reason != inputMissing {
					t.Fatalf("expected to wait for input, got %q", h.row().Reason)
				}
				return
			}
			h.expect(t, db.TurnResuming, 1, 0)
		})
	}
}
