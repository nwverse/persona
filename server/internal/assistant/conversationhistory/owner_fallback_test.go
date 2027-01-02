package conversationhistory_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const fallbackText = "Please summarize the deployment notes."

func fallbackReceipt(t *testing.T, clientMsgID, text string, created time.Time) db.AssistantShareReceipt {
	t.Helper()
	r := makeOwnerReceipt(t, "mac", "sess-1", clientMsgID, text)
	r.CreatedAt = created
	return r
}

func fallbackItem(seq int, ts time.Time, text string) proto.Item {
	return proto.Item{Seq: seq, TS: ts, Role: "user", Kind: proto.KindText, Text: text}
}

// claimBatch runs the whole-batch matcher and projects every included message.
func claimBatch(t *testing.T, receipts conversationhistory.OwnerReceipts, cardAnswers bool, items []proto.Item) []assistantwire.AssistantMessage {
	t.Helper()
	batch := receipts.NewReceiptBatch(cardAnswers)
	idx := make([]int, len(items))
	seenUser := false
	for i, it := range items {
		first := false
		if it.Kind == proto.KindText && it.Role == "user" && !seenUser {
			first = true
			seenUser = true
		}
		idx[i] = batch.Observe(it, first)
	}
	batch.Resolve()
	out := []assistantwire.AssistantMessage{}
	for i, it := range items {
		msg, ok := conversationhistory.MessageWithReceiptClaim(it, receipts, false, cardAnswers, batch.FallbackDigest(idx[i]))
		if !ok {
			continue
		}
		out = append(out, msg)
	}
	return out
}

func TestReceiptBatchFallbackOneToOneWindow(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	ts := created.Add(2 * time.Minute)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
	})
	items := []proto.Item{fallbackItem(1, ts, fallbackText)}

	views := claimBatch(t, receipts, false, items)
	if len(views) != 1 {
		t.Fatalf("projected %d messages, want 1", len(views))
	}
	if views[0].Origin != assistantwire.AssistantMessageOriginHumanDirect ||
		views[0].SenderKind != assistantwire.AssistantMessageSenderHuman {
		t.Fatalf("origin/sender = (%q,%q), want human_direct/human", views[0].Origin, views[0].SenderKind)
	}
}

func TestReceiptBatchFallbackFeishuMainConversation(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	ts := created.Add(90 * time.Second)
	// A Feishu DM to the main conversation is a plain transcript item (Botmux nil) with a feishu- receipt.
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "feishu-om_owner_1", fallbackText, created),
	})
	items := []proto.Item{fallbackItem(1, ts, fallbackText)}
	views := claimBatch(t, receipts, false, items)
	if len(views) != 1 || views[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("feishu main claim = %+v, want human_direct", views)
	}
}

func TestReceiptBatchFallbackRejectsOutsideWindowAndDigest(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		ts   time.Time
		text string
	}{
		{"after 15m queue window", created.Add(15*time.Minute + time.Second), fallbackText},
		{"before 30s clock slack", created.Add(-31 * time.Second), fallbackText},
		{"different digest", created.Add(time.Minute), "A completely different sentence."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
				fallbackReceipt(t, "app-uuid-1", fallbackText, created),
			})
			views := claimBatch(t, receipts, false, []proto.Item{fallbackItem(1, tc.ts, tc.text)})
			if len(views) != 1 || views[0].Origin != "" || views[0].SenderKind != "" {
				t.Fatalf("view = %+v, want no human origin", views)
			}
		})
	}
}

func TestReceiptBatchFallbackRejectsTruncatedItem(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
	})
	it := fallbackItem(1, created.Add(time.Minute), fallbackText)
	it.FullSize = 4096
	views := claimBatch(t, receipts, false, []proto.Item{it})
	if len(views) != 1 || views[0].Origin != "" {
		t.Fatalf("truncated view = %+v, want unclaimed", views)
	}
}

func TestReceiptBatchFallbackAmbiguityOneMessageTwoReceipts(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	ts := created.Add(time.Minute)
	// The owner sent the same text twice under different ids; one ID-less historical item could match either.
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
		fallbackReceipt(t, "app-uuid-2", fallbackText, created.Add(10*time.Second)),
	})
	views := claimBatch(t, receipts, false, []proto.Item{fallbackItem(1, ts, fallbackText)})
	if len(views) != 1 || views[0].Origin != "" {
		t.Fatalf("one item/two receipts = %+v, want ambiguous and unclaimed", views)
	}
}

func TestReceiptBatchFallbackAmbiguityTwoMessagesOneReceipt(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
	})
	items := []proto.Item{
		fallbackItem(1, created.Add(time.Minute), fallbackText),
		fallbackItem(2, created.Add(2*time.Minute), fallbackText),
	}
	views := claimBatch(t, receipts, false, items)
	if len(views) != 2 {
		t.Fatalf("projected %d, want 2", len(views))
	}
	for i, v := range views {
		if v.Origin != "" {
			t.Fatalf("item %d claimed despite two candidates in one receipt window: %+v", i, v)
		}
	}
}

func TestReceiptBatchExactOccupiedReceiptNotReclaimed(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
	})
	items := []proto.Item{
		{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "app-uuid-1", Text: fallbackText},
		{Seq: 2, TS: created.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: fallbackText},
	}
	views := claimBatch(t, receipts, false, items)
	if len(views) != 2 {
		t.Fatalf("projected %d, want 2", len(views))
	}
	if views[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("exact item origin = %q, want human_direct", views[0].Origin)
	}
	if views[1].Origin != "" {
		t.Fatalf("second ID-less item claimed an occupied receipt: %+v", views[1])
	}
}

