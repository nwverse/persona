//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

// Relays meant only for the assistant (Internal or superviseTool) stay in delivery state but are omitted above the composer.
func TestInternalRelaysStayOutOfTheComposerQueue(t *testing.T) {
	s, _ := newQuietService(t)
	at := time.Now().UTC()
	for _, msg := range []relay.Message{
		{FromTitle: "Card ledger", Text: "internal ledger", At: at, Internal: true},
		{From: relay.SuperviseTool, FromTitle: "督办", Tool: relay.SuperviseTool, Text: "later supervision", At: at},
		{FromTitle: "Lead", Text: "visible later note", At: at},
	} {
		if _, ok := s.keepRelayLater("conv1", msg); !ok {
			t.Fatalf("could not keep %q", msg.FromTitle)
		}
	}
	editRelay(t, s, func(rs *savedRelay) {
		rs.Queue["conv1"] = []relay.Message{
			{From: "agent_question", FromTitle: "agent_question", Tool: "agent_question", Text: "internal routing note", At: at, Internal: true},
			{From: relay.SuperviseTool, FromTitle: "督办", Tool: relay.SuperviseTool, Text: "queued supervision", At: at},
			{From: "conv2", FromTitle: "Lead", Tool: "conversation_send", Text: "visible queue note", At: at},
		}
	})
	queue, ok := s.relays.WaitingSenders(context.Background())
	lines := queue["conv1"]
	all := strings.Join(lines, "\n")
	if !ok || len(lines) != 2 || strings.Contains(all, "internal") || strings.Contains(all, "Card ledger") || strings.Contains(all, "督办") || strings.Contains(all, "supervision") || !strings.Contains(all, "visible later note") || !strings.Contains(all, "visible queue note") {
		t.Fatalf("unexpected visible queue lines (ok=%v) = %v", ok, lines)
	}
	if s.taskAgentsSettledCurrent(todobook.Todo{Agents: []todobook.TodoAgent{{MachineID: "server", SessionID: "conv1"}}}, []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusDone}}, nil) {
		t.Fatal("queued supervision relay failed to veto task settlement")
	}
	rs := relayNow(t, s)
	if len(rs.Later["conv1"]) != 3 || len(rs.Queue["conv1"]) != 3 {
		t.Fatalf("internal/supervision relays dropped from delivery state: later=%d queue=%d", len(rs.Later["conv1"]), len(rs.Queue["conv1"]))
	}
}
