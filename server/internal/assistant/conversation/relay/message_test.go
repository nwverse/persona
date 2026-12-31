package relay

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
)

// @ relay_cas_head_test.go 22
func TestRelayHeadValueSurvivesJSON(t *testing.T) {
	now := time.Now()
	msg := Message{From: "source", Text: "payload", At: now, QueuedAt: now, DecisionAt: now, Due: now, LookBy: now,
		Quote: &quoteverify.Request{BriefRequest: briefs.BriefRequest{Text: "quoted", At: now, Via: []string{"source"}}},
		Chat:  &ChatReply{Sent: now, IDs: []string{"message"}}}
	clone := viaJSON(t, msg)
	failIf(t, !SameValue(msg, clone) || !SameHeadContent(msg, clone), "JSON clone changed value identity")
	clone.At = clone.At.In(time.FixedZone("other", 3600))
	clone.LookBy = clone.LookBy.In(time.FixedZone("look-by-zone", -3600))
	failIf(t, !SameValue(msg, clone), "equivalent instant changed identity")
	clone.TriedAt = now
	clone.Looks = 2
	clone.LookAfter = now
	clone.DoubtedAt = now
	clone.ConfirmFails = 1
	clone.DeliveryQueued, clone.InterruptAttempted = true, true
	failIf(t, SameValue(msg, clone) || !SameHeadContent(msg, clone), "attempt comparison contract changed")
	for _, change := range []struct {
		name  string
		apply func(*Message)
	}{
		{"text", func(m *Message) { m.Text = "replacement" }},
		{"quote", func(m *Message) { m.Quote.Text = "replacement" }},
		{"chat", func(m *Message) { m.Chat.IDs[0] = "replacement" }},
		{"time", func(m *Message) { m.At = m.At.Add(time.Second) }},
		{"look by", func(m *Message) { m.LookBy = m.LookBy.Add(time.Second) }},
		{"nil quote", func(m *Message) { m.Quote = nil }},
		{"nil chat", func(m *Message) { m.Chat = nil }},
	} {
		t.Run(change.name, func(t *testing.T) {
			other := viaJSON(t, msg)
			change.apply(&other)
			failIf(t, SameHeadContent(msg, other), "changed payload matched")
		})
	}
	failIf(t, !SameValue(Message{}, viaJSON(t, Message{})), "zero value changed")
	failIf(t, SameValue(Message{}, Message{Quote: &quoteverify.Request{}}), "nil quote matched empty quote")
}

// The stored shape: what the last version wrote reads as before, a message without the new fields writes none of
// them, and the last version (which does not know them) reads what this one writes.
func TestRelayStateReadsAcrossVersions(t *testing.T) {
	old := `{"queue":{"conv1":[{"from":"c2","from_title":"Research","tool":"conversation_send","text":"hi","hop":1,"at":"2026-11-01T00:00:00Z"}]},"hops":{"conv1":{"hop":1,"at":"2026-11-01T00:00:00Z"}}}`
	var rs state
	if err := json.Unmarshal([]byte(old), &rs); err != nil {
		t.Fatal(err)
	}
	if q := rs.Queue.of("conv1"); len(q) != 1 || q[0].Text != "hi" || q[0].Urgent || rs.Spoke != nil {
		t.Fatalf("read: %+v", rs)
	}
	out, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"urgent", "spoke", "decision_at", "handover", "answers", "handed"} {
		if strings.Contains(string(out), field) {
			t.Fatalf("new fields written for a queue that has none: %s", out)
		}
	}
	rs.Queue.of("conv1")[0].Urgent = true
	rs.Queue.of("conv1")[0].Handover, rs.Queue.of("conv1")[0].Answers = "handover_2", "handover_1"
	rs.Spoke = map[string]time.Time{"conv1": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	out, err = json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	// The last version's shape: no urgent, no spoke; unknown fields are skipped.
	var prev struct {
		Queue map[string][]struct {
			From, Tool, Text string
			At               time.Time
		} `json:"queue"`
		Hops map[string]hop `json:"hops"`
	}
	if err := json.Unmarshal(out, &prev); err != nil {
		t.Fatal(err)
	}
	if q := prev.Queue["conv1"]; len(q) != 1 || q[0].Text != "hi" || q[0].Tool != "conversation_send" || prev.Hops["conv1"].Hop != 1 {
		t.Fatalf("the last version reads: %+v", prev)
	}
	var back state
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if m := back.Queue.of("conv1")[0]; m.Handover != "handover_2" || m.Answers != "handover_1" || m != rs.Queue.of("conv1")[0] {
		t.Fatalf("read back: %+v", m)
	}
}