func TestReceiptBatchFallbackRejectsAutomatedAndInjected(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
	})
	cases := []struct {
		name string
		it   proto.Item
	}{
		{"a2a From", proto.Item{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, From: "peer-session", Text: fallbackText}},
		{"botmux bot sender", proto.Item{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: fallbackText, Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderBot}}},
		{"system injection", proto.Item{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: fallbackText, Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}}},
		{"scheduled source", proto.Item{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: fallbackText, Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}}},
		{"pure forward", proto.Item{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: `<persona-context kind="email">forwarded body</persona-context>`}},
		{"unclosed context tag", proto.Item{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: `<persona-context>unclosed\n` + fallbackText}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			views := claimBatch(t, receipts, false, []proto.Item{tc.it})
			for _, v := range views {
				if v.Origin == assistantwire.AssistantMessageOriginHumanDirect {
					t.Fatalf("automated/forward item was claimed: %+v", v)
				}
			}
		})
	}
}

func TestReceiptBatchChannelHumanIsolation(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	channelItem := func(seq int) proto.Item {
		return proto.Item{
			Seq: seq, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: fallbackText,
			Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser},
		}
	}

	t.Run("group sender cannot claim an app receipt", func(t *testing.T) {
		receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
			fallbackReceipt(t, "app-uuid-1", fallbackText, created),
		})
		views := claimBatch(t, receipts, false, []proto.Item{channelItem(1)})
		if len(views) != 1 || views[0].Origin != assistantwire.AssistantMessageOriginChannelHuman {
			t.Fatalf("channel item view = %+v, want channel_human only", views)
		}
	})

	t.Run("channel receipt unique match is claimed", func(t *testing.T) {
		receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
			fallbackReceipt(t, "feishu-om_owner_1", fallbackText, created),
		})
		views := claimBatch(t, receipts, false, []proto.Item{channelItem(1)})
		if len(views) != 1 || views[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
			t.Fatalf("channel receipt view = %+v, want human_direct", views)
		}
	})

	t.Run("two group senders stay ambiguous", func(t *testing.T) {
		receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
			fallbackReceipt(t, "feishu-om_owner_1", fallbackText, created),
		})
		items := []proto.Item{channelItem(1), channelItem(2)}
		items[1].TS = created.Add(2 * time.Minute)
		views := claimBatch(t, receipts, false, items)
		for i, v := range views {
			if v.Origin != assistantwire.AssistantMessageOriginChannelHuman {
				t.Fatalf("group item %d origin = %q, want channel_human", i, v.Origin)
			}
		}
	})
}

// TestReadMessagesFallbackAcrossSinceBoundary verifies an exact receipt consumed by an item skipped by `since` is
// not reclaimed by a later in-range ID-less message.
func TestReadMessagesFallbackAcrossSinceBoundary(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {fallbackReceipt(t, "app-uuid-1", fallbackText, created)},
	}}
	items := []proto.Item{
		{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "app-uuid-1", Text: fallbackText},
		{Seq: 2, TS: created.Add(3 * time.Minute), Role: "user", Kind: proto.KindText, Text: fallbackText},
	}
	call := func(_ context.Context, machine, method string, params, out any) error {
		if machine != "mac" || method != assistantwire.DeviceSessionItems {
			t.Fatalf("unexpected call %s %s", machine, method)
		}
		p := params.(map[string]any)
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		for _, it := range items {
			if it.Seq > p["after_seq"].(int) {
				res.Items = append(res.Items, it)
			}
		}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	// since sits between the two timestamps: item 1 is scanned but not output.
	since := created.Add(2 * time.Minute)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, since, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("messages = %d, want only the in-range item", len(res.Messages))
	}
	if res.Messages[0].Origin != "" {
		t.Fatalf("in-range item reclaimed an occupied receipt: origin=%q", res.Messages[0].Origin)
	}
}

// TestOwnerReceiptsBatchConcurrentReaders is the race-safety check: each goroutine owns its batch while sharing the
// immutable OwnerReceipts maps and rows.
func TestOwnerReceiptsBatchConcurrentReaders(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				batch := receipts.NewReceiptBatch(false)
				idx := batch.Observe(fallbackItem(1, created.Add(time.Minute), fallbackText), false)
				batch.Resolve()
				if batch.FallbackDigest(idx) == "" {
					t.Errorf("expected unique fallback claim")
				}
				exact := fallbackItem(1, created.Add(time.Minute), fallbackText)
				exact.ClientMsgID = "app-uuid-1"
				msg, ok := conversationhistory.MessageWithReceipts(exact, receipts, false)
				if !ok || msg.Origin != assistantwire.AssistantMessageOriginHumanDirect {
					t.Errorf("single-item exact path lost: %+v", msg)
				}
			}
		}()
	}
	wg.Wait()
}

// TestFallbackDigestIsNotA2AOrFirstTurn pins the reserved rows out of window claiming.
func TestFallbackReservedReceiptsNotClaimed(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	firstTurn := fallbackReceipt(t, "", fallbackText, created) // "" normalizes to FirstTurnReceiptKey
	a2a := fallbackReceipt(t, proto.A2ADeliveryPrefix+"relay-1", fallbackText, created)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{firstTurn, a2a})
	views := claimBatch(t, receipts, false, []proto.Item{fallbackItem(1, created.Add(time.Minute), fallbackText)})
	if len(views) != 1 || views[0].Origin != "" {
		t.Fatalf("reserved receipts were claimed: %+v", views)
	}
	if firstTurn.ClientMsgID != assistantshare.FirstTurnReceiptKey {
		t.Fatalf("test helper did not normalize first-turn key")
	}
}

// TestReceiptByItemIDAfterEchoBackfill verifies that once session.echo writes the transcript line id onto the
// receipt, a historical item without client_msg_id is verified precisely by item_id (the echo window expiry no longer
// matters).
func TestReceiptByItemIDAfterEchoBackfill(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	r := fallbackReceipt(t, "app-uuid-1", fallbackText, created)
	r.ItemID = "line-abc" // echo backfill landed
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{r})

	it := fallbackItem(1, created.Add(2*time.Hour), fallbackText)
	it.ID = "line-abc" // node transcript item keeps its line id; client_msg_id is gone after 24h
	msg, ok := conversationhistory.MessageWithReceipts(it, receipts, false)
	if !ok || msg.Origin != assistantwire.AssistantMessageOriginHumanDirect ||
		msg.SenderKind != assistantwire.AssistantMessageSenderHuman {
		t.Fatalf("byItemID verification = (%+v, %v)", msg, ok)
	}
}

