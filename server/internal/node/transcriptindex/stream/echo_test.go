package stream

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func echoItems(t *testing.T, lines ...string) []proto.Item {
	t.Helper()
	var meta transcript.Meta
	var out []proto.Item
	for i, l := range lines {
		out = append(out, transcript.ParseLine(i+1, []byte(l), &meta)...)
	}
	return out
}

func userLine(uuid string, at time.Time, content string) string {
	b, _ := json.Marshal(content)
	return fmt.Sprintf(`{"type":"user","uuid":%q,"timestamp":%q,"message":{"role":"user","content":%s}}`, uuid, at.UTC().Format(time.RFC3339Nano), b)
}

func userBlocks(uuid string, at time.Time, blocks string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"timestamp":%q,"message":{"role":"user","content":%s}}`, uuid, at.UTC().Format(time.RFC3339Nano), blocks)
}

func queuedLine(uuid string, at time.Time, prompt string) string {
	b, _ := json.Marshal(prompt)
	return fmt.Sprintf(`{"type":"attachment","uuid":%q,"timestamp":%q,"attachment":{"type":"queued_command","prompt":%s,"commandMode":"prompt","origin":{"kind":"human"}}}`, uuid, at.UTC().Format(time.RFC3339Nano), b)
}

func assistantLine(uuid string, at time.Time, text string) string {
	b, _ := json.Marshal(text)
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%s}]}}`, uuid, at.UTC().Format(time.RFC3339Nano), b)
}

func tagsOf(items []proto.Item) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		if it.ClientMsgID != "" {
			out[it.ID] = it.ClientMsgID
		}
	}
	return out
}

func sameTags(t *testing.T, got []proto.Item, want map[string]string) {
	t.Helper()
	g := tagsOf(got)
	if len(g) != len(want) {
		t.Fatalf("tags %v, want %v", g, want)
	}
	for id, c := range want {
		if g[id] != c {
			t.Fatalf("tags %v, want %v", g, want)
		}
	}
}

func TestEchoRuntimeRebindsToNativeLineWithClientMessageID(t *testing.T) {
	var log transcriptindex.EchoLog
	at := time.Now()
	log.Expect(transcriptindex.EchoRecord{SessionID: "agy-session", ClientMsgID: "sent", Text: "Check this", Images: 1, SentAt: at})
	live := []proto.Item{{ID: "1@live#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "sent"}}
	if found := log.Match("agy-session", transcriptindex.EchoInRuntime, live); len(found) != 1 || found[0].Line != "1@live" {
		t.Fatalf("live match: %+v", found)
	}
	native := []proto.Item{
		{ID: "2@native#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "/plan Check this", ClientMsgID: "sent"},
		{ID: "2@native#media0", Seq: 2, Role: "user", Kind: proto.KindImage},
	}
	if found := log.Match("agy-session", transcriptindex.EchoInRuntime, native); len(found) != 1 || found[0].Line != "2@native" {
		t.Fatalf("native match: %+v", found)
	}
	sameTags(t, log.Tag("agy-session", transcriptindex.EchoInRuntime, native), map[string]string{"2@native#0": "sent", "2@native#media0": "sent"})
	if found := log.Match("agy-session", transcriptindex.EchoInRuntime, native); len(found) != 0 {
		t.Fatalf("already matched: %+v", found)
	}
}

// Two sends with the same words ("continue") are tied to their own lines, in the order sent; a line from before the send
// (an older "continue") and one typed at the computer with other words get nothing.
func TestEchoTiesSendsInOrder(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "A", Text: "继续", SentAt: t0, AfterSeq: 1})
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "B", Text: "继续", SentAt: t0.Add(time.Second), AfterSeq: 1})
	items := echoItems(t,
		userLine("old", t0.Add(-time.Minute), "继续"),
		userLine("mine1", t0.Add(time.Second), "继续"),
		userLine("desk", t0.Add(2*time.Second), "我在电脑上打的"),
		assistantLine("a1", t0.Add(3*time.Second), "好的"),
		userLine("mine2", t0.Add(4*time.Second), "继续"),
	)
	from, ok := l.WaitingFrom("s", transcriptindex.EchoInTranscript)
	if !ok || from != 1 {
		t.Fatalf("waiting from %d %v", from, ok)
	}
	found := l.Match("s", transcriptindex.EchoInTranscript, items[1:])
	if len(found) != 2 || found[0].Line != "mine1" || found[1].Line != "mine2" {
		t.Fatalf("found %+v", found)
	}
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), map[string]string{"mine1#0": "A", "mine2#0": "B"})
	if _, ok := l.WaitingFrom("s", transcriptindex.EchoInTranscript); ok {
		t.Fatal("nothing should be expected any more")
	}
	if got := l.Tag("other", transcriptindex.EchoInTranscript, items); len(tagsOf(got)) != 0 {
		t.Fatalf("another session's items tagged: %v", tagsOf(got))
	}
}

