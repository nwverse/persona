//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"strings"
	"testing"
	"time"
)

// Relays meant only for the assistant (Internal or superviseTool) are kept and delivered, but omitted above the composer.
func TestInternalRelaysStayOutOfTheComposerQueue(t *testing.T) {
	s, _ := newQuietService(t)
	at := time.Now().UTC()
	for _, msg := range []relayMsg{
		{FromTitle: "Card ledger", Text: "internal ledger", At: at, Internal: true},
		{From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "later supervision", At: at},
		{FromTitle: "Lead", Text: "visible later note", At: at},
	} {
		if _, ok := s.keepRelayLater("conv1", msg); !ok {
			t.Fatalf("could not keep %q", msg.FromTitle)
		}
	}
	b := &s.relays
	b.mu.Lock()
	b.st.Queue["conv1"] = []relayMsg{
		{From: "agent_question", FromTitle: "agent_question", Tool: "agent_question", Text: "internal routing note", At: at, Internal: true},
		{From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "queued supervision", At: at},
		{From: "conv2", FromTitle: "Lead", Tool: "conversation_send", Text: "visible queue note", At: at},
	}
	b.mu.Unlock()

	queue, ok := s.queuedRelays()
	if !ok {
		t.Fatal("queue state could not be read")
	}
	lines := queue["conv1"]
	all := strings.Join(lines, "\n")
	if len(lines) != 2 || strings.Contains(all, "internal") || strings.Contains(all, "Card ledger") || strings.Contains(all, "督办") || strings.Contains(all, "supervision") {
		t.Fatalf("unexpected visible queue lines = %v", lines)
	}
	if !strings.Contains(all, "visible later note") || !strings.Contains(all, "visible queue note") {
		t.Fatalf("user-facing relays missing from the queue: %v", lines)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.st.Later["conv1"]) != 3 || len(b.st.Queue["conv1"]) != 3 {
		t.Fatalf("internal/supervision relays dropped from delivery state: later=%d queue=%d", len(b.st.Later["conv1"]), len(b.st.Queue["conv1"]))
	}
}
