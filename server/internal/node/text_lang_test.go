package node

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
)

// The paths that hand items to the hub mark replies: a transcript's pages and pushes (echoed), a runtime's pages
// (processRuntimeItemsPayload) and its pushes (markTextLangRaw); the hub only forwards text_lang.
func TestItemPathsToTheHubMarkReplyLanguage(t *testing.T) {
	const ja = "設定画面のレイアウトを整理して、よく使う項目を一番上に移動しました。" // i18n-ignore: reply language fixture.
	n := remoteTestNode(t)
	reply := func() []proto.Item {
		return []proto.Item{{ID: "u", Role: "user", Kind: proto.KindText, Text: ja}, {ID: "a", Role: "assistant", Kind: proto.KindText, Text: ja}}
	}
	if got := n.messages().Tag("s1", nil, reply()); got[0].TextLang != "" || got[1].TextLang != "ja" {
		t.Fatalf("transcript items: %+v", got)
	}
	page, _ := json.Marshal(map[string]any{"items": reply(), "has_more": false, "extra": "kept"})
	var out struct {
		Items []proto.Item `json:"items"`
		Extra string       `json:"extra"`
	}
	if err := json.Unmarshal(n.processRuntimeItemsPayload("s1", page, runtimeCallParams{}), &out); err != nil ||
		len(out.Items) != 2 || out.Items[1].TextLang != "ja" || out.Items[0].TextLang != "" || out.Extra != "kept" {
		t.Fatalf("runtime page: %+v (%v)", out, err)
	}
	out = struct {
		Items []proto.Item `json:"items"`
		Extra string       `json:"extra"`
	}{}
	if err := json.Unmarshal(stream.MarkTextLangRaw(page, "items"), &out); err != nil || out.Items[1].TextLang != "ja" || out.Extra != "kept" {
		t.Fatalf("runtime push: %+v (%v)", out, err)
	}
	noReply, _ := json.Marshal(map[string]any{"items": []proto.Item{{ID: "u", Role: "user", Kind: proto.KindText, Text: ja}}})
	if got := stream.MarkTextLangRaw(noReply, "items"); !bytes.Equal(got, noReply) {
		t.Fatalf("a batch without a reply was rewritten: %s", got)
	}
}
