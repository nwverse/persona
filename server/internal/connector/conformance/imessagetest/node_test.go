package imessagetest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/imessagewire"
)

// Exercise the standalone extensions/imessage reader parity fixtures with the host's independent
// decoder (imessagewire). Re-encoding catches dropped fields, cursor changes and differences
// between empty and absent lists across the host/extension contract boundary.
func TestReaderPagesMatchHostContract(t *testing.T) {
	parityDir := filepath.Join(RepoRoot(t), "extensions", "imessage", "testdata", "parity", "reader")
	readResult := func(name string) json.RawMessage {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(parityDir, name+".json"))
		if err != nil {
			t.Fatalf("read parity fixture %s: %v", name, err)
		}
		var env struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || len(env.Result) == 0 {
			t.Fatalf("decode parity fixture %s: %v", name, err)
		}
		return env.Result
	}
	checkRoundTrip := func(name string, raw json.RawMessage, host any) {
		t.Helper()
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			t.Fatalf("%s compact: %v", name, err)
		}
		if err := json.Unmarshal(compact.Bytes(), host); err != nil {
			t.Fatalf("%s decode into %T: %v", name, host, err)
		}
		got, err := json.Marshal(host)
		if err != nil || !bytes.Equal(compact.Bytes(), got) {
			t.Fatalf("%s changed in host contract %T:\nwant: %s\ngot:  %s (%v)", name, host, compact.Bytes(), got, err)
		}
	}

	// connector.list: ReaderList carrying ReaderStatus.
	checkRoundTrip("list_mac", readResult("list_mac"), &imessagewire.ReaderList{})
	checkRoundTrip("list_not_mac", readResult("list_not_mac"), &imessagewire.ReaderList{})

	// connector.chats: ChatsPage with pagination cursor and valid chat IDs.
	var chats imessagewire.ChatsPage
	checkRoundTrip("chats_small", readResult("chats_small"), &chats)
	if len(chats.Chats) != 2 || !chats.More || chats.Before == "" {
		t.Fatalf("chats_small = %+v", chats)
	}
	for _, ch := range chats.Chats {
		if !imessagewire.ValidChat(ch.ID) {
			t.Fatalf("host rejected conversation ID %q", ch.ID)
		}
		checkRoundTrip("older_"+ch.ID, readResult("older_"+ch.ID), &imessagewire.MessagesPage{})
	}
}