// TestReceiptBatchDenseMultiTurnRegression models a long busy conversation after the 24h echo window: fifteen
// distinct owner messages arrive in short bursts separated by cross-hour gaps, the transcript timestamps lag the
// receipt entries by seconds to minutes under queue pressure, and every item has lost both client_msg_id and item_id.
// Each message has exactly one matching receipt (distinct digest), so all fifteen are claimed one-to-one. The
// interspersed A2A relay, scheduled/system injection, pure forward and another person's group-chat message must never
// be claimed.
func TestReceiptBatchDenseMultiTurnRegression(t *testing.T) {
	// A fixed synthetic clock keeps the test independent of real time.
	base := time.Date(2000, 1, 1, 9, 0, 0, 0, time.UTC)
	texts := []string{
		"Synthetic owner note: confirm the morning checklist before the standup.",
		"Synthetic owner note: attach the release summary to the tracking page.",
		"Synthetic owner note: ask the agent to rerun the bounded test set.",
		"Synthetic owner note: keep the draft private until the review finishes.",
		"Synthetic owner note: move the onboarding note to the shared folder.",
		"Synthetic owner note: summarize the long thread into five bullets.",
		"Synthetic owner note: schedule the follow-up for the next working day.",
		"Synthetic owner note: verify the settings change on the test machine.",
		"Synthetic owner note: archive the superseded proposal document.",
		"Synthetic owner note: reply with the decision and the reason.",
		"Synthetic owner note: prepare the weekly metrics snapshot.",
		"Synthetic owner note: double-check the rollback steps before deploy.",
		"Synthetic owner note: record the three open risks in the plan.",
		"Synthetic owner note: merge the correction after the checks pass.",
		"Synthetic owner note: close the resolved thread with a short note.",
	}
	// Four short intra-burst gaps, a long cross-hour gap, then the same pattern twice.
	gaps := []time.Duration{
		2 * time.Minute, 1 * time.Minute, 3 * time.Minute, 2 * time.Minute,
		55 * time.Minute,
		2 * time.Minute, 3 * time.Minute, 1 * time.Minute, 2 * time.Minute,
		47 * time.Minute,
		1 * time.Minute, 3 * time.Minute, 2 * time.Minute, 1 * time.Minute,
	}
	if len(gaps) != len(texts)-1 {
		t.Fatalf("gaps = %d, want %d", len(gaps), len(texts)-1)
	}

	ownerTS := make([]time.Time, len(texts))
	ownerTS[0] = base
	for i := 1; i < len(texts); i++ {
		ownerTS[i] = ownerTS[i-1].Add(gaps[i-1])
	}

	rows := make([]db.AssistantShareReceipt, 0, len(texts))
	ownerItems := make([]proto.Item, 0, len(texts))
	ownerSeq := map[int]bool{}
	seq := 0
	for i, text := range texts {
		// Busy queue pressure: the transcript line lands seconds to a few minutes after the receipt entry.
		lag := time.Duration(20+i%6*37) * time.Second
		created := ownerTS[i].Add(-lag)
		rows = append(rows, fallbackReceipt(t, fmt.Sprintf("app-synthetic-%02d", i+1), text, created))
		seq++
		ownerSeq[seq] = true
		ownerItems = append(ownerItems, fallbackItem(seq, ownerTS[i], text))
	}

	// Interleave non-owner traffic at distinct timestamps. None of it may produce a human_direct claim.
	noise := []proto.Item{
		{Seq: seq + 1, TS: ownerTS[2].Add(45 * time.Second), Role: "user", Kind: proto.KindText, From: "synthetic-peer-session", Text: "Synthetic A2A relay summary from another conversation."},
		{Seq: seq + 2, TS: ownerTS[5].Add(30 * time.Second), Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceScheduledTask}, Text: "Synthetic scheduled task reminder."},
		{Seq: seq + 3, TS: ownerTS[8].Add(25 * time.Second), Role: "user", Kind: proto.KindText, Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}, Text: "Synthetic system snapshot."},
		{Seq: seq + 4, TS: ownerTS[11].Add(40 * time.Second), Role: "user", Kind: proto.KindText, Text: `<persona-context kind="email">Synthetic forwarded message body.</persona-context>`},
		{Seq: seq + 5, TS: ownerTS[3].Add(20 * time.Second), Role: "user", Kind: proto.KindText, Text: texts[3], Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser}},
	}
	all := append(append([]proto.Item{}, ownerItems...), noise...)
	// Restore chronological order while keeping the sequence numbers already assigned.
	sortItemsByTS(all)

	receipts := conversationhistory.NewOwnerReceipts(rows)
	views := claimBatch(t, receipts, false, all)

	claimed := 0
	for _, msg := range views {
		if msg.Origin == assistantwire.AssistantMessageOriginHumanDirect {
			if !ownerSeq[msg.Seq] {
				t.Fatalf("non-owner item seq %d was claimed human_direct", msg.Seq)
			}
			claimed++
		}
	}
	if claimed != len(texts) {
		t.Fatalf("human_direct claims = %d, want %d", claimed, len(texts))
	}
	// The other person's group-chat message stays channel_human and must not claim the app receipt.
	groupSeq := noise[4].Seq
	foundGroup := false
	for _, msg := range views {
		if msg.Seq == groupSeq {
			foundGroup = true
			if msg.Origin != assistantwire.AssistantMessageOriginChannelHuman {
				t.Fatalf("group sender origin = %q, want channel_human", msg.Origin)
			}
		}
	}
	if !foundGroup {
		t.Fatalf("group-chat item seq %d was not projected", groupSeq)
	}
}

