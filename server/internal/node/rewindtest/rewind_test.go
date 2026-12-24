//go:build !windows

package rewindtest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// sourced is a conversation of four turns: the owner's, a task supervision message's, another conversation's and a schedule's.
func sourced() []any {
	var out []any
	parent := ""
	for _, turn := range [][2]string{
		{"own", "an owner's question"},
		{"sup", prompts.RenderSupervise(prompts.Supervise{Level: "info", Leader: true, Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check", Kind: "idle"}}})},
		{"rel", prompts.RenderRelay(prompts.Relay{FromID: "conv-2", FromTitle: "Other", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "please look"})},
		{"sch", prompts.RenderTaskRun(prompts.TaskRun{Label: "Daily check", Prompt: "look at the news"})},
	} {
		id := turn[0]
		out = append(out, line("user", id, parent, turn[1]), line("assistant", id+"A", id, "ok"),
			map[string]any{"type": "system", "subtype": "turn_duration", "uuid": id + "T", "parentUuid": id + "A", "version": claudeVersion})
		parent = id + "T"
	}
	return out
}

// A turn a supervision message, another conversation or a schedule started is gone back over like one's own: the next message
// resumes before it, also when the node restarted in between, and the turn stays out after that message and another restart.
func TestRewindToATurnNobodyTyped(t *testing.T) {
	for _, tc := range []struct {
		target, anchor string
		left           []string
	}{
		{"sup", "ownA", []string{"own", "ownA"}},
		{"rel", "supA", []string{"own", "ownA", "sup", "supA"}},
		{"sch", "relA", []string{"own", "ownA", "sup", "supA", "rel", "relA"}},
		{"schA", "sch", []string{"own", "ownA", "sup", "supA", "rel", "relA", "sch"}},
	} {
		t.Run(tc.target, func(t *testing.T) {
			c := newComputer(t, sourced())
			res, err := c.rewind(tc.target, false)
			if err != nil || res.Prompt != "" || res.Anchor != tc.anchor {
				t.Fatalf("answer %+v, %v", res, err)
			}
			c.shows("rewound", tc.left...)
			c.restart()
			c.shows("after a restart", tc.left...)
			c.send("go on")
			c.until("the next message", func() bool { return len(c.taken()) == 1 && len(c.lines()) == len(tc.left)+2 })
			if starts := c.starts(); argAfter(starts[len(starts)-1], "--resume-session-at") != tc.anchor {
				t.Fatalf("started with %v, want it to resume at %s", starts[len(starts)-1], tc.anchor)
			}
			all := c.lines()
			if !slices.Equal(all[:len(tc.left)], tc.left) {
				t.Fatalf("after the next message %v, want %v first", all, tc.left)
			}
			c.restart()
			c.shows("after the next message and a restart", all...)
		})
	}
}

// refused is a clean turn, one with a tool step, and a refused one, as Claude Code wrote them
// (transcript/testdata/rewind/refusal.jsonl), without the turn after it. onlyTurn: the refused one alone.
func refused(t *testing.T, onlyTurn bool) []any {
	t.Helper()
	var out []any
	for _, l := range readLines[json.RawMessage](t, filepath.Join("..", "..", "transcript", "testdata", "rewind", "refusal.jsonl")) {
		s := string(l)
		if strings.Contains(s, `"uuid":"9ebffdf9`) {
			break
		}
		if onlyTurn && len(out) == 0 {
			if !strings.Contains(s, `"uuid":"f40aec32`) {
				continue
			}
			s = strings.Replace(s, `"parentUuid":"264919d6-0c56-4ac1-b689-b290f5db1b45"`, `"parentUuid":null`, 1)
		}
		out = append(out, json.RawMessage(s))
	}
	return out
}

const (
	refusedMessage = "f40aec32-13b4-43aa-a8ec-62cb80f08334"
	refusal        = "36db6527-21f3-4bcf-8e0b-54f667ac4d74"
	beforeRefused  = "264919d6-0c56-4ac1-b689-b290f5db1b45"
)

// A refused turn leaves what was refused in the context, so every later turn is refused too. Rewinding works on that state: from
// the refusal itself or further back, and the next message resumes without the refused one.
func TestRewindOutOfARefusedTurn(t *testing.T) {
	for _, tc := range []struct{ name, target, anchor string }{
		{"the refused message", refusedMessage, beforeRefused},
		{"the refusal", refusal, beforeRefused},
		{"further back, where the cause was", beforeRefused, "6062411d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newComputer(t, refused(t, false))
			if _, err := c.rewind(tc.target, false); err != nil {
				t.Fatal(err)
			}
			c.restart()
			c.send("go on without it")
			c.until("the next message", func() bool { return len(c.taken()) == 1 })
			starts := c.starts()
			if got := argAfter(starts[len(starts)-1], "--resume-session-at"); got == "" || !strings.HasPrefix(got, tc.anchor) {
				t.Fatalf("resumed at %q, want %s", got, tc.anchor)
			}
			if strings.Contains(c.taken()[0], "POISON") {
				t.Fatal("the refused words were sent again")
			}
			if slices.Contains(c.lines(), refusedMessage) {
				t.Fatal("the refused message is still shown")
			}
			// the pruning of refused turns must not cut the file under the rewind point
			if raw, err := os.ReadFile(transcriptPath(c.home)); err != nil || !strings.Contains(string(raw), refusedMessage) {
				t.Fatalf("the transcript was cut: %v", err)
			}
		})
	}
}

// The first message of a conversation refused: going back before it starts the conversation afresh.
func TestRewindOutOfARefusedFirstTurn(t *testing.T) {
	c := newComputer(t, refused(t, true))
	res, err := c.rewind(refusal, false)
	if err != nil || !res.FirstMessage {
		t.Fatalf("answer %+v, %v", res, err)
	}
	c.send("something else")
	c.until("the next message", func() bool { return len(c.taken()) == 1 })
	starts := c.starts()
	if last := starts[len(starts)-1]; slices.Contains(last, "--resume") || argAfter(last, "--session-id") != conversation {
		t.Fatalf("started with %v", last)
	}
}

// A rewind that asks for it stops the running turn. The messages that had not started are kept through it and go in after, once
// and in order, the first one resuming at the rewind point; the one Claude Code had taken in is not sent again.
func TestStopAndRewindKeepsWaitingMessages(t *testing.T) {
	c := newComputer(t, sourced())
	if err := os.WriteFile(filepath.Join(c.home, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.send("the running question")
	c.until("the running turn", func() bool { return len(c.taken()) == 1 })
	c.send("a waiting message")
	c.send("the owner's next question")
	preview := func() (p assistantwire.RewindPreview) {
		c.call("session.rewind_preview", map[string]any{"session_id": conversation, "target_item_id": "sch#0"}, &p)
		return p
	}
	c.until("both messages to wait", func() bool { return preview().Waiting == 2 })
	if p := preview(); !p.Working || p.Turns != 2 {
		t.Fatalf("preview %+v", p)
	}
	if _, err := c.rewind("sch", false); codeOf(err) != "rewind_busy" {
		t.Fatalf("a client that does not ask to stop: %v", err)
	}
	if res, err := c.rewind("sch", true); err != nil || res.Anchor != "relA" {
		t.Fatalf("answer %+v, %v", res, err)
	}
	c.until("the waiting messages", func() bool { return len(c.taken()) == 3 })
	taken := c.taken()
	if !strings.Contains(taken[0], "the running question") || !strings.Contains(taken[1], "a waiting message") || !strings.Contains(taken[2], "the owner's next question") {
		t.Fatalf("the model got %v", taken)
	}
	if starts := c.starts(); len(starts) != 2 || argAfter(starts[1], "--resume-session-at") != "relA" {
		t.Fatalf("starts %v", starts)
	}
	raw, err := os.ReadFile(transcriptPath(c.home))
	if err != nil || strings.Count(string(raw), "a waiting message") != 1 || strings.Count(string(raw), "the running question") != 1 {
		t.Fatalf("a message went in twice: %v\n%s", err, raw)
	}
}

func TestRewindPreviewChangesNothing(t *testing.T) {
	c := newComputer(t, sourced())
	before := c.lines()
	var got assistantwire.RewindPreview
	c.call("session.rewind_preview", map[string]any{"session_id": conversation, "target_item_id": "sup#0"}, &got)
	if got != (assistantwire.RewindPreview{TargetItemID: "sup#0", Turns: 3, Supervision: 1, Relayed: 1}) {
		t.Fatalf("preview %+v", got)
	}
	c.shows("previewed", before...)
	c.restart()
	c.shows("previewed, after a restart", before...)
	if err := c.try("session.rewind_preview", map[string]any{"session_id": conversation, "target_item_id": "gone#0"}, nil); codeOf(err) != "rewind_mismatch" {
		t.Fatalf("an unknown item: %v", err)
	}
	c.until("the row to say that any point can be chosen", func() bool { caps := c.row().Capabilities; return caps != nil && caps.RewindAnyPoint })
}
