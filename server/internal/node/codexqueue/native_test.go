package codexqueue_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexcache"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNativeCacheSeparatesStructuredInternalRows(t *testing.T) {
	var cache codexcache.NativeCache
	internal := prompts.RelayMessageText("supervision", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-native")
	rows := []map[string]any{
		{"thread_id": "t1", "payload_json": mustNativePayload(t, "s0", internal)},
		{"thread_id": "t1", "payload_json": mustNativePayload(t, "u0", "A")},
		{"thread_id": "t1", "payload_json": mustNativePayload(t, "s1", internal)},
		{"thread_id": "t1", "payload_json": mustNativePayload(t, "u1", "B")},
	}
	query := func(_ context.Context, _ string, _ string, into any) error {
		raw, _ := json.Marshal(rows)
		return json.Unmarshal(raw, into)
	}
	texts, cids, hidden, _, err := cache.ReadDB("home", "queue.sqlite", time.Second, func(string) string { return "stamp" }, query)
	if err != nil || !reflect.DeepEqual(texts["t1"], []string{"A", "B"}) || !reflect.DeepEqual(cids["t1"], []string{"s0", "u0", "s1", "u1"}) || hidden["t1"] != 2 {
		t.Fatalf("texts=%q cids=%q internal=%d err=%v", texts, cids, hidden["t1"], err)
	}
}

func TestHiddenNativeClientIDVetoesWithdrawalVerification(t *testing.T) {
	internal := prompts.RelayMessageText("supervision", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-native")
	rows := []map[string]any{
		{"thread_id": "t1", "payload_json": mustNativePayload(t, "cid-s0", internal)},
		{"thread_id": "t1", "payload_json": mustNativePayload(t, "cid-u0", "A")},
	}
	query := func(_ context.Context, _ string, _ string, into any) error {
		raw, _ := json.Marshal(rows)
		return json.Unmarshal(raw, into)
	}
	var cache codexcache.NativeCache
	_, clientIDs, _, _, err := cache.ReadDB("home", "queue.sqlite", time.Second, func(string) string { return "stamp" }, query)
	if err != nil || !slices.Equal(clientIDs["t1"], []string{"cid-s0", "cid-u0"}) {
		t.Fatalf("client IDs=%v err=%v", clientIDs["t1"], err)
	}

	var withdrawals codexqueue.Withdrawals
	withdrawals.NoteQueued("s1", "home", "t1", "cid-s0", codexqueue.SourceSQLite, time.Now())
	// The first snapshot contains only the visible ID, as it did before the fix. Verification must
	// re-read the complete native IDs and find the still-queued hidden supervision submission.
	candidates := withdrawals.ObserveSnapshot("s1", "home", "t1", []string{"cid-u0"}, codexqueue.SourceSQLite, true, time.Now(), time.Hour, nil)
	if len(candidates) != 1 {
		t.Fatalf("candidates=%d, want one hidden departure to verify", len(candidates))
	}
	stillQueued := func(candidate codexqueue.Candidate) (bool, bool) {
		return slices.Contains(clientIDs[candidate.ThreadID()], candidate.ClientMsgID()), true
	}
	withdrawn := false
	withdrawals.VerifyDeparture(candidates[0], []time.Duration{0},
		func(string, string) (bool, bool, bool) { return false, false, true }, stillQueued,
		func(string, string) bool { return false },
		func(string, string, func(time.Time) bool) { withdrawn = true })
	ids := withdrawals.MergeWithdrawn("s1", nil, nil, time.Now())
	if withdrawn || len(ids) != 0 {
		t.Fatalf("hidden queued ID was withdrawn: callback=%v ids=%v", withdrawn, []wireids.ClientMsgID(ids))
	}
}

func mustNativePayload(t *testing.T, id, text string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"UserInput": map[string]any{"client_id": id, "content": []map[string]string{{"type": "text", "text": text}}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