// sortItemsByTS orders items by timestamp (stable for equal timestamps).
func sortItemsByTS(items []proto.Item) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j-1].TS.After(items[j].TS); j-- {
			items[j-1], items[j] = items[j], items[j-1]
		}
	}
}

// TestReceiptItemIDStemMatchesHashedAndSegmentIDs covers the echo line format: session.echo.line is the physical
// id before "#", while transcript items carry "<line>#<part>" and logical segment reads prefix later segments with
// "segment:<seg>:". A backfilled stem must match both forms precisely.
func TestReceiptItemIDStemMatchesHashedAndSegmentIDs(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	r := fallbackReceipt(t, "app-uuid-1", fallbackText, created)
	r.ItemID = "line-abc" // the bare echo stem written at backfill time
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{r})
	for _, id := range []string{"line-abc", "line-abc#0", "segment:seg-2:line-abc#0"} {
		it := fallbackItem(1, created.Add(time.Hour), fallbackText)
		it.ID = id
		msg, ok := conversationhistory.MessageWithReceipts(it, receipts, false)
		if !ok || msg.Origin != assistantwire.AssistantMessageOriginHumanDirect {
			t.Fatalf("id %q = (%+v, %v), want human_direct", id, msg, ok)
		}
	}
}

// TestReadMessagesNaturalEndHasNilNextSeq is the paging contract: a final page (no more_after) must not carry a
// NextSeq, even though the scan advanced the cursor.
func TestReadMessagesNaturalEndHasNilNextSeq(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {fallbackReceipt(t, "app-uuid-1", fallbackText, created)},
	}}
	items := []proto.Item{fallbackItem(1, created.Add(time.Minute), fallbackText)}
	call := func(_ context.Context, _, method string, _ any, out any) error {
		if method != assistantwire.DeviceSessionItems {
			t.Fatalf("unexpected method %s", method)
		}
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = items
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if res.NextSeq != nil {
		t.Fatalf("natural end NextSeq = %d, want nil", *res.NextSeq)
	}
	if len(res.Messages) != 1 || res.Messages[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("messages = %+v", res.Messages)
	}
}

// TestReceiptBatchUnknownClientMsgIDDoesNotFallback closes the group-chat theft path: a channel sender's own id that
// has no receipt must not claim the owner's same-text receipt inside the time window.
func TestReceiptBatchUnknownClientMsgIDDoesNotFallback(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "app-uuid-1", fallbackText, created),
	})
	it := fallbackItem(1, created.Add(time.Minute), fallbackText)
	it.ClientMsgID = "feishu-om-other-person"
	views := claimBatch(t, receipts, false, []proto.Item{it})
	if len(views) != 1 || views[0].Origin != "" {
		t.Fatalf("unknown client id view = %+v, want no human origin", views)
	}
}

// TestBotmuxItemMatchesBackfilledItemID verifies the channel-wrapper exact path after echo backfill, when the
// client_msg_id is gone but the receipt now carries the line stem.
func TestBotmuxItemMatchesBackfilledItemID(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	r := fallbackReceipt(t, "feishu-om-owner", fallbackText, created)
	r.ItemID = "line-bot"
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{r})
	it := fallbackItem(1, created.Add(2*time.Hour), fallbackText)
	it.ID = "line-bot#0"
	it.Botmux = &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser}
	msg, ok := conversationhistory.MessageWithReceipts(it, receipts, false)
	if !ok || msg.Origin != assistantwire.AssistantMessageOriginHumanDirect ||
		msg.SenderKind != assistantwire.AssistantMessageSenderHuman {
		t.Fatalf("botmux by item id = (%+v, %v), want human_direct", msg, ok)
	}
}

// TestReceiptBatchUnrecognizedBotmuxSenderNoFallback keeps an unknown Botmux sender type out of the channel-human
// gate: even with a channel receipt in range it is not claimed.
func TestReceiptBatchUnrecognizedBotmuxSenderNoFallback(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		fallbackReceipt(t, "feishu-om-owner", fallbackText, created),
	})
	it := fallbackItem(1, created.Add(time.Minute), fallbackText)
	it.Botmux = &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderType("unknown-sender")}
	views := claimBatch(t, receipts, false, []proto.Item{it})
	if len(views) != 1 || views[0].Origin != "" {
		t.Fatalf("unrecognized botmux view = %+v, want no human origin", views)
	}
}

// TestReadMessagesLimitObservesRestOfPageForAmbiguity verifies the same-page remainder feeds the batch: with limit 1
// and two identical candidates on one page, neither may claim the single receipt, while the cursor stays on the
// emitted message so the remainder is read again on the next call.
func TestReadMessagesLimitObservesRestOfPageForAmbiguity(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {fallbackReceipt(t, "app-uuid-1", fallbackText, created)},
	}}
	items := []proto.Item{
		fallbackItem(1, created.Add(time.Minute), fallbackText),
		fallbackItem(2, created.Add(2*time.Minute), fallbackText),
	}
	call := func(_ context.Context, _, method string, params any, out any) error {
		if method != assistantwire.DeviceSessionItems {
			t.Fatalf("unexpected method %s", method)
		}
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		after := params.(map[string]any)["after_seq"].(int)
		for _, it := range items {
			if it.Seq > after {
				res.Items = append(res.Items, it)
			}
		}
		res.MoreAfter = true
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, time.Time{}, 1, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(res.Messages))
	}
	if res.Messages[0].Origin != "" {
		t.Fatalf("ambiguous first item claimed: %+v", res.Messages[0])
	}
	if res.NextSeq == nil || *res.NextSeq != 1 {
		t.Fatalf("NextSeq = %v, want 1 (last emitted seq)", res.NextSeq)
	}
}

