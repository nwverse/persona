package mentions

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
)

func decodeItem(t *testing.T, raw string) botcard.Item {
	t.Helper()
	var item botcard.Item
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func TestConvertItemsPreservesUnionAndUserID(t *testing.T) {
	items := convertItems([]botcard.Item{
		decodeItem(t, `{"message_id":"om_union","mentions":[{"key":"@_user_1","id":"on_bot","id_type":"union_id","name":"Persona"}]}`),
		decodeItem(t, `{"message_id":"om_user","mentions":[{"key":"@_user_2","id":"u_bot","id_type":"user_id","name":"Persona"}]}`),
	})
	if got := items[0].Mentions()[0].UnionID(); got != "on_bot" {
		t.Fatalf("union id lost: %q", got)
	}
	if got := items[1].Mentions()[0].UserID(); got != "u_bot" {
		t.Fatalf("user id lost: %q", got)
	}
}

func TestConvertEventPreservesAllIDTypes(t *testing.T) {
	ev := botcard.MessageEvent{}
	ev.Message.Mentions = []botcard.Mention{{
		Key: "@_user_1", Name: "Persona",
		ID: botcard.UserID{OpenID: "ou_bot", UnionID: "on_bot", UserID: "u_bot"},
	}}
	got := convertEvent(ev)
	m := got.Mentions()[0]
	if m.OpenID() != "ou_bot" || m.UnionID() != "on_bot" || m.UserID() != "u_bot" {
		t.Fatalf("event ids not preserved: %+v", m)
	}
}
