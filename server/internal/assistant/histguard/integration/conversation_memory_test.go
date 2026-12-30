package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// memoryReadStore adds what the memory path reads beside the transcript: owner
// receipts, cards, the conversation's categories and the extension's trust.
type memoryReadStore struct {
	*memHistoryLogicalStore
	receipts   map[string][]db.AssistantShareReceipt
	categories map[string][]string
	trust      string
}

func (s *memoryReadStore) AssistantShareReceipts(_ context.Context, _, session string) ([]db.AssistantShareReceipt, error) {
	return s.receipts[session], nil
}

func (s *memoryReadStore) InteractionsPage(context.Context, db.InteractionQuery) (db.InteractionPage, error) {
	return db.InteractionPage{}, nil
}

func (s *memoryReadStore) ListTodoDecisionsByTodos(context.Context, []string) (map[string][]db.TodoDecisionRow, error) {
	return nil, nil
}

func (s *memoryReadStore) AddInfoCategories(context.Context, string, string, []string, string, string) error {
	return nil
}

func (s *memoryReadStore) RemoveInfoCategories(context.Context, string, string, []string) error {
	return nil
}

func (s *memoryReadStore) InfoCategories(_ context.Context, _ string, refs []string) (map[string][]db.InfoCategory, error) {
	out := map[string][]db.InfoCategory{}
	for _, ref := range refs {
		for _, category := range s.categories[ref] {
			out[ref] = append(out[ref], db.InfoCategory{Ref: ref, Category: category})
		}
	}
	return out, nil
}

func (s *memoryReadStore) ExtensionTrusts(context.Context) (map[string]db.ExtensionTrust, error) {
	return map[string]db.ExtensionTrust{"memory-engine": {Extension: "memory-engine", Trust: s.trust}}, nil
}

func (s *memoryReadStore) ExtensionTrustOf(context.Context, string) (string, error) {
	return s.trust, nil
}

func (s *memoryReadStore) ReplaceExtensionTrust(context.Context, string, string, []string, string, *string) (db.ExtensionTrust, error) {
	return db.ExtensionTrust{}, nil
}

func (s *memoryReadStore) SetExtensionGrant(context.Context, string, string, bool, string) (db.ExtensionTrust, error) {
	return db.ExtensionTrust{}, nil
}

func (s *memoryReadStore) ForgetExtensionTrust(context.Context, string) error { return nil }

func (s *memoryReadStore) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		out[id] = ""
	}
	return out, nil
}

type memoryWriterExtensions struct{ assistant.ExtensionTools }

func (memoryWriterExtensions) ConversationExtension() string { return "memory-engine" }

