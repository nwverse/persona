package trackapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type fallbackTrackHost struct {
	*fakeMessageHost
	items    []proto.Item
	receipts conversationhistory.OwnerReceipts
}

func (m *fallbackTrackHost) TrackMessageItems(context.Context, proto.Session, int) ([]proto.Item, error) {
	return m.items, nil
}

func (m *fallbackTrackHost) TrackOwnerReceipts(context.Context, proto.Session) conversationhistory.OwnerReceipts {
	return m.receipts
}

func TestTrackMessagesBatchFallbackClaim(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	clean, digest, ok := assistantshare.PrepareOwnerTypedReceipt("Book the hotel")
	if !ok {
		t.Fatal("PrepareOwnerTypedReceipt failed")
	}
	base := &fakeHost{mux: http.NewServeMux()}
	mh := &fallbackTrackHost{
		fakeMessageHost: &fakeMessageHost{fakeHost: base},
		items: []proto.Item{
			// Historical item: no client_msg_id and no item_id, timestamped after the receipt entry.
			{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "Book the hotel"},
			{Seq: 2, TS: created.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Booked for Friday."},
		},
		receipts: conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{{
			MachineID: "mac", SessionID: "sess-1", ClientMsgID: "app-uuid-1",
			OwnerTypedText: clean, ContentDigest: digest, CreatedAt: created,
		}}),
	}
	New(base, WithMessages(mh)).Routes()

	w := httptest.NewRecorder()
	base.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/api/v1/assistant/tracks/trip/conversations/sess-1/messages?limit=10", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET messages = %d %s", w.Code, w.Body.String())
	}
	var got assistantwire.TrackMessages
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Messages) != 2 {
		t.Fatalf("len(Messages) = %d, want 2", len(got.Messages))
	}
	if got.Messages[0].Origin != assistantwire.AssistantMessageOriginHumanDirect ||
		got.Messages[0].SenderKind != assistantwire.AssistantMessageSenderHuman {
		t.Fatalf("user msg = (%q,%q), want human_direct/human", got.Messages[0].Origin, got.Messages[0].SenderKind)
	}
}

func TestTrackMessagesPartialPageDoesNotFallbackClaim(t *testing.T) {
	created := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	_, digest, ok := assistantshare.PrepareOwnerTypedReceipt("Latest page phrase")
	if !ok {
		t.Fatal("PrepareOwnerTypedReceipt failed")
	}
	base := &fakeHost{mux: http.NewServeMux()}
	mh := &receiptMessageHost{
		fakeMessageHost: &fakeMessageHost{fakeHost: base},
		items: []proto.Item{
			{Seq: 1, TS: created.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "Latest page phrase"},
		},
		receipts: conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{{
			MachineID: "mac", SessionID: "sess-1", ClientMsgID: "app-uuid-1",
			ContentDigest: digest, CreatedAt: created,
		}}),
	}
	New(base, WithMessages(mh)).Routes()
	w := httptest.NewRecorder()
	base.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/api/v1/assistant/tracks/trip/conversations/sess-1/messages?limit=10", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", w.Code, w.Body.String())
	}
	var got assistantwire.TrackMessages
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 || got.Messages[0].Origin != "" {
		t.Fatalf("partial track page must not fallback-claim: %+v", got.Messages)
	}
}
