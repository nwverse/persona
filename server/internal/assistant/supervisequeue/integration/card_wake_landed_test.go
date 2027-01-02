package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestLandedNonAnswerHeadRechecksBlockedOwnerWake covers a queue head whose earlier send is confirmed by the
// transcript instead of by this drain's RPC. It opens no turn now, so retiring it must still recheck the owner wake
// that waited behind the queue, even though the head itself is not an owner answer.
func TestLandedNonAnswerHeadRechecksBlockedOwnerWake(t *testing.T) {
	const (
		conv   = "side-conv"
		wakeID = "relay-card-wake-landed"
		onceID = "relay-landed-digest"
	)
	recent := time.Now().UTC()
	tried := recent.Add(-time.Minute)
	wakeText := prompts.RelayMessageText("owner answered card",
		&proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}, wakeID)
	digestText := prompts.RelayMessageText("earlier supervision note",
		&proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "lead-conv"}, onceID)

	st := newBacklogStore(false)
	st.seedSetting("assistant.settings", assistant.Settings{MachineID: "server", Main: "main-conv"})
	st.seedSetting(relaySettingKey, map[string]any{
		"card_wakes": map[string]any{
			wakeID: map[string]any{
				"to": conv, "delivery": wakeID,
				"msg": map[string]any{
					"from": "ix_card_landed", "from_title": "Persona", "tool": "ask_answer",
					"text": "owner answered card", "at": recent, "owner": true, "card": "ix_card_landed",
				},
			},
		},
		"queue": map[string][]map[string]any{
			conv: {{
				"once_id": onceID, "from": "lead-conv", "from_title": "Lead", "tool": "conversation_send",
				"text": "earlier supervision note", "at": tried,
				"tried_at": tried, "doubted_at": tried, "looks": 1,
			}},
		},
	})
	hub := &backlogHub{
		sessions: []proto.Session{
			{SessionID: "main-conv", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			{SessionID: conv, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		},
		transcript: map[string][]proto.Item{conv: {
			{Seq: 1, Role: "user", Kind: proto.KindText, Text: wakeText, TS: recent},
			{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", TS: recent},
			{Seq: 3, Role: "user", Kind: proto.KindText, Text: digestText, TS: tried},
		}},
	}
	svc := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
	})
	defer svc.Close()
	// A session list, not a turn-settled callback: the callback's ordinary recovery would mask the defer being tested.
	svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})

	waitUntil(t, "the historically confirmed head to leave the queue", func() bool { return queueLenFor(st, conv) == 0 })
	waitUntil(t, "the blocked owner wake to be retried", func() bool { return len(hub.snapshotSends()) > 0 })

	sends := hub.snapshotSends()
	if len(sends) != 1 || sends[0].SessionID != conv || sends[0].OnceID != wakeID+"-retry" {
		t.Fatalf("sends = %+v, want one %s retry to %s", sends, wakeID+"-retry", conv)
	}
	if !strings.Contains(sends[0].Text, "owner answered card") {
		t.Fatalf("retry text = %q, want the original owner answer context", sends[0].Text)
	}
}
