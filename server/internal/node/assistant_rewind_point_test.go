//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// restartedRewindNode is the next life of n: the same home, the state it kept, nothing in memory.
func restartedRewindNode(t *testing.T, n *Node) *Node {
	t.Helper()
	kept, ok := n.state.get(roundConversation)
	if !ok {
		t.Fatal("no state kept")
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	var read sessionState
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	next := kindTestNode(t)
	next.home = n.home
	next.claudeV.set("2.1.353")
	next.state.put(roundConversation, read)
	t.Cleanup(next.stopAllAssistants)
	return next
}

func rewindItems(t *testing.T, n *Node) []string {
	t.Helper()
	f, err := n.file(roundConversation)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	items, _, _ := f.Page(0, 1000)
	out := []string{}
	for _, it := range items {
		if line, _, _ := strings.Cut(it.ID, "#"); len(out) == 0 || out[len(out)-1] != line {
			out = append(out, line)
		}
	}
	return out
}

func sourcedTranscript() *roundLines {
	supervise := prompts.RenderSupervise(prompts.Supervise{Level: "info", Leader: true, Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check", Kind: "idle"}}})
	relay := prompts.RenderRelay(prompts.Relay{FromID: "conv-2", FromTitle: "Other", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "please look"})
	l := &roundLines{version: "2.1.353"}
	l.user("own", "", "an owner's question").reply("ownA", "own", "end_turn").turnEnd("ownT", "ownA")
	l.user("sup", "ownT", supervise).reply("supA", "sup", "end_turn").turnEnd("supT", "supA")
	l.user("rel", "supT", relay).reply("relA", "rel", "end_turn").turnEnd("relT", "relA")
	l.user("sch", "relT", prompts.RenderTaskRun(prompts.TaskRun{Label: "Daily check", Prompt: "look at the news"})).reply("schA", "sch", "end_turn").turnEnd("schT", "schA")
	return l
}

// A turn a supervision message, another conversation or a schedule started is gone back over like one's own: the next message
// resumes before it, also when the node restarted in between, and the turn stays out after that message and another restart.
func TestClaudeRewindToATurnNobodyTyped(t *testing.T) {
	for _, tc := range []struct{ target, anchor, left string }{
		{"sup", "ownA", "own ownA ownT"},
		{"rel", "supA", "own ownA ownT sup supA supT"},
		{"sch", "relA", "own ownA ownT sup supA supT rel relA relT"},
		{"schA", "sch", "own ownA ownT sup supA supT rel relA relT sch"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			n, argv, _ := claudeRewindTestNode(t, sourcedTranscript(), false)
			n.claudeV.set("2.1.353")
			res, err := n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: tc.target + "#0", Restore: RestoreConversation, Reason: proto.RewindReasonRewind})
			if err != nil {
				t.Fatal(err)
			}
			if res["prompt"] != "" || res["anchor_uuid"] != tc.anchor {
				t.Fatalf("answer %+v", res)
			}
			if got := visibleLines(rewindItems(t, n)); got != visibleLines(strings.Fields(tc.left)) {
				t.Fatalf("left %s, want %s", got, tc.left)
			}
			n = restartedRewindNode(t, n)
			if got := visibleLines(rewindItems(t, n)); got != visibleLines(strings.Fields(tc.left)) {
				t.Fatalf("after a restart %s, want %s", got, tc.left)
			}
			if _, err := n.assistantSend(context.Background(), roundConversation, "", "", "go on", nil, "", ""); err != nil {
				t.Fatal(err)
			}
			starts := roundStarts(t, argv)
			if got := argAfter(starts[len(starts)-1], "--resume-session-at"); got != tc.anchor {
				t.Fatalf("resumed at %q, want %s", got, tc.anchor)
			}
			appendRoundLines(t, n, (&roundLines{version: "2.1.353"}).user("new", tc.anchor, "go on").reply("newA", "new", "end_turn"))
			want := visibleLines(append(strings.Fields(tc.left), "new", "newA"))
			if got := visibleLines(rewindItems(t, n)); got != want {
				t.Fatalf("after the next message %s, want %s", got, want)
			}
			if got := visibleLines(rewindItems(t, restartedRewindNode(t, n))); got != want {
				t.Fatalf("after the next message and a restart %s, want %s", got, want)
			}
		})
	}
}

