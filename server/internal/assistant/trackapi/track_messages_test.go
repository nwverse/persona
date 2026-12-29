package trackapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeMessageHost struct {
	*fakeHost
	mu    sync.Mutex
	sends []string
	calls atomic.Int64
}

func (m *fakeMessageHost) TrackConversation(r *http.Request) (proto.Session, bool) {
	m.calls.Add(1)
	if r.PathValue("slug") != "trip" || r.PathValue("id") != "sess-1" {
		return proto.Session{}, false
	}
	return proto.Session{SessionID: "sess-1", MachineID: "mac", Title: "Trip plan", Space: "trip"}, true
}

func (m *fakeMessageHost) TrackMessageItems(context.Context, proto.Session, int) ([]proto.Item, error) {
	return []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Book the hotel"},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Booked for Friday."},
	}, nil
}

func (m *fakeMessageHost) SendTrackMessage(_ context.Context, c proto.Session, text, op string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sends = append(m.sends, c.SessionID+"|"+text+"|"+op)
	return nil
}

type receiptMessageHost struct {
	*fakeMessageHost
	items    []proto.Item
	receipts conversationhistory.OwnerReceipts
}

func (m *receiptMessageHost) TrackMessageItems(context.Context, proto.Session, int) ([]proto.Item, error) {
	return m.items, nil
}

func (m *receiptMessageHost) TrackOwnerReceipts(context.Context, proto.Session) conversationhistory.OwnerReceipts {
	return m.receipts
}

func TestTrackMessagesProjectsDurableOwnerReceipts(t *testing.T) {
	firstClean, firstDigest, ok := assistantshare.PrepareOwnerTypedReceipt("Book the hotel")
	if !ok {
		t.Fatal("PrepareOwnerTypedReceipt failed for first turn")
	}
	followClean, followDigest, ok := assistantshare.PrepareOwnerTypedReceipt("Add breakfast")
	if !ok {
		t.Fatal("PrepareOwnerTypedReceipt failed for follow-up")
	}

	base := &fakeHost{mux: http.NewServeMux()}
	mh := &receiptMessageHost{
		fakeMessageHost: &fakeMessageHost{fakeHost: base},
		items: []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Book the hotel"},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Booked for Friday."},
			{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, ClientMsgID: "op-2", Text: "Add breakfast"},
			{ID: "u3#0", Seq: 4, Role: "user", Kind: proto.KindText, ClientMsgID: "op-unverified", Text: "Unverified turn"},
		},
		receipts: conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
			{MachineID: "mac", SessionID: "sess-1", ClientMsgID: assistantshare.FirstTurnReceiptKey, OwnerTypedText: firstClean, ContentDigest: firstDigest},
			{MachineID: "mac", SessionID: "sess-1", ClientMsgID: "op-2", OwnerTypedText: followClean, ContentDigest: followDigest},
		}),
	}
	New(mh).Routes()

	w := httptest.NewRecorder()
	base.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/tracks/trip/conversations/sess-1/messages?limit=10", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET messages = %d %s", w.Code, w.Body.String())
	}
	var got assistantwire.TrackMessages
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Messages) != 4 {
		t.Fatalf("len(Messages) = %d, want 4", len(got.Messages))
	}
	want := []struct {
		origin assistantwire.AssistantMessageOrigin
		kind   assistantwire.AssistantMessageSenderKind
	}{
		{assistantwire.AssistantMessageOriginHumanDirect, assistantwire.AssistantMessageSenderHuman},
		{"", assistantwire.AssistantMessageSenderAgent},
		{assistantwire.AssistantMessageOriginHumanDirect, assistantwire.AssistantMessageSenderHuman},
		{"", ""},
	}
	for i, w := range want {
		if got.Messages[i].Origin != w.origin || got.Messages[i].SenderKind != w.kind {
			t.Errorf("msg[%d] (%q) = (%q, %q), want (%q, %q)", i, got.Messages[i].Text, got.Messages[i].Origin, got.Messages[i].SenderKind, w.origin, w.kind)
		}
	}
}
