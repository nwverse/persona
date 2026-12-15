package lark

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func sampleCatalog() assistantwire.ChatModelCatalog {
	a := proto.ExecutionSpec{Runtime: "claude", Channel: "connection-one", Model: "m1"}
	b := proto.ExecutionSpec{Runtime: "codex", Channel: "connection-two", Model: "m2"}
	cat := assistantwire.ChatModelCatalog{Current: b, Efforts: []string{"ultra", "auto", "high"}, Choices: []proto.CombinationVerdict{
		{Spec: a}, {Spec: b, Level: proto.CombinationBlocked, Alternatives: []proto.ExecutionSpec{a}},
	}}
	for _, name := range []string{"opus", "sonnet", "haiku", "fable", "claude", "agent", "compact", "help"} {
		cat.Aliases = append(cat.Aliases, assistantwire.ChatModelAlias{Name: name, Spec: a})
	}
	return cat
}

func TestModelCommand(t *testing.T) {
	cat := sampleCatalog()
	want := cat.Choices[0].Spec
	want.Effort = "ultra"
	for _, text := range []string{
		"／模型 ULTRA @connection-one m1 Claude -- high  value\nnext", // i18n-ignore: command input
		"/model claude m1 via:connection-one ultra\nhigh  value\nnext",
		"/fable ultra claude " + channelSelector(want.Channel) + " -- high  value\nnext",
		"/model ultra opus -- high  value\nnext",
	} {
		c, ok := modelCommandFor(text, cat)
		if !ok || c.problem != "" || c.patch != want || c.body != "high  value\nnext" {
			t.Errorf("%q: %+v", text, c)
		}
	}
	for _, name := range []string{"fable", "opus", "sonnet", "haiku", "claude"} {
		c, ok := modelCommandFor("/"+name+" explain this", cat)
		if !ok || c.patch != cat.Choices[0].Spec || c.body != "explain this" {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/rt", "／model", "/模型"} { // i18n-ignore: command input
		if c, ok := modelCommandFor(text, cat); !ok || !c.query {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/model reset", "/model default", "/模型 重置"} { // i18n-ignore: command input
		if c, ok := modelCommandFor(text, cat); !ok || !c.reset || c.problem != "" {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/agent", "/compact", "/plan", "/help", "/other", "//other", "// TODO", "ordinary"} {
		if _, ok := modelCommandFor(text, cat); ok {
			t.Fatal(text)
		}
	}
	for _, text := range []string{"//rt", "//model high", "//opus  hello"} {
		if c, ok := modelCommandFor(text, cat); !ok || !c.literal || c.body != text[1:] {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/model low", "/model bogus", "/model high auto", "/model high bogus -- hello", "/model reset m1", "/model @unknown", "/opus m2", "/model -- hello", "/rt hello"} {
		if c, ok := modelCommandFor(text, cat); !ok || c.problem == "" {
			t.Fatalf("%q: %+v", text, c)
		}
	}
	cat.Aliases = append(cat.Aliases, assistantwire.ChatModelAlias{Name: "opus", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "another", Model: "m3"}})
	if c, _ := modelCommandFor("/opus", cat); c.problem != conflictingModel {
		t.Fatal(c)
	}
	if c, _ := modelCommandFor("/opus @connection-one", cat); c.patch.Model != "m1" {
		t.Fatal(c)
	}
}

type modelChat struct {
	s       *Service
	ev      botcard.MessageEvent
	st      FeishuStatus
	notes   []string
	queries []assistantwire.ChatModelQuery
	changes []assistantwire.ChatModelSwitchReq
	outcome assistantwire.ChatSwitchOutcome
}

func newModelChat(t *testing.T) *modelChat {
	f := newFakeHub()
	s := newTestService(t, f)
	m := &modelChat{s: s, outcome: assistantwire.ChatSwitched}
	s.lang = "en"
	s.ch().main = "main"
	s.chat().setBotCurrent(botTarget{Kind: targetMain})
	m.ev.Sender.SenderType, m.ev.Sender.SenderID.OpenID = "user", "owner"
	m.ev.Message.ChatType, m.ev.Message.ChatID, m.ev.Message.ThreadID = "group", testChat, testThread
	m.st = FeishuStatus{Owner: "owner", Features: FeishuFeatures{Main: true, Agents: true}, TopicSpaces: map[string]string{testChat: "sample"}}
	s.ch().catalog = func(q assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
		if q.IncludeListed || q.Candidate != "" {
			t.Fatal(q)
		}
		m.queries = append(m.queries, q)
		return sampleCatalog(), nil
	}
	s.ch().switchModel = func(q assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error) {
		if string(q.MessageID) != m.ev.Message.MessageID {
			t.Fatal(q)
		}
		m.changes = append(m.changes, q)
		a := sampleCatalog().Choices[0].Spec
		return assistantwire.ChatModelSwitchResult{Outcome: m.outcome, ReasonKey: "assistant-feishu_cards.model_cooling", Alternatives: []proto.ExecutionSpec{a, a, a, a}}, nil
	}
	f.answerApp(AppFeishu, FeishuText, func(raw json.RawMessage) (any, error) {
		var p struct{ Text string }
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		m.notes = append(m.notes, p.Text)
		return struct{}{}, nil
	})
	f.answerApp(AppFeishu, FeishuResource, func(json.RawMessage) (any, error) {
		return map[string]any{"data": []byte("sample"), "mime": "image/png"}, nil
	})
	return m
}

func (m *modelChat) send(text string, image bool) {
	msg := &m.ev.Message
	msg.MessageID += "x"
	if image {
		msg.MessageType = "post"
		msg.Content = fmt.Sprintf(`{"content":[[{"tag":"text","text":%q},{"tag":"img","image_key":"sample"}]]}`, text)
	} else {
		msg.MessageType = "text"
		msg.Content = fmt.Sprintf(`{"text":%q}`, text)
	}
	m.s.chat().feishuMessage(m.ev, m.st, "")
}

func TestModelFirstTopic(t *testing.T) {
	m := newModelChat(t)
	m.send("/rt", false)
	if len(m.notes) != 1 || len(m.queries) != 1 {
		t.Fatal(m.notes, m.queries)
	}
	q := m.queries[0].Target
	if q.Space != "sample" || q.MachineID != "server" || q.SessionID != "" {
		t.Fatal(q)
	}
	for _, part := range []string{"Unavailable", "→ claude", "/fable", "ultra", "m2"} {
		if !strings.Contains(m.notes[0], part) || strings.Contains(m.notes[0], "connection-") {
			t.Fatal(m.notes)
		}
	}
	m.send("/model high", false)
	m.send("/opus", false)
	if len(m.notes) != 3 || len(m.s.ch().started) != 0 || len(m.changes) != 0 {
		t.Fatal(m.notes, m.changes)
	}
	if _, ok := m.s.chat().topicSession(t.Context(), testChat, testThread); ok {
		t.Fatal("empty binding")
	}
	m.send("/model ultra m1 claude @connection-one hello", false)
	m.send("/fable", true)
	runs := m.s.ch().started
	if len(runs) != 2 || runs[0].start == nil || runs[0].start.Effort != "ultra" || stripContext(runs[0].text) != "hello" || runs[0].t.Space != "sample" || runs[1].start == nil || runs[1].start.Model != "m1" || len(runs[1].images) != 1 {
		t.Fatal(runs)
	}
	m.s.ch().startErr = i18n.Err("assistant-feishu_cards.model_signin")
	m.send("/opus hello", false)
	if _, ok := m.s.chat().topicSession(t.Context(), testChat, testThread); ok || !strings.Contains(m.notes[len(m.notes)-1], "Sign in") {
		t.Fatal(m.notes)
	}
}

func TestModelBoundDelivery(t *testing.T) {
	for _, outcome := range []assistantwire.ChatSwitchOutcome{assistantwire.ChatSwitched, assistantwire.ChatSwitching, assistantwire.ChatQueued, assistantwire.ChatRefused, "unknown"} {
		t.Run(string(outcome), func(t *testing.T) {
			m := newModelChat(t)
			m.s.chat().rememberTopicSession(t.Context(), testChat, testThread, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "side"}, "")
			m.outcome = outcome
			m.send("/rt", false)
			m.send("/opus high -- hello", true)
			if len(m.notes) != 2 || len(m.changes) != 1 || m.changes[0].Target.SessionID != "side" || m.changes[0].Patch.Effort != "high" {
				t.Fatal(m.notes, m.changes)
			}
			runs := m.s.ch().started
			if outcome == assistantwire.ChatSwitched || outcome == assistantwire.ChatSwitching {
				if len(runs) != 1 || runs[0].start != nil || runs[0].rt.Session.SessionID != "side" || len(runs[0].images) != 1 || !strings.HasPrefix(stripContext(runs[0].text), "hello") {
					t.Fatal(runs)
				}
			} else if len(runs) != 0 || !strings.Contains(m.notes[1], "not sent") {
				t.Fatal(m.notes, runs)
			}
			if outcome == assistantwire.ChatRefused && (strings.Count(m.notes[1], "→") != 3 || strings.Contains(m.notes[1], "connection-one")) {
				t.Fatal(m.notes)
			}
		})
	}
}

func TestModelPrivateTarget(t *testing.T) {
	m := newModelChat(t)
	m.ev.Message.ChatType = "p2p"
	m.send("/model reset", false)
	m.ev.Message.ParentID = "parent"
	m.s.chat().rememberBotThread("parent", botTarget{Kind: targetPersona, SessionID: "side"}, "")
	m.send("/rt", false)
	m.send("/fable hello", false)
	m.send("//model high", false)
	m.send("/compact", false)
	if len(m.changes) != 2 || !m.changes[0].Reset || m.changes[0].Target.SessionID != "main" || m.changes[1].Target.SessionID != "side" || m.queries[1].Target.SessionID != "side" {
		t.Fatal(m.changes)
	}
	runs := m.s.ch().started
	if len(runs) != 3 || stripContext(runs[0].text) != "hello" || stripContext(runs[1].text) != "/model high" || stripContext(runs[2].text) != "/compact" {
		t.Fatal(runs)
	}
	m.ev.Message.ParentID = ""
	m.s.chat().setBotCurrent(botTarget{Kind: targetAgent, MachineID: "server", SessionID: "agent"})
	m.send("/model high", false)
	if len(m.s.ch().started) != 4 || len(m.changes) != 2 {
		t.Fatal(m.changes)
	}
}

func TestModelTodoDecision(t *testing.T) {
	m := newModelChat(t)
	d := m.s.ch()
	d.todoOf = func(string, string) (assistantwire.ChatTodo, bool) { return assistantwire.ChatTodo{ID: "todo"}, true }
	d.sessions = map[string][]proto.Session{"server": {{SessionID: "side"}}}
	d.routes = []botTarget{{Kind: targetPersona, SessionID: "side"}}
	var decisions []string
	d.decision = func(_, text, _ string) string {
		decisions = append(decisions, text)
		return assistantwire.DecisionNoted
	}
	m.send("/rt", false)
	m.send("/model high", false)
	m.send("/opus hello", false)
	m.send("ordinary", false)
	if len(decisions) != 1 || decisions[0] != "ordinary" || len(m.changes) != 2 || len(d.started) != 2 {
		t.Fatal(decisions, m.changes, d.started)
	}
	d.routes = append([]botTarget{{Kind: targetAgent, MachineID: "server", SessionID: "agent"}}, d.routes...)
	m.send("/model high", false)
	if len(decisions) != 2 || len(m.changes) != 2 {
		t.Fatal(decisions, m.changes)
	}
}
