package knowledge

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestBusItemsDocTitleForAccountSendsAccount(t *testing.T) {
	f := newFakeHub()
	var received struct {
		ID      string `json:"id"`
		URL     string `json:"url"`
		Account string `json:"account"`
	}
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsDocTitle, func(raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &received); err != nil {
			t.Fatal(err)
		}
		return map[string]any{"title": "Scoped title"}, nil
	})
	s := newKBService(t, f)
	items := BusItems{s: s, id: "example"}
	if title := items.DocTitleForAccount(context.Background(), "https://docs.example.test/docx/1", "account-a"); title != "Scoped title" {
		t.Fatalf("title = %q, want scoped response", title)
	}
	if received.ID != "example" || received.URL != "https://docs.example.test/docx/1" || received.Account != "account-a" {
		t.Fatalf("doc_title call params = %+v", received)
	}
}