// visibleLines leaves the turn_duration lines out: whether one shows is not what these tests are about.
func visibleLines(lines []string) string {
	return strings.Join(slices.DeleteFunc(slices.Clone(lines), func(s string) bool { return strings.HasSuffix(s, "T") }), " ")
}

func appendRoundLines(t *testing.T, n *Node, l *roundLines) {
	t.Helper()
	fh, err := os.OpenFile(n.transcriptPath(roundConversation), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(strings.Join(l.lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

// refusedConversation is a clean turn, one with a tool step, and a refused one, as Claude Code 2.1.353 writes them
// (transcript/testdata/rewind/refusal.jsonl), without the turn after it.
func refusedConversation(t *testing.T, firstOnly bool) *roundLines {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "transcript", "testdata", "rewind", "refusal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	l := &roundLines{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.Contains(line, `"uuid":"9ebffdf9`) {
			break
		}
		if firstOnly && !strings.Contains(line, `"uuid":"f40aec32`) && len(l.lines) == 0 {
			continue
		}
		if firstOnly && len(l.lines) == 0 {
			line = strings.Replace(line, `"parentUuid":"264919d6-0c56-4ac1-b689-b290f5db1b45"`, `"parentUuid":null`, 1)
		}
		l.lines = append(l.lines, line)
	}
	return l
}

const refusedLine, beforeRefused = "f40aec32-13b4-43aa-a8ec-62cb80f08334", "264919d6-0c56-4ac1-b689-b290f5db1b45"

// A refused turn leaves what was refused in the context, so every later turn is refused too. Rewinding works on that state:
// from the refusal itself or further back, and the next message resumes without the refused one.
func TestClaudeRewindOutOfARefusedTurn(t *testing.T) {
	for _, tc := range []struct{ name, target, anchor string }{
		{"the refused message", refusedLine, beforeRefused},
		{"the refusal", "36db6527-21f3-4bcf-8e0b-54f667ac4d74", beforeRefused},
		{"further back, where the cause was", "264919d6-0c56-4ac1-b689-b290f5db1b45", "6062411d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, argv, input := claudeRewindTestNode(t, refusedConversation(t, false), false)
			n.claudeV.set("2.1.353")
			if _, err := n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: tc.target + "#0", Restore: RestoreConversation}); err != nil {
				t.Fatal(err)
			}
			n = restartedRewindNode(t, n)
			if _, err := n.assistantSend(context.Background(), roundConversation, "", "", "go on without it", nil, "", ""); err != nil {
				t.Fatal(err)
			}
			starts := roundStarts(t, argv)
			if got := argAfter(starts[len(starts)-1], "--resume-session-at"); !strings.HasPrefix(got, tc.anchor) || got == "" {
				t.Fatalf("resumed at %q, want %s", got, tc.anchor)
			}
			if raw, _ := os.ReadFile(input); strings.Contains(string(raw), "POISON") {
				t.Fatal("the refused words were sent again")
			}
			if slices.ContainsFunc(rewindItems(t, n), func(line string) bool { return line == refusedLine }) {
				t.Fatal("the refused message is still shown")
			}
			if _, err := os.Stat(n.transcriptPath(roundConversation) + refusalBackupSuffix); err == nil {
				t.Fatal("the transcript was cut under the rewind point")
			}
		})
	}
}

// The first message of a conversation refused: going back before it starts the conversation afresh.
func TestClaudeRewindOutOfARefusedFirstTurn(t *testing.T) {
	n, argv, _ := claudeRewindTestNode(t, refusedConversation(t, true), false)
	n.claudeV.set("2.1.353")
	res, err := n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "36db6527-21f3-4bcf-8e0b-54f667ac4d74#0", Restore: RestoreConversation})
	if err != nil || res["first_message"] != true {
		t.Fatalf("answer %+v, %v", res, err)
	}
	if _, err := n.assistantSend(context.Background(), roundConversation, "", "", "something else", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	starts := roundStarts(t, argv)
	if last := starts[len(starts)-1]; hasArg(last, "--resume") || argAfter(last, "--session-id") != roundConversation {
		t.Fatalf("started with %v", last)
	}
}