// A message with a picture is one line, several items: every one of them carries the id. Claude's [Image #n] chip and
// the phone's line breaks do not stop the words fitting.
func TestEchoTagsEveryItemOfTheLine(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "P", Text: "看一下这个报错，\n是不是构建脚本的问题", Images: 1, SentAt: t0})
	items := echoItems(t, userBlocks("u1", t0.Add(time.Second),
		`[{"type":"text","text":"[Image #1] 看一下这个报错， 是不是构建脚本的问题"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]`))
	if len(items) < 2 {
		t.Fatalf("want words and a picture, got %+v", items)
	}
	l.Match("s", transcriptindex.EchoInTranscript, items)
	want := map[string]string{}
	for _, it := range items {
		want[it.ID] = "P"
	}
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), want)
}

// Input typed while the agent works comes back as a queued_command attachment: that is the copy too.
func TestEchoTiesAQueuedMessage(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "Q", Text: "顺便把测试也跑一下", SentAt: t0, AfterSeq: 1})
	items := echoItems(t,
		assistantLine("a0", t0.Add(-time.Second), "正在改"),
		queuedLine("q1", t0.Add(30*time.Second), "顺便把测试也跑一下"),
	)
	l.Match("s", transcriptindex.EchoInTranscript, items)
	got := l.Tag("s", transcriptindex.EchoInTranscript, items)
	sameTags(t, got, map[string]string{"q1#0": "Q"})
	if !got[1].Queued {
		t.Fatalf("not the queued item: %+v", got[1])
	}
}

// /compact leaves no user line, only the notice it became: that notice is its copy. A message that leaves nothing
// (or something else) is never tied, and stops being looked for after transcriptindex.EchoWithin.
func TestEchoTiesCompactToItsNotice(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "C", Text: "/compact", SentAt: t0})
	items := echoItems(t, userLine("c1", t0.Add(time.Second), "<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args></command-args>"))
	if len(items) != 1 || items[0].Kind != proto.KindNotice {
		t.Fatalf("want a notice, got %+v", items)
	}
	l.Match("s", transcriptindex.EchoInTranscript, items)
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), map[string]string{"c1#0": "C"})

	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "C2", Text: "/compact focus on auth tests", SentAt: t0})
	withArgs := echoItems(t, userLine("c2", t0.Add(2*time.Second), "<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args>focus on auth tests</command-args>"))
	if len(withArgs) != 1 || withArgs[0].Kind != proto.KindNotice {
		t.Fatalf("want a notice for /compact with args, got %+v", withArgs)
	}
	l.Match("s", transcriptindex.EchoInTranscript, withArgs)
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, withArgs), map[string]string{"c2#0": "C2"})

	var other transcriptindex.EchoLog
	other.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "C3", Text: "/compact-other", SentAt: t0})
	if found := other.Match("s", transcriptindex.EchoInTranscript, withArgs); len(found) != 0 {
		t.Fatalf("unrelated /compact-other must not tie to CompactNotice: %+v", found)
	}

	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "gone", Text: "/clear", SentAt: t0.Add(-transcriptindex.EchoWithin - time.Minute)})
	if from, ok := l.WaitingFrom("s", transcriptindex.EchoInTranscript); ok {
		t.Fatalf("an expired send is still looked for from %d", from)
	}
}

