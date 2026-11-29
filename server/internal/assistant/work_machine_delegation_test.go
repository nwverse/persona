package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// delegationMachineTrust gives s devices with machine at trust. The environment's todo link started a token send to
// the machine, which reads s.devs (#6545), and its first publish started the backfill's read of the to-dos, whose own
// publish reads them too (#16344): the devices are swapped only once both are done.
func delegationMachineTrust(t *testing.T, s *Service, machine, trust string) {
	t.Helper()
	tokenSendDone(t, s, machine)
	waitFor(t, "the backfill's read of the to-dos", s.spaceBackfillScanIdle)
	d := newFleetDevs()
	d.add(machine, "Computer").trust = trust
	s.devs = d
}

// tokenSendDone waits until no todo-token send to machine runs (syncTodoTokens). The send clears sending under ts.mu
// after its last read, so what the test writes next comes after it.
func tokenSendDone(t *testing.T, s *Service, machine string) {
	t.Helper()
	ts := s.tokenSyncOf(machine)
	deadline := time.Now().Add(5 * time.Second)
	for {
		ts.mu.Lock()
		sending := ts.sending
		ts.mu.Unlock()
		if !sending {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the todo-token send to %s did not end", machine)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDelegationProjectContextTreatsLegacyWorkAsPersonal(t *testing.T) {
	for _, trust := range []string{"", "personal", "work"} {
		t.Run("trust="+trust, func(t *testing.T) {
			s, f, _ := outcomeEnv(t, nil, outcomeReply)
			delegationMachineTrust(t, s, "box", trust)
			ctx := context.Background()
			const prompt = "Add dark mode"
			args, _ := json.Marshal(map[string]string{"machine": "box", "cwd": "/code/weather", "prompt": prompt})
			if _, err := s.runTool(ctx, "server", "conv9", "agent_start", args); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			if len(f.starts) != 1 {
				t.Fatalf("starts = %+v", f.starts)
			}
			got, _ := f.starts[0]["prompt"].(string)
			f.mu.Unlock()
			if !strings.Contains(got, "<persona-context") {
				t.Fatalf("trust %q computer lost project context: %q", trust, got)
			}
			// The app's new-Agent handoff uses the same policy as agent_start.
			other, err := s.createTodo(ctx, "Add dark mode", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			handoff, err := s.TodoHandoff(ctx, TodoHandoff{TodoID: other.ID, Text: prompt, New: true,
				MachineID: "box", Cwd: "/code/weather"})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(handoff.Text, "<persona-context") {
				t.Fatalf("trust %q handoff lost project context = %q", trust, handoff.Text)
			}
		})
	}
}

func TestAssistantStartAllowsLegacyWorkMachine(t *testing.T) {
	for _, guest := range []bool{false, true} {
		f := newFakeHub().withMachine()
		f.hello.Assistant.WorkMachines = []string{"server"}
		s := newStorelessService(t, f)
		delegationMachineTrust(t, s, "server", "work")
		p := StartParams{Text: "Request", Untitled: true, MachineID: "server"}
		if guest {
			p.GuestTools = []string{}
		}
		if _, err := s.Start(context.Background(), p); err != nil {
			t.Fatalf("guest=%v: start error = %v", guest, err)
		}
		if _, err := s.prepareSpace(context.Background(), "server", ""); err != nil {
			t.Fatalf("prepare error = %v", err)
		}
	}
}

func TestInboxAgentTreatsLegacyWorkAsPersonal(t *testing.T) {
	for _, trust := range []string{"", "personal", "work"} {
		for _, explicit := range []bool{false, true} {
			t.Run("trust="+trust+"/explicit="+map[bool]string{true: "true", false: "false"}[explicit], func(t *testing.T) {
				h := agentHub(t)
				machine := "server"
				cfg := InboxAgentConfig{Enabled: true}
				if explicit {
					machine, cfg.Machine = "twin", "twin"
					h.f.setSessions(machine)
				}
				delegationMachineTrust(t, h.Service, machine, trust)
				it := actionItem("event", time.Now())
				it.Agent = &InboxAgent{State: AgentRunning, ProcessingTurn: "machine-trust"}
				h.inbox.mu.Lock()
				h.inbox.items[it.ID] = it
				h.inbox.mu.Unlock()
				mid, sid, err := h.startInboxAgent(context.Background(), cfg, it, "Handle this message")
				if err != nil || mid != machine || sid == "" || h.f.made != 1 {
					t.Fatalf("trust %q start: %s/%s, %v", trust, mid, sid, err)
				}
			})
		}
	}
}

func TestInboxResumesOnLegacyWorkMachine(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	ctx := context.Background()
	delegationMachineTrust(t, h.Service, "work", "work")
	it := actionItem("event", time.Now())
	it.Agent = &InboxAgent{State: AgentRunning, MachineID: "work", SessionID: "twin-session"}
	h.inbox.mu.Lock()
	h.inbox.items[it.ID] = it
	h.inbox.mu.Unlock()
	h.inbox.tell(it, inboxNote{Name: prompts.NoteInstructed, Text: "Update"}, true, time.Now())
	h.originSet(ctx, "work", "twin-session", OriginInbox, it.ID, "")
	if _, found := h.conversationsByEvent(ctx)[it.ID]; !found {
		t.Fatal("legacy work conversation not eligible for adoption")
	}
	h.deliverNotes(ctx, it)
	if len(h.f.sends) == 0 || (it.Handling != nil && it.Handling.State == HandlingFailed) {
		t.Fatalf("failed to resume legacy work conversation: sends=%v, handling=%+v", h.f.sends, it.Handling)
	}
}
