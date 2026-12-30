package turnresume

import (
	"crypto/sha256"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSweepOverlappingWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _ := unreadInput(time.Now())
		snapshot := h.row()
		start := time.Now()
		h.sweepTwice(t, time.Now())
		// An unreadable scan started before the missing-input write.
		if err := h.fs.StartTurnHistoryWait(t.Context(), snapshot); err != nil {
			t.Fatal(err)
		}
		for _, elapsed := range []time.Duration{15, 164, 1, 60} {
			time.Sleep(elapsed * time.Second)
			h.sweepTwice(t, time.Now())
			t.Logf("age=%v state=%s notices=%d", time.Since(start), h.row().State, len(h.fh.restartNotices))
			if time.Since(start) < 3*time.Minute {
				h.expect(t, db.TurnPending, 0, 0)
			} else {
				h.expect(t, db.TurnNeedsManual, 0, 1)
			}
		}
	})
}

func TestSweepLimitedClippedOwner(t *testing.T) {
	for _, mode := range []string{"stable", "missing", "wrong item", "rewrite", "legacy rewrite", "changed source", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Now()
			h := longTurn(now, 2*time.Minute, time.Minute)
			full := h.fh.items[0]
			full.ClientMsgID, full.Text = "", strings.Repeat("check logs ", 900)+"now"
			hash := sha256.Sum256([]byte(full.Text))
			h.fs.rows[rapidOwnerID].OwnerTextHash = hash[:]
			clip := full
			clip.Text, clip.FullSize = full.Text[:4096], len(full.Text)
			h.fh.items[0] = clip
			if mode == "duplicate" {
				other := full
				other.ID, other.Seq = "repeat", 9
				h.fh.items = append([]proto.Item{other}, h.fh.items...)
			}
			if mode == "changed source" {
				full.SourceFingerprint = "different"
			}
			if mode == "wrong item" {
				full.ID = "replacement"
			}
			if mode != "missing" {
				h.fh.fullItems = map[string]proto.Item{clip.ID: full}
			}
			p := &historyPageHost{rapidFenceHost: h.host}
			version := 0
			p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
				if before == 0 && (mode == "rewrite" || mode == "legacy rewrite") {
					version++
				}
				span := transcript.Span{History: strconv.Itoa(version)}
				if mode == "legacy rewrite" {
					span.History = ""
					if before == 0 && version%2 == 0 {
						answer := proto.Item{ID: "final", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "Finished."}
						return append(h.fh.items, answer), true, span
					}
				}
				if before == 0 {
					return h.fh.items, true, span
				}
				return []proto.Item{{ID: strconv.Itoa(before), Seq: before - 1, Role: "assistant", Kind: proto.KindText, Text: "Earlier"}}, true, span
			}
			for range 2 {
				New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), now)
			}
			t.Logf("reads=%v state=%s sends=%d", p.reads, h.row().State, h.sends())
			if mode == "stable" {
				h.expect(t, db.TurnResuming, 1, 0)
			} else {
				h.expect(t, db.TurnPending, 0, 0)
			}
		})
	}
}