// TestReadMessagesBackfilledItemIDAcrossSegmentProjection is the 24h-expiry end-to-end path: the echo replay is gone
// and the receipt carries the physical line stem, while a logical segment read projects the item as
// "segment:<seg>:<line>#<part>". The batch must verify it precisely without a window claim.
func TestReadMessagesBackfilledItemIDAcrossSegmentProjection(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	r := fallbackReceipt(t, "feishu-om-owner", fallbackText, created)
	r.ItemID = "line-seg"
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {r},
	}}
	it := fallbackItem(1, created.Add(2*time.Hour), fallbackText)
	it.ID = "segment:seg-2:line-seg#0"
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = []proto.Item{it}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("segment item messages = %+v, want human_direct", res.Messages)
	}
}

// TestReadMessagesSegmentStemScoping keeps same-named physical stems in different logical segments from shadowing
// each other: the projected segment prefix selects the receipt row scope.
func TestReadMessagesSegmentStemScoping(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	mk := func(sid, client, text, itemID string) db.AssistantShareReceipt {
		r := fallbackReceipt(t, client, text, created)
		r.MachineID = "mac"
		r.SessionID = sid
		r.ItemID = itemID
		return r
	}
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "seg1"}: {mk("seg1", "app-seg1", "Segment one note.", "line-shared")},
		{"mac", "seg2"}: {mk("seg2", "app-seg2", "Segment two note.", "line-shared")},
	}}
	lc := &db.LogicalConversation{
		MachineID: "mac", SessionID: "root",
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "seg1"},
			{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "seg2"},
		},
	}
	items := []proto.Item{
		{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ID: "line-shared#0", Text: "Segment one note."},
		{Seq: 2, TS: created.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, ID: "segment:seg2:line-shared#0", Text: "Segment two note."},
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = items
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
		Logical(func(_, _ string) (*db.LogicalConversation, error) { return lc, nil }, nil)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "root"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(res.Messages))
	}
	for i, msg := range res.Messages {
		if msg.Origin != assistantwire.AssistantMessageOriginHumanDirect {
			t.Fatalf("message %d (%q) origin=%q, want human_direct", i, msg.Text, msg.Origin)
		}
	}
}

// TestBotmuxSegmentItemCannotClaimAppReceiptByStem verifies channel isolation on the echoed item-id path: a group
// sender's Botmux item in a later segment must not be promoted through an app receipt that shares the stem.
func TestBotmuxSegmentItemCannotClaimAppReceiptByStem(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	app := fallbackReceipt(t, "app-seg2", "Group phrase.", created)
	app.MachineID = "mac"
	app.SessionID = "seg2"
	app.ItemID = "line-group"
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "seg2"}: {app},
	}}
	lc := &db.LogicalConversation{
		MachineID: "mac", SessionID: "root",
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "seg1"},
			{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "seg2"},
		},
	}
	it := proto.Item{
		Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText,
		ID: "segment:seg2:line-group#0", Text: "Group phrase.",
		Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser},
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = []proto.Item{it}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
		Logical(func(_, _ string) (*db.LogicalConversation, error) { return lc, nil }, nil)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "root"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(res.Messages))
	}
	if res.Messages[0].Origin != assistantwire.AssistantMessageOriginChannelHuman {
		t.Fatalf("origin = %q, want channel_human (not promoted to an app receipt)", res.Messages[0].Origin)
	}
}

// TestReadMessagesLimitReachedBeforeUntilKeepsCursor ensures that when the output limit is reached mid-page and a
// later item hits the until boundary, the unemitted in-range items are not silently dropped: NextSeq points at the
// last emitted seq so the next read fetches them.
func TestReadMessagesLimitReachedBeforeUntilKeepsCursor(t *testing.T) {
	base := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	items := []proto.Item{
		fallbackItem(1, base.Add(time.Minute), "First owner note."),
		fallbackItem(2, base.Add(2*time.Minute), "Second owner note."),
		fallbackItem(3, base.Add(3*time.Minute), "Out-of-range note."),
	}
	call := func(_ context.Context, _, _ string, params any, out any) error {
		after := params.(map[string]any)["after_seq"].(int)
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		for _, it := range items {
			if it.Seq > after {
				res.Items = append(res.Items, it)
			}
		}
		res.MoreAfter = true
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	until := base.Add(3 * time.Minute)
	res, err := opts.ReadMessages(context.Background(), nil, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, until, 1, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Seq != 1 {
		t.Fatalf("messages = %+v, want only seq 1", res.Messages)
	}
	if res.NextSeq == nil || *res.NextSeq != 1 {
		t.Fatalf("NextSeq = %v, want 1 so seq 2 is fetched after the until boundary scan", res.NextSeq)
	}
}

// TestReadMessagesLogicalRootReceiptMatchesLaterSegment covers the production case: an app send to the logical root
// is recorded at (root machine, root session) with an unrestricted scope, and its echo-backfilled stem must match the
// "segment:<later>:..." projection. A same-stem physical-segment receipt with a different digest must not shadow it.
func TestReadMessagesLogicalRootReceiptMatchesLaterSegment(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	root := fallbackReceipt(t, "app-root", "Root owner note.", created)
	root.MachineID, root.SessionID = "mac", "root"
	root.ItemID = "line-root"
	seg2 := fallbackReceipt(t, "app-seg2", "A different segment note.", created)
	seg2.MachineID, seg2.SessionID = "mac", "seg2"
	seg2.ItemID = "line-root" // same stem, different digest
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "root"}: {root},
		{"mac", "seg2"}: {seg2},
	}}
	lc := &db.LogicalConversation{
		MachineID: "mac", SessionID: "root",
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "seg1"},
			{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "seg2"},
		},
	}
	it := proto.Item{
		Seq: 1, TS: created.Add(time.Hour), Role: "user", Kind: proto.KindText,
		ID: "segment:seg2:line-root#0", Text: "Root owner note.",
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = []proto.Item{it}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
		Logical(func(_, _ string) (*db.LogicalConversation, error) { return lc, nil }, nil)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "root"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("root receipt did not match later-segment projection: %+v", res.Messages)
	}
}

// claimReceiptStore emulates the production conditional item_id claim: the first write wins and the row is then
// visible to the next read as numbered.
var _ conversationhistory.OwnerReceiptClaimStore = (*claimReceiptStore)(nil)

