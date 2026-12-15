package codexqueue_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

func TestEntryJSONAndAccessors(t *testing.T) {
	var e codexqueue.Entry
	raw := `{"id":"q1","clientUserMessageId":" cid-1 ","input":[{"type":"text","text":"line 1"},{"type":"text","text":"line 2"}]}`
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if e.ID() != "q1" || e.ClientMsgID() != "cid-1" || e.Text() != "line 1\nline 2" || !e.TextOnly() {
		t.Fatalf("got id=%q cid=%q text=%q textOnly=%v", e.ID(), e.ClientMsgID(), e.Text(), e.TextOnly())
	}

	var withImage codexqueue.Entry
	if err := json.Unmarshal([]byte(`{"id":"q2","client_id":"cid-2","input":[{"type":"text","text":"hi"},{"type":"image"}]}`), &withImage); err != nil {
		t.Fatalf("unmarshal image: %v", err)
	}
	if withImage.ClientMsgID() != "cid-2" || withImage.TextOnly() {
		t.Fatalf("got cid=%q textOnly=%v", withImage.ClientMsgID(), withImage.TextOnly())
	}

	synth := codexqueue.NewTextEntry("q3", "hello")
	if synth.ID() != "q3" || synth.Text() != "hello" || !synth.TextOnly() {
		t.Fatalf("NewTextEntry: id=%q text=%q textOnly=%v", synth.ID(), synth.Text(), synth.TextOnly())
	}
}

func TestPlanSendNow(t *testing.T) {
	type item struct {
		id, text string
		textOnly bool
	}
	plan := func(want string, items []item) (int, string) {
		idx, code, _ := codexqueue.PlanSendNow(want, len(items), func(i int) (string, string, bool) {
			return items[i].id, items[i].text, items[i].textOnly
		})
		return idx, code
	}

	entries := []item{
		{id: "q1", text: "first queued note", textOnly: true},
		{id: "q2", text: "second queued note", textOnly: true},
	}
	if idx, code := plan("first queued note", entries); code != "" || idx != 0 {
		t.Fatalf("unique match: idx=%d code=%q", idx, code)
	}
	if idx, code := plan("  ↳ second queued note\n", entries); code != "" || idx != 1 {
		t.Fatalf("normalized match: idx=%d code=%q", idx, code)
	}
	long := strings.Repeat("abcdefghij ", 10)
	if idx, code := plan(long[:40], []item{{id: "qlong", text: long, textOnly: true}}); code != "" || idx != 0 {
		t.Fatalf("prefix match: idx=%d code=%q", idx, code)
	}
	if _, code := plan("first queued note", nil); code != "send_now_unsupported" {
		t.Fatalf("empty queue code = %q", code)
	}
	if _, code := plan("", entries); code != "nothing_queued" {
		t.Fatalf("empty want code = %q", code)
	}
	if _, code := plan("not in queue", entries); code != "send_now_unrecognized" {
		t.Fatalf("no match code = %q", code)
	}
	if _, code := plan("same text", []item{{id: "a", text: "same text", textOnly: true}, {id: "b", text: "same text", textOnly: true}}); code != "send_now_unrecognized" {
		t.Fatalf("ambiguous code = %q", code)
	}
	if _, code := plan("same text", []item{{id: "", text: "same text", textOnly: true}}); code != "send_now_unrecognized" {
		t.Fatalf("empty id code = %q", code)
	}
	if _, code := plan("has image", []item{{id: "img", text: "has image", textOnly: false}}); code != "send_now_unsupported" {
		t.Fatalf("non-text code = %q", code)
	}
}

func TestTextMatches(t *testing.T) {
	cases := []struct {
		name string
		p, s string
		want bool
	}{
		{"equal", "hello", "hello", true},
		{"screen prefix", "↳ hello", "hello", true},
		{"whitespace", "  hello\n", "hello", true},
		{"different", "hello", "world", false},
		{"empty", "", "hello", false},
		{"short unrelated prefix rejected", "abc", "abcdefghijklmnop", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexqueue.TextMatches(tc.p, tc.s); got != tc.want {
				t.Fatalf("TextMatches(%q,%q)=%v want %v", tc.p, tc.s, got, tc.want)
			}
		})
	}
}
