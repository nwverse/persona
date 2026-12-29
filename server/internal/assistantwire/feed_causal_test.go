package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestFeedItemCausalWireShape(t *testing.T) {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	modern := FeedItem{
		ID: "feed-1", Conversation: "conv-1", At: at, Kind: FeedNotice, Ref: "u1",
		TurnID: "turn-1", AfterItemID: "u1", CausalSeq: 7, CausalEpoch: 2,
	}
	raw, err := json.Marshal(FeedEvent{Conversation: "conv-1", Item: modern, Type: FeedItemChanged})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"turn_id":"turn-1"`, `"after_item_id":"u1"`, `"causal_seq":7`, `"causal_epoch":2`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("feed event %s missing %s", raw, want)
		}
	}
	var decoded FeedEvent
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Conversation != modern.Conversation ||
		decoded.Type != FeedItemChanged || decoded.Item.ID != modern.ID || decoded.Item.TurnID != modern.TurnID ||
		decoded.Item.AfterItemID != modern.AfterItemID || decoded.Item.CausalSeq != modern.CausalSeq ||
		decoded.Item.CausalEpoch != modern.CausalEpoch {
		t.Fatalf("roundtrip = %+v, err=%v", decoded, err)
	}
	var legacy FeedItem
	if err := json.Unmarshal([]byte(`{"id":"old","conversation":"conv-1","at":"2026-12-01T00:00:00Z","kind":"notice"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.TurnID != "" || legacy.AfterItemID != "" || legacy.CausalSeq != 0 || legacy.CausalEpoch != 0 {
		t.Fatalf("legacy wire item fabricated causal fields: %+v", legacy)
	}
	raw, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"turn_id", "after_item_id", "causal_seq", "causal_epoch"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("legacy wire item emitted %s: %s", key, raw)
		}
	}
}