type claimReceiptStore struct {
	*fakeOwnerReceiptStore
	mu      sync.Mutex
	claims  []string
	mirrors []mirrorReceiptCall
}

type mirrorReceiptCall struct {
	rootMachine string
	rootSession string
	physMachine string
	physSession string
	segID       string
	clientMsgID string
	itemID      string
}

func (s *claimReceiptStore) MirrorReceiptItemID(_ context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rows := range s.rows {
		for i := range rows {
			r := &rows[i]
			if r.MachineID == rootMachine && r.SessionID == rootSession && r.ClientMsgID == clientMsgID && r.ItemID == "" {
				r.ItemID = assistantshare.SegmentClaimSentinel(segID, itemID)
			}
		}
	}
	s.mirrors = append(s.mirrors, mirrorReceiptCall{
		rootMachine: rootMachine, rootSession: rootSession,
		physMachine: physMachine, physSession: physSession, segID: segID,
		clientMsgID: clientMsgID, itemID: itemID,
	})
	return nil
}

func (s *claimReceiptStore) ClaimSegmentReceiptItemID(_ context.Context, rootMachine, rootSession, clientMsgID, itemID, segID, physMachine, physSession string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rows[[2]string{physMachine, physSession}] {
		if r.ClientMsgID == clientMsgID {
			return false, nil
		}
	}
	for _, rows := range s.rows {
		for i := range rows {
			r := &rows[i]
			if r.MachineID != rootMachine || r.SessionID != rootSession || r.ClientMsgID != clientMsgID {
				continue
			}
			if r.ItemID != "" {
				return false, nil
			}
			// Plan A: root row takes the non-matchable sentinel lock; the physical pair gets the real stem.
			r.ItemID = assistantshare.SegmentClaimSentinel(segID, itemID)
			s.rows[[2]string{physMachine, physSession}] = append(
				s.rows[[2]string{physMachine, physSession}],
				db.AssistantShareReceipt{
					MachineID: physMachine, SessionID: physSession, ClientMsgID: clientMsgID,
					ItemID: itemID, OwnerTypedText: r.OwnerTypedText, ContentDigest: r.ContentDigest,
					CreatedAt: r.CreatedAt,
				})
			s.mirrors = append(s.mirrors, mirrorReceiptCall{
				rootMachine: rootMachine, rootSession: rootSession,
				physMachine: physMachine, physSession: physSession, segID: segID,
				clientMsgID: clientMsgID, itemID: itemID,
			})
			return true, nil
		}
	}
	return false, nil
}

func (s *claimReceiptStore) snapshotMirrors() []mirrorReceiptCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mirrorReceiptCall(nil), s.mirrors...)
}

func (s *claimReceiptStore) ClaimOwnerReceiptItemID(_ context.Context, machine, session, clientMsgID, itemID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rows := range s.rows {
		for i := range rows {
			r := &rows[i]
			if r.MachineID != machine || r.SessionID != session || r.ClientMsgID != clientMsgID {
				continue
			}
			if r.ItemID != "" {
				return false, nil
			}
			r.ItemID = itemID
			s.claims = append(s.claims, itemID)
			return true, nil
		}
	}
	return false, nil
}

// TestReadMessagesFallbackEdgeRespectsSegmentScope ensures a later-segment item cannot window-claim an earlier
// segment's unnumbered receipt.
func TestReadMessagesFallbackEdgeRespectsSegmentScope(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	seg1 := fallbackReceipt(t, "app-seg1", "Shared phrase.", created)
	seg1.MachineID, seg1.SessionID = "mac", "seg1"
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "seg1"}: {seg1},
	}}
	lc := &db.LogicalConversation{
		MachineID: "mac", SessionID: "root",
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "seg1"},
			{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "seg2"},
		},
	}
	it := proto.Item{
		Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText,
		ID: "segment:seg2:line-other#0", Text: "Shared phrase.",
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = []proto.Item{it}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
		Logical(func(_, _ string) (*db.LogicalConversation, error) { return lc, nil }, nil)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "root"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Origin != "" {
		t.Fatalf("cross-segment fallback = %+v, want unclaimed (empty origin)", res.Messages)
	}
}

// TestReadMessagesFallbackClaimIsDurableAcrossReads proves the one-to-one claim survives pagination: after the first
// read binds item_id, a later same-text item cannot reuse the receipt, including a Botmux group item.
func TestReadMessagesFallbackClaimIsDurableAcrossReads(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "app-1", "Same phrase.", created)
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {rcpt},
	}}}
	item1 := proto.Item{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ID: "line-1#0", Text: "Same phrase."}
	item2 := proto.Item{
		Seq: 2, TS: created.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, ID: "line-2#0", Text: "Same phrase.",
		Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser},
	}
	call := func(_ context.Context, _, _ string, params any, out any) error {
		after := params.(map[string]any)["after_seq"].(int)
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		if after == 0 {
			res.Items = []proto.Item{item1}
		} else {
			res.Items = []proto.Item{item2}
		}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	sess := proto.Session{MachineID: "mac", SessionID: "sess-1"}

	first, err := opts.ReadMessages(context.Background(), store, sess, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Messages) != 1 || first.Messages[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("first read = %+v, want human_direct claim", first.Messages)
	}
	if len(store.claims) != 1 || store.claims[0] != "line-1" {
		t.Fatalf("claims = %v, want [line-1]", store.claims)
	}

	second, err := opts.ReadMessages(context.Background(), store, sess, 1, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Messages) != 1 {
		t.Fatalf("second read messages = %d, want 1", len(second.Messages))
	}
	if second.Messages[0].Origin == assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("Botmux group item reused the bound receipt: %+v", second.Messages[0])
	}
	if second.Messages[0].Origin != assistantwire.AssistantMessageOriginChannelHuman {
		t.Fatalf("second origin = %q, want channel_human", second.Messages[0].Origin)
	}
}