// Rewritten words do not fit (the apps fall back to theirs), a short text must be the same, a long one only its
// start (the page cuts long texts); lines from before the send by the clock are not it.
func TestEchoFits(t *testing.T) {
	t0 := time.Now()
	long := "请把 server/internal/node 里的发送流程重新梳理一遍，写成文档"
	cases := []struct {
		name string
		sent string
		line string
		at   time.Time
		want bool
	}{
		{"same", "好", "好", t0, true},
		{"short text inside another", "好", "好的，我先看看日志", t0, false},
		{"long text cut by the page", long, "请把 server/internal/node 里的发送\n…（已截断，共 9999 字节）", t0, true},
		{"other words", "帮我看看构建", "完全不同的一句话", t0, false},
		{"pasted wrapper", "第一行\n第二行很长很长很长很长", `<pasted_content id="a1">第一行 第二行很长很长很长很长</pasted_content id="a1">`, t0, true},
		{"written before the send", "继续", "继续", t0.Add(-time.Minute), false},
		{"a command with the arguments its picker chose", "/model", "<command-name>/model</command-name>\n<command-args>opus</command-args>", t0, true},
		{"a command is not another one", "/mod", "<command-name>/model</command-name>\n<command-args>opus</command-args>", t0, false},
		{"hook context on the user's line", "部署到测试环境", "<system-reminder>\nhook says hi\n</system-reminder>\n部署到测试环境", t0, true},
		{"controls pasted inert", "go\x1b[201~\x1b[Z", "go<ESC>[201~<ESC>[Z", t0, true},
		{"controls a runtime kept", "看看\x03构建", "看看\x03构建", t0, true},
		{"inert controls are not other words", "go\x1b[201~", "go<ESC>[202~", t0, false},
	}
	for _, c := range cases {
		var l transcriptindex.EchoLog
		l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "x", Text: c.sent, SentAt: t0})
		found := l.Match("s", transcriptindex.EchoInTranscript, echoItems(t, userLine("u", c.at, c.line)))
		if got := len(found) == 1; got != c.want {
			t.Errorf("%s: tied %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEchoMatchesWithAutomaticPromptContext(t *testing.T) {
	for _, lang := range []struct{ segment, relay string }{
		{"en", "English"}, {"zh-Hans", "简体中文"}, {"ja", "日本語"},
	} {
		relay := prompts.RenderRelayLater(prompts.RelayLater{
			Language: lang.relay,
			Items:    []prompts.RelayLaterItem{{FromTitle: "Background chat", Text: "An external note", External: true}},
		})
		segment := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: lang.segment, Summary: "Earlier work"})
		for _, tc := range []struct{ name, block string }{{"relay", relay}, {"segment", segment}} {
			t.Run(lang.segment+"/"+tc.name, func(t *testing.T) {
				const user = "Please check the invoice."
				raw := tc.block + "\n" + user
				now := time.Now()
				for _, pair := range []struct{ sent, received string }{{raw, user}, {user, raw}} {
					var log transcriptindex.EchoLog
					log.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "sent", Text: pair.sent, SentAt: now})
					items := []proto.Item{{ID: "line#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: pair.received}}
					log.Match("s", transcriptindex.EchoInTranscript, items)
					sameTags(t, log.Tag("s", transcriptindex.EchoInTranscript, items), map[string]string{"line#0": "sent"})
				}
				history := agytranscript.MapHistory([]agytranscript.AgyStep{*agytranscript.NewAgyStep().SetType("USER_INPUT").SetContent(raw).SetKey("line").SetSeq(1)}, now, nil)
				if len(history.Items()) != 1 || history.Items()[0].Text != user {
					t.Errorf("Antigravity history did not emit only %q", user)
				}
			})
		}
	}
}

func TestEchoKeepsUserContextInMatching(t *testing.T) {
	canonical := strings.TrimSpace(prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "en", Summary: "Quoted work"}))
	for _, context := range []string{
		strings.Replace(canonical, `url=""`, `url="https://example.com/quote"`, 1),
		`<persona-context kind="context" title="Conversation continuity" url="">My continuation notes</persona-context>`,
		prompts.RenderSessionHandoff("User chose to carry this conversation over", nil),
	} {
		const user = "Please check the invoice."
		raw := context + "\n" + user
		now := time.Now()
		var log transcriptindex.EchoLog
		log.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "sent", Text: user, SentAt: now})
		item := proto.Item{ID: "line#0", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: raw}
		if found := log.Match("s", transcriptindex.EchoInTranscript, []proto.Item{item}); len(found) != 0 {
			t.Errorf("echo matched a bare send to a line where the user included context %q", context)
		}
	}
}