// The root of a continued conversation is not a session of any computer: only
// its active segment is listed. Its text must still be read through the real
// binding, categories, receipts, logical history and device pages.
func TestConversationMemoryReadsContinuedConversations(t *testing.T) {
	for _, tc := range []struct {
		name, root, project, trust string
		categories                 []string
		refused                    string
	}{
		{name: "main", root: "main-root", trust: assistantwire.ExtensionTrustOwner},
		{name: "main with sensitive categories", root: "main-root", trust: assistantwire.ExtensionTrustOwner, categories: []string{"finance"}},
		{name: "direction", root: "lead-root", project: "work", trust: assistantwire.ExtensionTrustOwner},
		{name: "direction with sensitive categories", root: "lead-root", project: "work", trust: assistantwire.ExtensionTrustOwner, categories: []string{"finance"}},
		{name: "extension without that grant", root: "main-root", trust: "third_party", categories: []string{"finance"}, refused: "sensitive_not_granted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			active := tc.root + "-active"
			began := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
			store := &memoryReadStore{memHistoryLogicalStore: newMemHistoryLogicalStore(), receipts: map[string][]db.AssistantShareReceipt{},
				categories: map[string][]string{tc.root: tc.categories}, trust: tc.trust}
			turn := func(session, id string, seq int, at time.Time) []proto.Item {
				text := "Question " + id
				_, digest, ok := assistantshare.PrepareOwnerTypedReceipt(text)
				if !ok {
					t.Fatal("receipt")
				}
				store.receipts[session] = append(store.receipts[session], db.AssistantShareReceipt{MachineID: "server", SessionID: session, ClientMsgID: id, ContentDigest: digest})
				return []proto.Item{
					{ID: "u-" + id, ClientMsgID: id, Seq: seq, TS: at, Role: "user", Kind: proto.KindText, Text: text},
					{ID: "a-" + id, Seq: seq + 1, TS: at.Add(time.Second), Role: "assistant", Kind: proto.KindText, Text: "Answer " + id},
				}
			}
			live := turn(active, "second", 1, began.Add(10*time.Minute))
			if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main-root", "leaders": []string{"lead-root"}}); err != nil {
				t.Fatal(err)
			}
			if err := store.PutSetting(ctx, convproject.Key, map[string]any{"lead-root": map[string]any{"machine_id": "server", "project": "work", "by": "user", "at": began}}); err != nil {
				t.Fatal(err)
			}
			if err := store.PutSetting(ctx, "assistant.directions", map[string]any{"lead-root": map[string]any{"machine_id": "server", "by": "user", "at": began, "name": "Work"}}); err != nil {
				t.Fatal(err)
			}
			frozen := 2
			store.addConversation(&db.LogicalConversation{MachineID: "server", SessionID: tc.root, Epoch: 2, Revision: 1, History: "combined", Segments: []logwire.Segment{
				makeSegment("one", 1, "server", tc.root, "claude", "h1", 0, &frozen, "retired"),
				makeSegment("two", 2, "server", active, "claude", "h2", frozen, nil, "active"),
			}})
			if err := store.PutConversationPage(ctx, db.ConversationPage{MachineID: "server", SessionID: tc.root, History: "h1", Revision: 1, ThroughSeq: frozen, Tail: true,
				Items: turn(tc.root, "first", 1, began.Add(time.Minute))}); err != nil {
				t.Fatal(err)
			}
			h := newHistoryTestHarnessOn(t, store, func(_, method string, raw json.RawMessage) (json.RawMessage, error) {
				switch method {
				case "sessions.history":
					return json.RawMessage(`{"rows":[]}`), nil
				case assistant.DeviceSessionItems:
					var p struct {
						Session string `json:"session_id"`
						After   int    `json:"after_seq"`
					}
					if err := json.Unmarshal(raw, &p); err != nil || p.Session != active {
						return nil, fmt.Errorf("unexpected live read of %s: %v", p.Session, err)
					}
					items := slices.DeleteFunc(slices.Clone(live), func(it proto.Item) bool { return it.Seq <= p.After })
					return json.Marshal(map[string]any{"history": "h2", "from_seq": p.After, "to_seq": len(live), "items": items})
				}
				return nil, fmt.Errorf("unexpected node method %s", method)
			})
			h.devs.setSessions("server", []proto.Session{{MachineID: "server", SessionID: active, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Rev: 1}})
			h.svc.SetExtensions(memoryWriterExtensions{})

			memory := h.svc.ConversationMemory()
			machine, since, err := memory.MemoryBinding(ctx, tc.root, tc.project)
			readable := memory.MemoryReadable(ctx, map[string]string{tc.root: tc.project})[tc.root]
			if tc.refused != "" {
				if err == nil || readable == nil || !strings.Contains(err.Error(), tc.refused) || !strings.Contains(readable.Error(), tc.refused) {
					t.Fatalf("binding = %v, recall = %v, want %s", err, readable, tc.refused)
				}
				return
			}
			if err != nil || readable != nil || machine != "server" {
				t.Fatalf("binding = %q %v, recall = %v", machine, err, readable)
			}
			read := func(cursor kbwire.ConversationCursor) (kbwire.ConversationCursor, []string) {
				t.Helper()
				var texts []string
				for range 5 {
					w, err := memory.MemoryWindow(ctx, machine, tc.root, tc.project, since, cursor, func([]kbwire.ConversationLine) bool { return false })
					if err != nil {
						t.Fatal(err)
					}
					for _, line := range w.Lines {
						texts = append(texts, line.Text)
					}
					if cursor = w.End; !w.More {
						return cursor, texts
					}
				}
				t.Fatal("the history did not end")
				return cursor, nil
			}
			end, texts := read(kbwire.ConversationCursor{})
			if want := []string{"User: Question first", "Assistant: Answer first", "User: Question second", "Assistant: Answer second"}; !slices.Equal(texts, want) {
				t.Fatalf("history = %q, want %q", texts, want)
			}
			if _, again := read(end); len(again) != 0 {
				t.Fatalf("read again: %q", again)
			}
			live = append(live, turn(active, "third", 3, began.Add(20*time.Minute))...)
			h.devs.setSessions("server", []proto.Session{{MachineID: "server", SessionID: active, Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Rev: 2}})
			h.svc.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"`+active+`"}`))
			if _, next := read(end); !slices.Equal(next, []string{"User: Question third", "Assistant: Answer third"}) {
				t.Fatalf("continued = %q", next)
			}
		})
	}
}