// TestReadMessagesPartialHistoryDoesNotClaimBotmuxSameText verifies fail-closed behavior for an after_seq read and an
// until-truncated read: a same-text Botmux group item is not fallback-claimed and no item_id is persisted.
func TestReadMessagesPartialHistoryDoesNotClaimBotmuxSameText(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "feishu-om-owner", "Group phrase.", created)
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {rcpt},
	}}}
	botmux := proto.Item{
		Seq: 2, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ID: "line-2#0", Text: "Group phrase.",
		Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser},
	}

	t.Run("after_seq", func(t *testing.T) {
		call := func(_ context.Context, _, _ string, params any, out any) error {
			res := out.(*struct {
				Items     []proto.Item `json:"items"`
				MoreAfter bool         `json:"more_after"`
			})
			res.Items = []proto.Item{botmux}
			return nil
		}
		opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
		res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 1, time.Time{}, time.Time{}, 20, 4)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Messages) != 1 || res.Messages[0].Origin != assistantwire.AssistantMessageOriginChannelHuman {
			t.Fatalf("after_seq message = %+v, want channel_human", res.Messages)
		}
		if len(store.claims) != 0 {
			t.Fatalf("partial after_seq read persisted claims: %v", store.claims)
		}
	})

	t.Run("until_truncation", func(t *testing.T) {
		first := proto.Item{
			Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ID: "line-1#0", Text: "Group phrase.",
			Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser},
		}
		afterUntil := fallbackItem(2, created.Add(10*time.Minute), "Later note.")
		call := func(_ context.Context, _, _ string, _ any, out any) error {
			res := out.(*struct {
				Items     []proto.Item `json:"items"`
				MoreAfter bool         `json:"more_after"`
			})
			res.Items = []proto.Item{first, afterUntil}
			return nil
		}
		opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
		res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, created.Add(5*time.Minute), 20, 4)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Messages) != 1 || res.Messages[0].Origin != assistantwire.AssistantMessageOriginChannelHuman {
			t.Fatalf("until message = %+v, want channel_human unclaimed", res.Messages)
		}
		if len(store.claims) != 0 {
			t.Fatalf("until-truncated read persisted claims: %v", store.claims)
		}
	})
}

// TestReadMessagesSharedStemNotBoundByClaim ensures a fallback claim never persists a pre-# stem shared by multiple
// coalesced sends (EchoRecord.Parts): the in-memory claim is cleared and no item_id is written.
func TestReadMessagesSharedStemNotBoundByClaim(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "app-1", "First send phrase.", created)
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {rcpt},
	}}}
	items := []proto.Item{
		{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ID: "line-shared#0", Text: "First send phrase."},
		{Seq: 2, TS: created.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, ID: "line-shared#1", Text: "Second send phrase."},
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = items
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(res.Messages))
	}
	if res.Messages[0].Origin != "" {
		t.Fatalf("shared-stem item claimed: %+v", res.Messages[0])
	}
	if len(store.claims) != 0 {
		t.Fatalf("shared stem persisted claims: %v", store.claims)
	}
}

// TestReadMessagesOrdinarySessionNilLogicalMappingKeepsFallback ensures a configured logical lookup that returns
// (nil, nil) for an ordinary session is not treated as a failed load: the digest/window fallback remains enabled.
func TestReadMessagesOrdinarySessionNilLogicalMappingKeepsFallback(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "app-1", "Ordinary phrase.", created)
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {rcpt},
	}}}
	item := fallbackItem(1, created.Add(time.Minute), "Ordinary phrase.")
	item.ID = "line-ordinary#0"
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = []proto.Item{item}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
		Logical(func(_, _ string) (*db.LogicalConversation, error) { return nil, nil }, nil)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("ordinary session fallback = %+v, want human_direct", res.Messages)
	}
	if len(store.claims) != 1 {
		t.Fatalf("claims = %v, want one persisted claim", store.claims)
	}
}

// TestReadMessagesTextWithImageSameStemClaims verifies a normal text-plus-image send shares one stem but the image
// block must not be counted as a second coalesced text send and suppress the valid fallback claim.
func TestReadMessagesTextWithImageSameStemClaims(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "app-1", "Text with image.", created)
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {rcpt},
	}}}
	items := []proto.Item{
		{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ID: "line-mi#0", Text: "Text with image."},
		{Seq: 2, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindImage, ID: "line-mi#media0", Text: "image"},
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = items
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Origin != assistantwire.AssistantMessageOriginHumanDirect {
		t.Fatalf("text+image message = %+v, want human_direct", res.Messages)
	}
	if len(store.claims) != 1 || store.claims[0] != "line-mi" {
		t.Fatalf("claims = %v, want one line-mi binding", store.claims)
	}
}

// TestReadMessagesSharedStemCountIncludesExactPart ensures a stem with an already exact-matched text part still
// suppresses a remaining candidate's claim (coalesced sends share the stem).
func TestReadMessagesSharedStemCountIncludesExactPart(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "app-1", "Shared send phrase.", created)
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "sess-1"}: {rcpt},
	}}}
	items := []proto.Item{
		// Already verified by client id; its observation is not a fallback candidate but shares the stem.
		{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, ID: "line-co#0", ClientMsgID: "app-1", Text: "Shared send phrase."},
		{Seq: 2, TS: created.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, ID: "line-co#1", Text: "Shared send phrase."},
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = items
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "sess-1"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(res.Messages))
	}
	if res.Messages[1].Origin != "" {
		t.Fatalf("remaining shared-stem part claimed: %+v", res.Messages[1])
	}
	if len(store.claims) != 0 {
		t.Fatalf("shared stem persisted a claim: %v", store.claims)
	}
}

