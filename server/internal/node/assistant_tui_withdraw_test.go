//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// bridgeStdin hands what the node writes to the interactive bridge's control and waiting list, and gives the node what
// the bridge prints. Its messages wait until typing takes them. An old bridge has no waiting list.
type bridgeStdin struct {
	n   *Node
	p   *assistantProc
	b   *tuiBridge
	old bool
	mu  sync.Mutex
	out bytes.Buffer
}

func (s *bridgeStdin) Close() error { return nil }
func (s *bridgeStdin) Write(l []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line := bytes.TrimSpace(l)
	if s.old && bytes.Contains(line, []byte(tuiWithdrawRequest)) {
		line = bytes.ReplaceAll(line, []byte(tuiWithdrawRequest), []byte("unknown_to_it"))
	}
	if !s.b.control(context.Background(), line, true) && !s.old {
		s.b.waiting.Add(line)
	}
	s.deliver()
	return len(l), nil
}

func (s *bridgeStdin) deliver() {
	printed := bytes.Clone(s.out.Bytes())
	s.out.Reset()
	s.n.readAssistant(s.p, bytes.NewReader(printed))
}

// typing starts the oldest waiting message, as the submit loop does.
func (s *bridgeStdin) typing(line []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inputs := make(chan []byte, 1)
	inputs <- line
	close(inputs)
	s.b.typeText = func(context.Context, string) error { return nil }
	s.b.submitLoop(context.Background(), inputs)
	s.deliver()
}

func interactiveProc(t *testing.T, old bool) (*Node, *assistantProc, *bridgeStdin) {
	n, p, _ := queueTestProc(t)
	s := &bridgeStdin{n: n, p: p, old: old}
	journal := t.TempDir() + "/inputs.json"
	s.b = &tuiBridge{out: &tuiOut{w: &s.out}, tr: tuisubmit.NewTranslator(), dir: t.TempDir()}
	s.b.spec.InputJournal = journal
	s.b.waiting = tuisubmit.NewWaiting(nil, journal, func(tokens []string, withdrawn string) {
		s.b.out.emit(map[string]any{"type": tuiWaitingType, "waiting": tokens, "withdrawn": withdrawn})
	})
	p.tui, p.inputJournal, p.stdin = true, journal, s
	return n, p, s
}

func ownerWrites(t *testing.T, p *assistantProc, midTurn bool, ids ...string) (lines [][]byte) {
	t.Helper()
	for _, id := range ids {
		in := assistantInput{text: "words", recoverID: id, midTurn: midTurn, content: []map[string]any{{"type": "text", "text": "<snapshot> words"}}}
		if id == "photo" {
			in.images = []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgo="}}
		}
		if err := p.writeInput(in); err != nil {
			t.Fatal(err)
		}
		w := p.written[len(p.written)-1]
		line, _ := json.Marshal(map[string]any{"type": "user", "uuid": w.id, "client_msg_id": id, "sent_at": w.at,
			"message": map[string]any{"role": "user", "content": in.content}})
		lines = append(lines, line)
	}
	return lines
}

func withdrawable(t *testing.T, n *Node) []string {
	t.Helper()
	row := n.assistantSessions()[0]
	c := row.Capabilities
	if c == nil || c.QueueWithdraw == nil || c.QueueEdit == nil || *c.QueueEdit || len(row.Queued) != 0 {
		t.Fatalf("an interactive row must name its withdrawable messages and offer no positional edit: %+v", c)
	}
	ids := []string{}
	for _, q := range *c.QueueWithdraw {
		if q.Text != "words" {
			t.Fatalf("text %q", q.Text)
		}
		ids = append(ids, string(q.ClientMsgID))
	}
	return ids
}

func withdrawCall(n *Node, id string) (proto.QueueEdit, string) {
	raw, _ := json.Marshal(map[string]any{"session_id": queueTestID, "withdraw": id})
	out, err := n.handleMethod(context.Background(), "session.queue.edit", raw)
	edit, _ := out.(proto.QueueEdit)
	return edit, refusalCode(err)
}

