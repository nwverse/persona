package stream

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Every reply of spec/fixtures/reply-language leaves the node with the language the fixture names (none when it
// names none), clipped ones read without the clip note; the web and the iPhone read the same file for the button.
func TestMarkTextLangFollowsTheReplyLanguageFixture(t *testing.T) {
	raw, err := os.ReadFile("../../../../../spec/fixtures/reply-language/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name  string `json:"name"`
			Input struct {
				Text     string `json:"text"`
				FullSize int    `json:"full_size"`
			} `json:"input"`
			Expected struct {
				Lang *string `json:"lang"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Cases) == 0 {
		t.Fatalf("cases: %v", err)
	}
	for _, c := range doc.Cases {
		got := []proto.Item{{ID: "a", Role: "assistant", Kind: proto.KindText, Text: c.Input.Text, FullSize: c.Input.FullSize}}
		MarkTextLang(got)
		want := ""
		if c.Expected.Lang != nil {
			want = *c.Expected.Lang
		}
		if got[0].TextLang != want {
			t.Errorf("%s: text_lang = %q, want %q", c.Name, got[0].TextLang, want)
		}
	}
}

// Only assistant text is marked: not the user's words, tool output, notices, or a quiet heartbeat the hub rewrites in
// the reader's language.
func TestMarkTextLangMarksOnlyReplies(t *testing.T) {
	const zh = "我把设置页的布局重新整理了一遍，常用的选项放到了最上面。" // i18n-ignore: reply language fixture.
	items := []proto.Item{
		{ID: "1", Role: "user", Kind: proto.KindText, Text: zh},
		{ID: "2", Role: "assistant", Kind: proto.KindToolResult, Text: zh},
		{ID: "3", Role: "assistant", Kind: proto.KindNotice, Text: zh},
		{ID: "4", Role: "assistant", Kind: proto.KindText, Text: zh, CodexHeartbeatQuiet: true},
		{ID: "5", Role: "assistant", Kind: proto.KindText, Text: zh},
	}
	MarkTextLang(items)
	for _, it := range items[:4] {
		if it.TextLang != "" {
			t.Errorf("item %s marked %q", it.ID, it.TextLang)
		}
	}
	if items[4].TextLang != "zh" {
		t.Errorf("reply: %q", items[4].TextLang)
	}
	if out, _ := json.Marshal(items[0]); bytes.Contains(out, []byte("text_lang")) {
		t.Errorf("an unmarked item carries text_lang: %s", out)
	}
}
