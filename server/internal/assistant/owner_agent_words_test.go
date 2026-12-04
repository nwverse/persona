//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ownerInputEvents are the owner's messages to Agents a service without a database kept, oldest first.
func ownerInputEvents(s *Service) []db.WorkEvent {
	var out []db.WorkEvent
	for _, e := range testEvents(s) {
		if e.Kind == ownerAgentInputEvent {
			out = append(out, e)
		}
	}
	return out
}

// Only a send from the owner's own app is recorded as the owner's words to an Agent (#22076): the Agent-message route
// proves nothing about who wrote what it delivers (#22055), and a command or someone else's provenance is not the
// owner's words, as the chat search index reads them for Persona's own conversations (#22046).
func TestOnlyTheOwnersAppSendsAreRecordedAsTheirWordsToAnAgent(t *testing.T) {
	ref := SessionRef{MachineID: "mbp", SessionID: "a-app"}
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	notice := prompts.MessageSourceText("The task is done.", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"})
	relay := prompts.RenderRelay(prompts.Relay{FromID: "c1", FromTitle: "Research", Tool: "conversation_send", Hop: 1, MaxHops: 4, Text: "Read the result."})
	followup := "⏰ Check（你之前安排的跟进）\n\nRead the result." // i18n-ignore: exact legacy generated template

	for name, c := range map[string]struct{ text, source string }{
		"the Agent-message route": {"Park the check.", assistantwire.InputAgentMessage},
		"an older hub's terminal": {"Park the check.", assistantwire.OwnerInputTerminal},
		"no source at all":        {"Park the check.", ""},
		"a slash command":         {"/compact", assistantwire.OwnerInputApp},
		"blank":                   {"   ", assistantwire.OwnerInputApp},
		"a notice":                {notice, assistantwire.OwnerInputApp},
		"another conversation":    {relay, assistantwire.OwnerInputApp},
		"a scheduled follow-up":   {followup, assistantwire.OwnerInputApp},
	} {
		s := withKnowledge(&Service{})
		s.noteOwnerAgentInput(ref, c.text, c.source, at)
		if got := ownerInputEvents(s); len(got) != 0 {
			t.Errorf("%s was recorded as the owner's words: %+v", name, got)
		}
	}

	// A message the owner pasted that quotes one of those templates is still theirs: ProtectUserMessage marks it.
	s := withKnowledge(&Service{})
	s.noteOwnerAgentInput(ref, "Make the sign-in button obvious.", assistantwire.OwnerInputApp, at)
	s.noteOwnerAgentInput(ref, prompts.ProtectUserMessage(notice), assistantwire.OwnerInputApp, at.Add(time.Minute))
	got := ownerInputEvents(s)
	if len(got) != 2 {
		t.Fatalf("the owner's own sends recorded %+v", got)
	}
	if got[0].MachineID != "mbp" || got[0].SessionID != "a-app" || !got[0].At.Equal(at) {
		t.Fatalf("the hub's own time and target were not kept: %+v", got[0])
	}
	if ownerAgentInputText(got[0].Detail) != "Make the sign-in button obvious." {
		t.Fatalf("words %q", ownerAgentInputText(got[0].Detail))
	}

	// Nothing is recorded without a target, and a long message is clipped the way OwnerWords clips.
	s = withKnowledge(&Service{})
	s.noteOwnerAgentInput(SessionRef{SessionID: "a-app"}, "No machine.", assistantwire.OwnerInputApp, at)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp"}, "No session.", assistantwire.OwnerInputApp, at)
	s.noteOwnerAgentInput(ref, strings.Repeat("x", weeklyReviewWordsMax+100), assistantwire.OwnerInputApp, at)
	got = ownerInputEvents(s)
	if len(got) != 1 {
		t.Fatalf("a message without a target was recorded: %+v", got)
	}
	if n := len([]rune(ownerAgentInputText(got[0].Detail))); n > weeklyReviewWordsMax+1 {
		t.Fatalf("a long message kept %d characters", n)
	}
}

// owner_messages is answered through the kernel's tool slot (owner_messages_wire.go, kernel/seam): a call from the
// owner's own conversation comes through Service.tool's checks to the component, which reads the computer's sessions
// and asks its node for senders; a conversation that writes to other people, a guest and the hub's own call are
// refused.
func TestOwnerMessagesIsAnsweredThroughTheKernel(t *testing.T) {
	ft := newFleetTestNoStore(t)
	in := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	ft.d.setSessions("mac", []proto.Session{{SessionID: "web", Title: "Web", Cwd: "/home/u/code/web", UpdatedAt: in}})
	var asked []string
	// Pages come through the hub (Service.call), the node search straight from the devices (Service.nodeCall).
	ft.f.mu.Lock()
	ft.f.sessions["mac"] = nil
	if ft.f.nodes == nil {
		ft.f.nodes = map[string]nodeAnswer{}
	}
	ft.f.nodes[DeviceSessionItems] = func(_ string, _ json.RawMessage) (any, error) {
		asked = append(asked, DeviceSessionItems)
		return map[string]any{"has_more": false, "items": []proto.Item{
			{ID: "u1", Seq: 1, TS: in, Role: "user", Kind: proto.KindText, Text: "Please rename the settings tab everywhere in the app."},
		}}, nil
	}
	ft.f.mu.Unlock()
	ft.d.machines["mac"].call = func(method string, _ json.RawMessage) (any, error) {
		asked = append(asked, method)
		if method == proto.MethodSessionsSenders {
			return proto.SendersResult{Senders: []proto.SenderMatch{}, Stats: proto.SendersStats{Complete: true}}, nil
		}
		return map[string]any{}, nil
	}
	args := json.RawMessage(`{"since":"2026-11-20T00:00:00Z","until":"2026-11-27T00:00:00Z"}`)
	res := ft.s.tool(context.Background(), ToolCall{MachineID: "mac", SessionID: "main", Name: "owner_messages", Arguments: args})
	if res.IsError || !strings.Contains(res.Content[0].Text, `"owner_typed":1`) {
		t.Fatalf("through Service.tool: %+v", res)
	}
	if !slices.Contains(asked, DeviceSessionItems) || !slices.Contains(asked, proto.MethodSessionsSenders) {
		t.Fatalf("the node was asked %v", asked)
	}

	ft.s.origins.mu.Lock()
	ft.s.origins.loaded = true
	ft.s.origins.m = map[string]*convOrigin{
		"twin": {MachineID: "mac", Origin: OriginInbox, At: in},
		"lark": {MachineID: "mac", Origin: OriginLarkAgent, At: in},
	}
	ft.s.origins.mu.Unlock()
	// The inbox twin is refused before the kernel, by the Inbox's own tool policy; the others by the tool's wiring.
	if res := ft.s.tool(context.Background(), ToolCall{MachineID: "mac", SessionID: "twin", Name: "owner_messages", Arguments: args}); !res.IsError {
		t.Errorf("an inbox twin was answered: %+v", res)
	}
	for name, call := range map[string]ToolCall{
		"a Lark /agent chat": {MachineID: "mac", SessionID: "lark", Name: "owner_messages", Arguments: args},
		"the hub's own run":  {MachineID: "mac", Name: "owner_messages", Arguments: args},
	} {
		if res := ft.s.tool(context.Background(), call); !res.IsError || !strings.Contains(res.Content[0].Text, "only available") {
			t.Errorf("%s was answered: %+v", name, res)
		}
	}
}