// A rewind that asks for it stops the running turn. The messages that had not started are kept through it and go in after,
// once and in order, the first one resuming at the rewind point; one Claude Code had taken in is not sent again.
func TestClaudeStopAndRewindKeepsWaitingMessages(t *testing.T) {
	n, argv, input := claudeRewindTestNode(t, sourcedTranscript(), false)
	n.claudeV.set("2.1.353")
	in := &fakeClaudeIn{taken: map[string]bool{}}
	p := &assistantProc{id: roundConversation, agent: "claude", launcher: "claude", claudeVersion: "2.1.353", busy: true, lifecycle: true,
		stdin: in, exited: make(chan struct{}), born: time.Now()}
	in.p = p
	n.mu.Lock()
	n.processes.Register(roundConversation, "", p)
	n.mu.Unlock()
	for _, w := range []assistantInput{{text: "taken in already"}, {text: "a supervision message", supervision: true}, {text: "the owner's next question"}} {
		w.content = []map[string]any{{"type": "text", "text": w.text}}
		if err := p.writeInput(w); err != nil {
			t.Fatal(err)
		}
	}
	lines := in.userLines()
	for _, l := range lines {
		p.commandLifecycle(l.id, "queued")
	}
	in.taken[lines[0].id] = true

	target := rewindOpts{TargetItemID: "sch#0", Restore: RestoreConversation}
	if _, err := n.rewind(context.Background(), roundConversation, target); rewindRPCErrorCode(t, err) != rewindBusy || roundProc(n) != p {
		t.Fatalf("a client that does not ask to stop: %v", err)
	}
	preview, err := n.previewRewind(context.Background(), roundConversation, target.TargetItemID)
	if err != nil || !preview.Working || preview.Waiting != 3 || preview.Turns != 1 {
		t.Fatalf("preview %+v, %v", preview, err)
	}
	target.Stop = true
	if _, err := n.rewind(context.Background(), roundConversation, target); err != nil {
		t.Fatal(err)
	}
	if !p.stopped.Load() {
		t.Fatal("the turn still runs")
	}
	waitWithin(t, 20*time.Second, "the waiting messages", func() bool {
		raw, _ := os.ReadFile(input)
		return strings.Contains(string(raw), "the owner's next question")
	})
	raw, _ := os.ReadFile(input)
	sent := string(raw)
	if strings.Count(sent, "a supervision message") != 1 || strings.Count(sent, "the owner's next question") != 1 || strings.Contains(sent, "taken in already") ||
		strings.Index(sent, "a supervision message") > strings.Index(sent, "the owner's next question") {
		t.Fatalf("sent after the rewind:\n%s", sent)
	}
	starts := roundStarts(t, argv)
	if len(starts) != 1 || argAfter(starts[0], "--resume-session-at") != "relA" {
		t.Fatalf("starts %v", starts)
	}
}

func TestRewindPreviewChangesNothing(t *testing.T) {
	n, _, _ := claudeRewindTestNode(t, sourcedTranscript(), false)
	n.claudeV.set("2.1.353")
	before := rewindItems(t, n)
	raw, _ := json.Marshal(map[string]any{"session_id": roundConversation, "target_item_id": "sup#0"})
	out, err := n.handle(context.Background(), "session.rewind_preview", raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(rewindPreview); got != (rewindPreview{TargetItemID: "sup#0", Turns: 3, Supervision: 1, Relayed: 1}) {
		t.Fatalf("preview %+v", got)
	}
	if st, _ := n.state.get(roundConversation); st.hasRewound() || !slices.Equal(rewindItems(t, n), before) {
		t.Fatal("a preview rewound")
	}
	raw, _ = json.Marshal(map[string]any{"session_id": roundConversation, "target_item_id": "gone#0"})
	if _, err := n.handle(context.Background(), "session.rewind_preview", raw); rewindRPCErrorCode(t, err) != rewindMismatch {
		t.Fatalf("an unknown item: %v", err)
	}
}

func TestRewindAnyPointIsClaudeOnly(t *testing.T) {
	n, _, _ := claudeRewindTestNode(t, sourcedTranscript(), false)
	n.claudeV.set("2.1.353")
	st, _ := n.state.get(roundConversation)
	for _, tc := range []struct {
		agent    string
		archived bool
		want     bool
	}{{"claude", false, true}, {"codex", false, false}, {"claude", true, false}} {
		s := proto.Session{SessionID: roundConversation, Agent: tc.agent, Archived: tc.archived, Cwd: st.Cwd, Assistant: true}
		n.assistantRewindCaps(&s, st, nil)
		if s.Capabilities == nil || s.Capabilities.RewindAnyPoint != tc.want {
			t.Fatalf("%+v: %+v", tc, s.Capabilities)
		}
	}
}