func TestAgyAutomaticHandoffKeepsCompactText(t *testing.T) {
	const user = "/compact notes"
	raw := prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "en", Summary: "Earlier work", Text: user})
	history := agytranscript.MapHistory([]agytranscript.AgyStep{*agytranscript.NewAgyStep().SetType("USER_INPUT").SetContent(raw).SetKey("line").SetSeq(1)}, time.Now(), nil)
	if len(history.Items()) != 1 || history.Items()[0].Kind != proto.KindText || history.Items()[0].Text != user {
		t.Fatalf("expected a user message containing %q", user)
	}
}

// Lines looked at and passed over are not looked at again: a later push only reads what is new.
func TestEchoScansEachLineOnce(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "x", Text: "第三条消息的内容在这里", SentAt: t0})
	first := echoItems(t, userLine("u1", t0, "别的"), userLine("u2", t0, "也是别的"))
	if found := l.Match("s", transcriptindex.EchoInTranscript, first); len(found) != 0 {
		t.Fatalf("found %+v", found)
	}
	if from, _ := l.WaitingFrom("s", transcriptindex.EchoInTranscript); from != 2 {
		t.Fatalf("waiting from %d, want 2", from)
	}
}

// echoHub records what the node notifies the hub of.

func TestA2ARuntimeEchoKeepsPeerSourceAfterRestore(t *testing.T) {
	record, err := json.Marshal(transcriptindex.EchoRecord{
		SessionID: "session", ClientMsgID: "a2a-message", Line: "line", In: transcriptindex.EchoInRuntime, SentAt: time.Now(),
		Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer", Title: "computer/peer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var restored transcriptindex.EchoRecord
	if err := json.Unmarshal(record, &restored); err != nil {
		t.Fatal(err)
	}
	n := Messages{echoes: &transcriptindex.EchoLog{}}
	n.Restore([]transcriptindex.EchoRecord{restored})
	raw := n.Raw("session", json.RawMessage(`{"items":[{"id":"line#0","seq":1,"role":"user","kind":"text","text":"Peer request","client_msg_id":"a2a-message"}]}`), "items")
	var page struct{ Items []proto.Item }
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("unexpected page %s: %v", raw, err)
	}
	if got := prompts.ItemSource(page.Items[0]); got == nil || *got != *restored.Source {
		t.Fatalf("A2A echo lost peer provenance: %+v", page.Items[0])
	}
}

// Codex writes a message as one UserMessage item, its pictures as paths under the words (a message sent mid-turn
// when the turn ends): tied all the same.
func TestEchoTiesACodexMessage(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "X", Text: "这张截图里的按钮为什么换行了", Images: 1, SentAt: t0})
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "Y", Images: 1, SentAt: t0.Add(time.Second)})
	at := t0.Add(time.Minute).UTC().Format(time.RFC3339Nano)
	items := echoItems(t,
		`{"timestamp":"`+at+`","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"um1","content":[{"type":"text","text":"这张截图里的按钮为什么换行了"},{"type":"local_image","path":"/tmp/a.jpg"}]}}}`,
		`{"timestamp":"`+at+`","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"um2","content":[{"type":"local_image","path":"/tmp/b.jpg"}]}}}`,
	)
	l.Match("s", transcriptindex.EchoInTranscript, items)
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), map[string]string{"um1#0": "X", "um2#0": "Y"})
}

// A runtime that put the client_msg_id on its own item is taken at its word: that line is the record's, and no other
// record takes it by its words.
func TestEchoKeepsARuntimesOwnTie(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "A", Text: "继续", SentAt: t0})
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "B", Text: "继续", SentAt: t0.Add(time.Second)})
	items := []proto.Item{
		{ID: "r1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "继续", ClientMsgID: "B"},
		{ID: "r2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "继续"},
	}
	found := l.Match("s", transcriptindex.EchoInTranscript, items)
	if len(found) != 2 {
		t.Fatalf("found %+v", found)
	}
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), map[string]string{"r1": "B", "r2": "A"})
}