// The words are the same on purpose: only the delivery ID says which message goes.
func TestInteractiveQueueWithdrawsOneMessageByID(t *testing.T) {
	n, p, s := interactiveProc(t, false)
	lines := ownerWrites(t, p, true, "first", "second", "photo", "last")
	if got := withdrawable(t, n); !slices.Equal(got, []string{"first", "second", "photo", "last"}) {
		t.Fatalf("waiting %q", got)
	}
	s.typing(lines[0])
	if got := withdrawable(t, n); !slices.Equal(got, []string{"second", "photo", "last"}) {
		t.Fatalf("waiting %q after the first was typed", got)
	}
	if edit, code := withdrawCall(n, "first"); code != "queue_taken" || len(edit.Queue) != 0 {
		t.Fatalf("a typed message: %+v, %q; want queue_taken", edit, code)
	}
	if edit, code := withdrawCall(n, "photo"); code != "" || !slices.Equal(edit.Queue, []string{"words"}) || len(edit.Images) != 1 || len(edit.Images[0]) != 1 {
		t.Fatalf("withdraw = %+v, %q", edit, code)
	}
	if got := withdrawable(t, n); !slices.Equal(got, []string{"second", "last"}) {
		t.Fatalf("waiting %q after the withdrawal", got)
	}
	for _, id := range []string{"photo", "never sent"} {
		if _, code := withdrawCall(n, id); code != "queue_changed" {
			t.Fatalf("%s = %q, want queue_changed", id, code)
		}
	}
	if tuisubmit.HasInputs(p.inputJournal); len(p.written) != 3 {
		t.Fatalf("%d written messages left", len(p.written))
	}
}

// Other clients drop their copy of a withdrawn message.
func TestInteractiveWithdrawalReachesOtherClients(t *testing.T) {
	n, p, _ := interactiveProc(t, false)
	n.echoes.recs = map[string][]*echoRecord{queueTestID: {{ClientMsgID: "first"}}}
	ownerWrites(t, p, true, "first")
	if _, code := withdrawCall(n, "first"); code != "" {
		t.Fatal(code)
	}
	row := n.assistantSessions()[0]
	if got := row.WithdrawnQueuedIDs(); !slices.Equal(got, []wireids.ClientMsgID{"first"}) {
		t.Fatalf("withdrawn %q", got)
	}
}

// The message that starts a turn is not offered: without it nothing would end that turn.
func TestInteractiveTurnStarterIsNotWithdrawable(t *testing.T) {
	n, p, _ := interactiveProc(t, false)
	ownerWrites(t, p, false, "starter")
	if got := withdrawable(t, n); len(got) != 0 {
		t.Fatalf("waiting %q", got)
	}
	if _, code := withdrawCall(n, "starter"); code != "queue_taken" {
		t.Fatalf("starter = %q", code)
	}
}

// A bridge from before this, a print-mode process and a positional edit never report a withdrawal.
func TestInteractiveWithdrawalMixedVersions(t *testing.T) {
	n, p, _ := interactiveProc(t, true)
	ownerWrites(t, p, true, "first")
	if got := withdrawable(t, n); len(got) != 0 {
		t.Fatalf("an old bridge offers %q", got)
	}
	raw, _ := json.Marshal(map[string]any{"session_id": queueTestID, "withdraw": "first"})
	if out, err := n.handleMethod(t.Context(), "session.queue.edit", raw); err == nil {
		t.Fatalf("an old bridge withdrew: %+v", out)
	}
	if _, err := n.assistantEditQueue(t.Context(), queueTestID, []int{}); refusalCode(err) != "nothing_queued" {
		t.Fatalf("a positional edit = %v, want nothing_queued", err)
	}
	n, _, _ = queueTestProc(t, "printed")
	if c := n.assistantSessions()[0].Capabilities; c != nil && c.QueueWithdraw != nil {
		t.Fatal("print mode names withdrawable messages")
	}
	if _, code := withdrawCall(n, "printed"); code != "queue_changed" {
		t.Fatalf("print mode = %q", code)
	}
}
