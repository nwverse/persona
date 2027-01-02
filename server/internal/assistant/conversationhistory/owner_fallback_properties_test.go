package conversationhistory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// propClaimStore is an in-memory OwnerReceiptClaimStore for the property test.
type propClaimStore struct {
	rows map[[2]string][]db.AssistantShareReceipt
}

var _ OwnerReceiptClaimStore = (*propClaimStore)(nil)

func (s *propClaimStore) ClaimOwnerReceiptItemID(_ context.Context, m, sid, cid, itemID string) (bool, error) {
	for _, rows := range s.rows {
		for i := range rows {
			r := &rows[i]
			if r.MachineID != m || r.SessionID != sid || r.ClientMsgID != cid {
				continue
			}
			if r.ItemID != "" {
				return false, nil
			}
			r.ItemID = itemID
			return true, nil
		}
	}
	return false, nil
}

func (s *propClaimStore) MirrorReceiptItemID(_ context.Context, rootM, rootS, cid, itemID, segID, physM, physS string) error {
	for _, rows := range s.rows {
		for i := range rows {
			r := &rows[i]
			if r.MachineID != rootM || r.SessionID != rootS || r.ClientMsgID != cid || r.ItemID != "" {
				continue
			}
			r.ItemID = assistantshare.SegmentClaimSentinel(segID, itemID)
			s.rows[[2]string{physM, physS}] = append(s.rows[[2]string{physM, physS}], db.AssistantShareReceipt{
				MachineID: physM, SessionID: physS, ClientMsgID: cid, ItemID: itemID,
				OwnerTypedText: r.OwnerTypedText, ContentDigest: r.ContentDigest, CreatedAt: r.CreatedAt,
			})
			return nil
		}
	}
	return nil
}

func (s *propClaimStore) ClaimSegmentReceiptItemID(_ context.Context, rootM, rootS, cid, itemID, segID, physM, physS string) (bool, error) {
	for _, r := range s.rows[[2]string{physM, physS}] {
		if r.ClientMsgID == cid {
			return false, nil
		}
	}
	for _, rows := range s.rows {
		for i := range rows {
			r := &rows[i]
			if r.MachineID != rootM || r.SessionID != rootS || r.ClientMsgID != cid {
				continue
			}
			if r.ItemID != "" {
				return false, nil
			}
			r.ItemID = assistantshare.SegmentClaimSentinel(segID, itemID)
			s.rows[[2]string{physM, physS}] = append(s.rows[[2]string{physM, physS}], db.AssistantShareReceipt{
				MachineID: physM, SessionID: physS, ClientMsgID: cid, ItemID: itemID,
				OwnerTypedText: r.OwnerTypedText, ContentDigest: r.ContentDigest, CreatedAt: r.CreatedAt,
			})
			return true, nil
		}
	}
	return false, nil
}

func propDigest(t *testing.T, phrase string) string {
	t.Helper()
	_, d, ok := assistantshare.PrepareOwnerTypedReceipt(phrase)
	if !ok {
		t.Fatalf("digest for %q failed", phrase)
	}
	return d
}

