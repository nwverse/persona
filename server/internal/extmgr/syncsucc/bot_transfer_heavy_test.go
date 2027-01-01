//go:build !persona_without_lark && !persona_core_only

package syncsucc_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
)

// TestBotTransferHeavyRoundTrip exercises the real settings transaction with the
// native budgets full: 500 private reply routes, a space-bound topic and an
// answer-only topic without a session, plus 300 delivery receipts.
func TestBotTransferHeavyRoundTrip(t *testing.T) {
	st := successorStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	config := map[string]any{}
	if err := json.Unmarshal([]byte(groupBot), &config); err != nil {
		t.Fatal(err)
	}
	config["topic_chats"] = []map[string]any{
		{"chat_id": "oc_default", "todo_mode": "answer_only"},
		{"chat_id": "oc_bound", "space": "research", "todo_mode": "answer_only"},
	}
	putJSONSetting(t, st, "bots.feishu", config)

	thread := func(session string) map[string]any {
		return map[string]any{"target": map[string]any{"kind": assistantwire.ChatPersona, "machine_id": "m", "session_id": session}, "at": at}
	}
	threads := map[string]any{}
	for i := range 500 {
		threads[fmt.Sprintf("om_reply_%03d", i)] = thread(fmt.Sprintf("s%03d", i))
	}
	sessions := map[string]any{"oc_bound/omt_bound": thread("s-bound")}
	topics := map[string]any{
		"oc_bound/omt_bound":     map[string]any{"message_id": "om_bound", "at": at},
		"oc_default/omt_default": map[string]any{"message_id": "om_default", "fallbacks": []string{"om_previous"}, "at": at},
	}
	seen := make([]string, 300)
	for i := range seen {
		seen[i] = fmt.Sprintf("seen-%03d", i)
	}
	native := map[string]any{
		"current": map[string]any{"kind": "main"},
		"pairing": "ou_owner@1767225600", "threads": threads,
		"topic_sessions": sessions,
		"topics":         topics,
		"seen":           seen,
	}
	putJSONSetting(t, st, "bots.feishu.state", native)
	putJSONSetting(t, st, "channels", map[string]any{})
	putJSONSetting(t, st, "channels.state", map[string]any{"seen": map[string]any{}})

	changeBot(t, st.DB, func(string) {})
	var channels map[string]struct {
		Threads      map[string]json.RawMessage `json:"threads"`
		ThreadTopics struct {
			Aliases map[string]json.RawMessage `json:"aliases"`
		} `json:"thread_topics"`
	}
	readSettingJSON(t, st, "channels", &channels)
	if got := len(channels["feishu"].Threads); got != 501 {
		t.Fatalf("shared routes after takeover = %d, want 501", got)
	}
	if got := len(channels["feishu"].ThreadTopics.Aliases); got != 501 {
		t.Fatalf("shared topic aliases after takeover = %d, want 501", got)
	}
	var shared struct {
		Seen map[string][]string `json:"seen"`
	}
	readSettingJSON(t, st, "channels.state", &shared)
	if !reflect.DeepEqual(shared.Seen["feishu"], seen) {
		t.Fatalf("shared receipts after takeover = %d, want %d", len(shared.Seen["feishu"]), len(seen))
	}

	changeBot(t, st.DB, func(string) {})
	var restored map[string]json.RawMessage
	readSettingJSON(t, st, "bots.feishu.state", &restored)
	originalRaw, err := json.Marshal(native)
	if err != nil {
		t.Fatal(err)
	}
	var original map[string]json.RawMessage
	if err := json.Unmarshal(originalRaw, &original); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"threads", "topic_sessions"} {
		var got, want map[string]struct {
			Target assistantwire.ChatTarget `json:"target"`
			At     time.Time                `json:"at"`
		}
		if err := json.Unmarshal(restored[field], &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(original[field], &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s changed across takeover and handback: got %d rows, want %d", field, len(got), len(want))
		}
	}
	for _, field := range []string{"topics", "seen"} {
		if !jsonEqual(restored[field], original[field]) {
			t.Fatalf("%s changed across takeover and handback\n got %s\nwant %s", field, restored[field], original[field])
		}
	}
	readSettingJSON(t, st, "channels", &channels)
	if channels["feishu"].Threads != nil {
		t.Fatalf("successor routes survived handback: %d", len(channels["feishu"].Threads))
	}
	var afterState struct {
		Seen map[string][]string `json:"seen"`
	}
	readSettingJSON(t, st, "channels.state", &afterState)
	if _, ok := afterState.Seen["feishu"]; ok {
		t.Fatal("successor receipts were not moved back to native state")
	}

	held, err := st.CapabilityTenure(t.Context(), "lark.bot")
	if err != nil {
		t.Fatal(err)
	}
	if held.Owner != capabilitywire.OwnerBuiltin {
		t.Fatalf("final owner = %q, want builtin", held.Owner)
	}
}

func putJSONSetting(t *testing.T, st *botStore, key string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), key, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

func readSettingJSON(t *testing.T, st *botStore, key string, out any) {
	t.Helper()
	if _, err := st.Setting(t.Context(), key, out); err != nil {
		t.Fatal(err)
	}
}

func jsonEqual(left, right json.RawMessage) bool {
	var a, b any
	if err := json.Unmarshal(left, &a); err != nil {
		return false
	}
	if err := json.Unmarshal(right, &b); err != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}
