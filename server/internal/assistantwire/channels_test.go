package assistantwire

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestChannelStartRequestKeepsFirstTurnWireFields(t *testing.T) {
	const wire = `{
		"epoch":"node-window","id":"first-turn","params":{
			"new_session_id":"conversation","client_msg_id":"channel-message",
			"launcher":"example","config_dir":"/profile","cwd":"/workspace","text":"Start here",
			"images":[{"mime":"image/png","data":"eA=="}],"skill_owner":"owner",
			"model":"example-model","effort":"medium","service_tier":"fast","model_fingerprint":"fingerprint",
			"model_source":{"role":"main","todo":"todo","routine":"routine","session":"conversation"},
			"permission_mode":"default","default_permission_mode":"default",
			"permission_mode_explicit":true,"origin":"channel","origin_known":true,"is_main":true,
			"main_compact_window":128000,"follows_setting":true,"public":true,"claude_interactive":true,
			"cache_keepalive":{"enabled":true,"interval_minutes":55,"max_requests":24},
			"message_source":{"kind":"conversation"},"supervision_instructions":""
		}
	}`
	var request ChannelStartRequest
	if err := json.Unmarshal([]byte(wire), &request); err != nil {
		t.Fatal(err)
	}
	payload := request.Params
	if payload == nil || payload.Text != "Start here" || !payload.OriginKnown ||
		payload.SupervisionInstructions == nil || *payload.SupervisionInstructions != "" {
		t.Fatalf("invalid typed first-turn payload: %#v", payload)
	}

	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(wire), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip changed the node payload: %s", encoded)
	}
}

// A tool hears "unreadable" of a card that is only put away; every other end keeps its status.
func TestReceiptToolStatus(t *testing.T) {
	for _, c := range []struct {
		receipt InteractionResolveReceipt
		want    string
	}{
		{InteractionResolveReceipt{Status: InteractionResolveStatusCancelled, Reason: InteractionResolveReasonUnreadable}, "unreadable"},
		{InteractionResolveReceipt{Status: InteractionResolveStatusCancelled}, "cancelled"},
		{InteractionResolveReceipt{Status: InteractionResolveStatusCancelled, Reason: InteractionResolveReasonCallerGone}, "cancelled"},
		{InteractionResolveReceipt{Status: InteractionResolveStatusResolved}, "resolved"},
	} {
		if got := c.receipt.ToolStatus(); got != c.want || !c.receipt.Reason.Valid() {
			t.Errorf("%+v: %q, want %q", c.receipt, got, c.want)
		}
	}
}

// The chat-id rename is wire-additive: new hubs dual-emit source_chat_id and larkx_chat_id, and
// new readers dual-read both, preferring source_chat_id.
func TestFeishuMentionWakeChatIDRollingCompatibility(t *testing.T) {
	const chatID FeishuChatID = "7200000000000000001"

	t.Run("value dual-emits both keys for an old reader", func(t *testing.T) {
		raw, err := json.Marshal(FeishuMentionWake{Question: "check", SourceChatID: chatID, SourceName: "Lark"})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["source_chat_id"]) != `"7200000000000000001"` ||
			string(fields["larkx_chat_id"]) != `"7200000000000000001"` {
			t.Fatalf("both chat-id keys must be emitted: %s", raw)
		}
		// A structure with only the legacy key (the old assistant) decodes the new payload.
		var old struct {
			LarkxChatID FeishuChatID `json:"larkx_chat_id"`
		}
		if err := json.Unmarshal(raw, &old); err != nil {
			t.Fatal(err)
		}
		if old.LarkxChatID != chatID {
			t.Fatalf("old reader got %q, want %q", old.LarkxChatID, chatID)
		}
	})

	t.Run("FeishuMessage wake pointer dual-writes", func(t *testing.T) {
		msg := FeishuMessage{From: FeishuFromMentionWake, Wake: &FeishuMentionWake{SourceChatID: chatID}}
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		var old struct {
			Wake *struct {
				LarkxChatID FeishuChatID `json:"larkx_chat_id"`
			} `json:"wake"`
		}
		if err := json.Unmarshal(raw, &old); err != nil {
			t.Fatal(err)
		}
		if old.Wake == nil || old.Wake.LarkxChatID != chatID {
			t.Fatalf("old message reader did not decode wake chat id: %+v", old.Wake)
		}
	})

	t.Run("legacy-only payload dual-reads", func(t *testing.T) {
		var wake FeishuMentionWake
		if err := json.Unmarshal([]byte(`{"question":"check","larkx_chat_id":"7200000000000000001"}`), &wake); err != nil {
			t.Fatal(err)
		}
		if wake.SourceChatID != chatID || wake.Question != "check" {
			t.Fatalf("wake = %+v", wake)
		}
	})

	t.Run("new key wins and empty new key falls back", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			json string
			want FeishuChatID
		}{
			{"both present prefer new", `{"source_chat_id":"new","larkx_chat_id":"old"}`, "new"},
			{"empty new falls back", `{"source_chat_id":"","larkx_chat_id":"old"}`, "old"},
			{"new only", `{"source_chat_id":"new"}`, "new"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var wake FeishuMentionWake
				if err := json.Unmarshal([]byte(tc.json), &wake); err != nil {
					t.Fatal(err)
				}
				if wake.SourceChatID != tc.want {
					t.Fatalf("SourceChatID = %q, want %q", wake.SourceChatID, tc.want)
				}
			})
		}
	})

	t.Run("reused pointer is reset before decode", func(t *testing.T) {
		wake := FeishuMentionWake{
			Question: "stale question", SourceChatID: "stale", SourceName: "Stale",
			ThreadID: "omt_stale", Context: "stale context",
		}
		if err := json.Unmarshal([]byte(`{"larkx_chat_id":"legacy"}`), &wake); err != nil {
			t.Fatal(err)
		}
		if wake.SourceChatID != "legacy" || wake.SourceName != "" || wake.Question != "" ||
			wake.ThreadID != "" || wake.Context != "" {
			t.Fatalf("stale fields survived reuse: %+v", wake)
		}
	})

	t.Run("round trip keeps source name", func(t *testing.T) {
		wake := FeishuMentionWake{SourceChatID: chatID, SourceName: "Lark", Quote: "q", Context: "c"}
		raw, err := json.Marshal(wake)
		if err != nil {
			t.Fatal(err)
		}
		var got FeishuMentionWake
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.SourceChatID != chatID || got.SourceName != "Lark" || got.Quote != "q" || got.Context != "c" {
			t.Fatalf("round trip = %+v", got)
		}
	})
}