// TestReceiptPairingGateProperties generates candidate/receipt graphs and checks the matcher's provenance
// invariants: every accepted fallback pairing is unique, in window, digest-equal, scope-valid and channel-isolated;
// ambiguous, out-of-window, occupied or already-claimed rows never produce a claim; and a persisted claim is not
// reused by a later batch.
func TestReceiptPairingGateProperties(t *testing.T) {
	phrases := []string{"alpha note", "beta note", "gamma note", "alpha note"}
	digests := map[string]string{}
	for _, p := range phrases {
		digests[p] = propDigest(t, p)
	}
	base := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		nReceipts := rapid.IntRange(1, 6).Draw(rt, "nReceipts")
		nItems := rapid.IntRange(1, 8).Draw(rt, "nItems")

		type rspec struct {
			machine, session, scope, cid, digest string
			itemID                               string
			createdAt                            time.Time
		}
		rspecs := make([]rspec, 0, nReceipts)
		pairs := []struct{ m, s, scope string }{
			{"m", "root", scopeAny},
			{"m", "s1", scopeRootOnly},
			{"m", "s2", "seg2"},
		}
		for range nReceipts {
			pair := pairs[rapid.IntRange(0, len(pairs)-1).Draw(rt, "pair")]
			phrase := phrases[rapid.IntRange(0, len(phrases)-1).Draw(rt, "phrase")]
			claimed := rapid.Bool().Draw(rt, "claimed")
			itemID := ""
			if claimed {
				itemID = "line-already"
			}
			channel := rapid.Bool().Draw(rt, "channel")
			cid := fmt.Sprintf("app-owner-%d", len(rspecs))
			if channel {
				cid = fmt.Sprintf("feishu-om-%d", len(rspecs))
			}
			created := base.Add(time.Duration(rapid.IntRange(-60, 900).Draw(rt, "created-sec")) * time.Second)
			rspecs = append(rspecs, rspec{pair.m, pair.s, pair.scope, cid, digests[phrase], itemID, created})
		}

		rows := make([]db.AssistantShareReceipt, 0, len(rspecs))
		pairSeg := map[[2]string]string{}
		storeRows := map[[2]string][]db.AssistantShareReceipt{}
		for _, r := range rspecs {
			row := db.AssistantShareReceipt{
				MachineID: r.machine, SessionID: r.session, ClientMsgID: r.cid,
				ContentDigest: r.digest, ItemID: r.itemID, CreatedAt: r.createdAt,
			}
			rows = append(rows, row)
			storeRows[[2]string{r.machine, r.session}] = append(storeRows[[2]string{r.machine, r.session}], row)
			pairSeg[[2]string{r.machine, r.session}] = r.scope
		}

		pairSeg[[2]string{"m", "s2"}] = "seg2"
		receipts := newOwnerReceipts(rows, pairSeg, true)
		receipts.segmentPairs = map[string][2]string{"seg2": {"m", "s2"}}
		batch := receipts.NewReceiptBatch(false)
		batch.SetFallbackEnabled(true)

		items := make([]proto.Item, 0, nItems)
		for i := range nItems {
			phrase := phrases[rapid.IntRange(0, len(phrases)-1).Draw(rt, "iphrase")]
			ts := base.Add(time.Duration(rapid.IntRange(-60, 1200).Draw(rt, "its-sec")) * time.Second)
			seg2 := rapid.Bool().Draw(rt, "seg2")
			botmux := rapid.Bool().Draw(rt, "botmux")
			stem := "line-x"
			if rapid.Bool().Draw(rt, "claimed-id") {
				stem = "line-already" // matches the pre-claimed receipt item_id stem
			}
			id := stem + "#0"
			if seg2 {
				id = "segment:seg2:" + id
			}
			it := proto.Item{Seq: i + 1, TS: ts, Role: "user", Kind: proto.KindText, Text: phrase, ID: id}
			if botmux {
				it.Botmux = &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser}
			}
			items = append(items, it)
			batch.Observe(it, false)
		}
		batch.Resolve()

		claimedRows := map[int]bool{}
		for i := range batch.obs {
			ob := &batch.obs[i]
			if ob.claim == "" {
				continue
			}
			ri := ob.claimRow
			if claimedRows[ri] {
				rt.Fatalf("receipt row %d claimed by two items", ri)
			}
			claimedRows[ri] = true
			row := receipts.rows[ri]
			if row.digest != ob.digest {
				rt.Fatalf("claim digest mismatch")
			}
			if !receiptInWindow(ob.it.TS, row.createdAt) {
				rt.Fatalf("claim outside window")
			}
			if !rowScopeAccepts(row.scope, ob.it) {
				rt.Fatalf("claim violates segment scope")
			}
			if ob.botmux && !channel.ExternalClientMsgID(row.clientMsgID) {
				rt.Fatalf("botmux item claimed app receipt")
			}
			if row.itemID != "" || row.clientMsgID == assistantshare.FirstTurnReceiptKey ||
				strings.HasPrefix(row.clientMsgID, proto.A2ADeliveryPrefix) {
				rt.Fatalf("claim on unavailable row")
			}
		}

		// Persist claims and reload: a later batch must not reuse a now-numbered row.
		claimedCIDs := map[string]bool{}
		for i := range batch.obs {
			if batch.obs[i].claim != "" {
				claimedCIDs[receipts.rows[batch.obs[i].claimRow].clientMsgID] = true
			}
		}
		store := &propClaimStore{rows: storeRows}
		batch.Claim(context.Background(), store)
		reloaded := newOwnerReceipts(flattenStoreRows(storeRows), pairSeg, true)
		reloaded.segmentPairs = map[string][2]string{"seg2": {"m", "s2"}}
		batch2 := reloaded.NewReceiptBatch(false)
		for _, it := range items {
			batch2.Observe(it, false)
		}
		batch2.Resolve()
		for i := range batch2.obs {
			if batch2.obs[i].claim != "" {
				ri := batch2.obs[i].claimRow
				if reloaded.rows[ri].itemID != "" {
					rt.Fatalf("reused a persisted receipt row %d", ri)
				}
				if claimedCIDs[reloaded.rows[ri].clientMsgID] {
					rt.Fatalf("batch2 reused client_msg_id %s already claimed in batch1", reloaded.rows[ri].clientMsgID)
				}
			}
		}
	})
}

func flattenStoreRows(m map[[2]string][]db.AssistantShareReceipt) []db.AssistantShareReceipt {
	var out []db.AssistantShareReceipt
	for _, rows := range m {
		out = append(out, rows...)
	}
	return out
}

type cappedReceiptStore struct {
	rows []db.AssistantShareReceipt
}

func (s *cappedReceiptStore) AssistantShareReceipts(_ context.Context, _, _ string) ([]db.AssistantShareReceipt, error) {
	return s.rows, nil
}

// TestLoadOwnerReceiptsCappedDisablesFallback verifies a 10001-row store cap marks the load incomplete so no
// fallback claim can be persisted from a candidate set that may omit a same-digest row.
func TestLoadOwnerReceiptsCappedDisablesFallback(t *testing.T) {
	rows := make([]db.AssistantShareReceipt, assistantShareReceiptLimit)
	receipts := Options{}.LoadOwnerReceipts(context.Background(), &cappedReceiptStore{rows: rows}, "m", "s")
	if receipts.loadComplete {
		t.Fatal("capped receipt load must be incomplete")
	}
}

// TestRootItemIDOnlyMatchesFirstSegment verifies a root-row bare item_id cannot match a seg2+ prefixed item that
// reuses the same positional stem; later segments verify through their physical mirror rows.
func TestRootItemIDOnlyMatchesFirstSegment(t *testing.T) {
	r := newOwnerReceipts([]db.AssistantShareReceipt{{
		MachineID: "m", SessionID: "root", ClientMsgID: "cmsg-1", ItemID: "line-1",
	}}, nil, true)
	first := r.itemRows(proto.Item{ID: "line-1#0"})
	if len(first) != 1 {
		t.Fatalf("root/first-segment item rows = %d, want 1", len(first))
	}
	later := r.itemRows(proto.Item{ID: "segment:seg2:line-1#0"})
	if len(later) != 0 {
		t.Fatalf("seg2 item matched root item-id rows: %d", len(later))
	}
}