// A record sent or found while a runtime's session read its runtime's own items is looked for again in the transcript
// those stood in for (#8358), from the start: the runtime's seqs (40, 41) count further than the transcript's. Found
// there, it stays: a batch of the runtime's own matched after that does not take it back.
func TestEchoFollowsTheSessionToItsTranscript(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "A", Text: "run the tests please", SentAt: t0, AfterSeq: 40, In: transcriptindex.EchoInRuntime})
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "B", Text: "and then deploy", SentAt: t0.Add(time.Second), AfterSeq: 41, In: transcriptindex.EchoInRuntime})
	own := []proto.Item{{ID: "41#0", Seq: 41, Role: "user", Kind: proto.KindText, Text: "run the tests please", ClientMsgID: "A"}}
	if found := l.Match("s", transcriptindex.EchoInRuntime, own); len(found) != 1 || found[0].Line != "41" {
		t.Fatalf("found among the runtime's items: %+v", found)
	}
	items := echoItems(t,
		userLine("u1", t0.Add(time.Second), "run the tests please"),
		assistantLine("a1", t0.Add(2*time.Second), "running them"),
		userLine("u2", t0.Add(3*time.Second), "and then deploy"),
	)
	if from, ok := l.WaitingFrom("s", transcriptindex.EchoInTranscript); !ok || from != 0 {
		t.Fatalf("waiting in the transcript from %d %v", from, ok)
	}
	if found := l.Match("s", transcriptindex.EchoInTranscript, items); len(found) != 2 {
		t.Fatalf("found in the transcript: %+v", found)
	}
	want := map[string]string{"u1#0": "A", "u2#0": "B"}
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), want)
	l.Match("s", transcriptindex.EchoInRuntime, own)
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), want)
	if _, ok := l.WaitingFrom("s", transcriptindex.EchoInTranscript); ok {
		t.Fatal("still expected in the transcript")
	}
}

// Records a hub hands back from a node before #8358 say nothing of where they count: their lines are tagged wherever
// the session's items come from, as then, and none of them moves. A record still expected is found where its words
// are, and counts there from then on.
func TestEchoKeepsRecordsFromBefore(t *testing.T) {
	t0 := time.Now()
	var l transcriptindex.EchoLog
	for _, r := range []transcriptindex.EchoRecord{
		{SessionID: "s", ClientMsgID: "R", Text: "run the tests please", SentAt: t0, Line: "41"}, // among a runtime's items
		{SessionID: "s", ClientMsgID: "T", Text: "and then deploy", SentAt: t0.Add(time.Second), Line: "u2"},
		{SessionID: "s", ClientMsgID: "W", Text: "thanks", SentAt: t0.Add(2 * time.Second), AfterSeq: 2},
	} {
		l.Expect(r)
	}
	own := []proto.Item{{ID: "41#0", Seq: 41, Role: "user", Kind: proto.KindText, Text: "run the tests please"}}
	items := echoItems(t,
		userLine("u1", t0.Add(time.Second), "run the tests please"),
		userLine("u2", t0.Add(2*time.Second), "and then deploy"),
		userLine("u3", t0.Add(3*time.Second), "thanks"),
	)
	if found := l.Match("s", transcriptindex.EchoInTranscript, items); len(found) != 1 || found[0].ClientMsgID != "W" || found[0].In != transcriptindex.EchoInTranscript {
		t.Fatalf("found in the transcript: %+v", found)
	}
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), map[string]string{"u2#0": "T", "u3#0": "W"})
	l.Match("s", transcriptindex.EchoInRuntime, own)
	sameTags(t, l.Tag("s", transcriptindex.EchoInRuntime, own), map[string]string{"41#0": "R"})
	sameTags(t, l.Tag("s", transcriptindex.EchoInTranscript, items), map[string]string{"u2#0": "T", "u3#0": "W"})
}