// TestReceiptItemIDRequiresStrictDigestForTruncatedItem covers positional stem reuse after rewrite: a truncated
// (FullSize>0) item must not be promoted through an item-id match without digest verification.
func TestReceiptItemIDRequiresStrictDigestForTruncatedItem(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	r := fallbackReceipt(t, "app-1", "Original complete phrase.", created)
	r.ItemID = "line-pos"
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{r})
	it := fallbackItem(1, created.Add(time.Hour), "Original complete phrase.")
	it.ID = "line-pos#0"
	it.FullSize = 4096 // truncated; the digest cannot be recomputed
	msg, ok := conversationhistory.MessageWithReceipts(it, receipts, false)
	if !ok || msg.Origin != "" {
		t.Fatalf("truncated item-id match = (%+v, %v), want unpromoted", msg, ok)
	}
}

// TestReadMessagesClearFloorDisablesFallback ensures a logical clear floor makes the read partial: receipts for
// cleared items remain loaded but the fallback must not claim from the post-clear page.
func TestReadMessagesClearFloorDisablesFallback(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "app-1", "Shared phrase.", created)
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "root"}: {rcpt},
	}}}
	floor := 10
	lc := &db.LogicalConversation{
		MachineID: "mac", SessionID: "root", ClearFloorSeq: &floor,
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "seg1"},
			{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "seg2"},
		},
	}
	it := proto.Item{
		Seq: 11, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText,
		ID: "segment:seg2:line-post#0", Text: "Shared phrase.",
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = []proto.Item{it}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
		Logical(func(_, _ string) (*db.LogicalConversation, error) { return lc, nil }, nil)
	res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "root"}, 0, time.Time{}, time.Time{}, 20, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Origin != "" {
		t.Fatalf("clear-floor read must not fallback-claim: %+v", res.Messages)
	}
	if len(store.claims) != 0 {
		t.Fatalf("clear-floor read persisted a claim: %v", store.claims)
	}
}

// TestReadMessagesZeroOffsetClearFloorDisablesFallback covers an accepted clear that starts at offset 0: the
// persisted floor seq can be an explicit pointer to zero while ClearFloorOrdinal stays positive. Either signal
// must disable fallback, because root-scoped receipts remain loaded and could be paired with post-clear items.
func TestReadMessagesZeroOffsetClearFloorDisablesFallback(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		lc   *db.LogicalConversation
	}{
		{
			name: "explicit_zero_seq_pointer",
			lc: func() *db.LogicalConversation {
				zero := 0
				return &db.LogicalConversation{
					MachineID: "mac", SessionID: "root", ClearFloorSeq: &zero,
					Segments: []logwire.Segment{
						{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "seg1"},
						{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "seg2"},
					},
				}
			}(),
		},
		{
			name: "positive_ordinal_without_seq",
			lc: &db.LogicalConversation{
				MachineID: "mac", SessionID: "root", ClearFloorOrdinal: 1,
				Segments: []logwire.Segment{
					{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "seg1"},
					{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "seg2"},
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rcpt := fallbackReceipt(t, "app-1", "Shared phrase.", created)
			store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
				{"mac", "root"}: {rcpt},
			}}}
			it := proto.Item{
				Seq: 11, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText,
				ID: "segment:seg2:line-post#0", Text: "Shared phrase.",
			}
			call := func(_ context.Context, _, _ string, _ any, out any) error {
				res := out.(*struct {
					Items     []proto.Item `json:"items"`
					MoreAfter bool         `json:"more_after"`
				})
				res.Items = []proto.Item{it}
				return nil
			}
			opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
				Logical(func(_, _ string) (*db.LogicalConversation, error) { return tc.lc, nil }, nil)
			res, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "root"}, 0, time.Time{}, time.Time{}, 20, 4)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Messages) != 1 || res.Messages[0].Origin != "" {
				t.Fatalf("zero-offset clear floor must not fallback-claim: %+v", res.Messages)
			}
			if len(store.claims) != 0 {
				t.Fatalf("zero-offset clear floor persisted a claim: %v", store.claims)
			}
		})
	}
}

// TestReadMessagesFallbackClaimMirrorsRootReceiptToPhysicalSegment ensures a fallback claim on a logical-root
// receipt for a seg2+ item also writes the physical-segment mirror row the share projection loads per segment.
func TestReadMessagesFallbackClaimMirrorsRootReceiptToPhysicalSegment(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	rcpt := fallbackReceipt(t, "app-1", "Shared phrase.", created)
	rcpt.MachineID, rcpt.SessionID = "mac", "root"
	store := &claimReceiptStore{fakeOwnerReceiptStore: &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "root"}: {rcpt},
	}}}
	lc := &db.LogicalConversation{
		MachineID: "mac", SessionID: "root",
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: "mac", SessionID: "root"},
			{ID: "seg2", Ordinal: 2, MachineID: "mac", SessionID: "phys-2"},
		},
	}
	it := proto.Item{
		Seq: 11, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText,
		ID: "segment:seg2:line-post#0", Text: "Shared phrase.",
	}
	call := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		})
		res.Items = []proto.Item{it}
		return nil
	}
	opts := conversationhistory.NewOptions(true, []string{"mac"}, func(m string) string { return m }, call, time.Now).
		Logical(func(_, _ string) (*db.LogicalConversation, error) { return lc, nil }, nil)
	if _, err := opts.ReadMessages(context.Background(), store, proto.Session{MachineID: "mac", SessionID: "root"}, 0, time.Time{}, time.Time{}, 20, 4); err != nil {
		t.Fatal(err)
	}
	if len(store.claims) != 0 {
		t.Fatalf("seg2 claim must not bind the root row item_id: %v", store.claims)
	}
	mirrors := store.snapshotMirrors()
	if len(mirrors) != 1 {
		t.Fatalf("mirrors = %+v, want one root->phys-2 mirror", mirrors)
	}
	want := mirrorReceiptCall{
		rootMachine: "mac", rootSession: "root",
		physMachine: "mac", physSession: "phys-2", segID: "seg2",
		clientMsgID: "app-1", itemID: "line-post",
	}
	if mirrors[0] != want {
		t.Fatalf("mirror = %+v, want %+v", mirrors[0], want)
	}
}
