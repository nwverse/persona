//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/ownerwordstest"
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
		s.noteOwnerAgentInput(ref, c.text, c.source, "", at)
		if got := ownerInputEvents(s); len(got) != 0 {
			t.Errorf("%s was recorded as the owner's words: %+v", name, got)
		}
	}

	// A message the owner pasted that quotes one of those templates is still theirs: ProtectUserMessage marks it.
	s := withKnowledge(&Service{})
	s.noteOwnerAgentInput(ref, "Make the sign-in button obvious.", assistantwire.OwnerInputApp, "", at)
	s.noteOwnerAgentInput(ref, prompts.ProtectUserMessage(notice), assistantwire.OwnerInputApp, "", at.Add(time.Minute))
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
	s.noteOwnerAgentInput(SessionRef{SessionID: "a-app"}, "No machine.", assistantwire.OwnerInputApp, "", at)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp"}, "No session.", assistantwire.OwnerInputApp, "", at)
	s.noteOwnerAgentInput(ref, strings.Repeat("x", weeklyReviewWordsMax+100), assistantwire.OwnerInputApp, "", at)
	got = ownerInputEvents(s)
	if len(got) != 1 {
		t.Fatalf("a message without a target was recorded: %+v", got)
	}
	if n := len([]rune(ownerAgentInputText(got[0].Detail))); n > weeklyReviewWordsMax+1 {
		t.Fatalf("a long message kept %d characters", n)
	}
}

// memWords is the test service's database with the queue of the owner's words in memory (ownerwordstest).
type memWords struct {
	*memStore
	*ownerwordstest.Store
}

// newWordsService is a test service whose database keeps the queue of the owner's words in memory.
func newWordsService(t *testing.T, f *fakeHub) (*Service, *ownerwordstest.Store) {
	t.Helper()
	st := memWords{memStore: &memStore{}, Store: &ownerwordstest.Store{}}
	return withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})), st.Store
}

// What noteOwnerAgentInput records joins the queue of the owner's words too (ownerwords), named by the send's client
// message id, which the work event keeps as well, with the Agent's tab, directory and title; a send through another
// route, a command, or one to a health-space session does not.
func TestOwnerAppSendsJoinTheQueue(t *testing.T) {
	s, st := newWordsService(t, newFakeHub().withMachine())
	devs := newFleetDevs()
	devs.add("mbp", "MacBook")
	devs.setSessions("mbp", []proto.Session{
		{MachineID: "mbp", SessionID: "a-1", Title: "Fix the login", Cwd: "/work/app", SpaceKind: "herdr", TabID: "t1", SlotID: "t1", SlotName: "fix-login"},
		{MachineID: "mbp", SessionID: "a-health", Title: "Sleep notes", Space: SpaceHealth},
	})
	s.devs = devs
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	ref := SessionRef{MachineID: "mbp", SessionID: "a-1"}

	s.noteOwnerAgentInput(ref, "Make the sign-in button obvious.", assistantwire.OwnerInputApp, "c-9", at)
	s.noteOwnerAgentInput(ref, "No id on this one.", assistantwire.OwnerInputApp, "", at.Add(time.Minute))
	s.noteOwnerAgentInput(ref, "Another Agent wrote this.", assistantwire.InputAgentMessage, "c-10", at)
	s.noteOwnerAgentInput(ref, "/compact", assistantwire.OwnerInputApp, "c-11", at)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp", SessionID: "a-health"}, "Note my sleep.", assistantwire.OwnerInputApp, "c-12", at)
	s.waitWorkEvents()

	rows := st.Rows()
	slices.SortFunc(rows, func(a, b db.OwnerUtteranceRow) int { return a.At.Compare(b.At) })
	if len(rows) != 2 {
		t.Fatalf("the queue holds %d lines, want 2: %+v", len(rows), rows)
	}
	first, second := rows[0], rows[1]
	if first.ItemID != "c-9" || first.SessionID != "a-1" || first.TabTitle != "fix-login" || first.Directory != "/work/app" ||
		first.ConversationTitle != "Fix the login" || !first.At.Equal(at) || first.Source != db.UtteranceSourceOwnerApp {
		t.Fatalf("the app send: %+v", first)
	}
	var evidence map[string]any
	if err := json.Unmarshal(first.Evidence, &evidence); err != nil || evidence["rule"] != "owner_input" || evidence["client_msg_id"] != "c-9" {
		t.Fatalf("its evidence: %s", first.Evidence)
	}
	if second.ItemID != "at:"+at.Add(time.Minute).Format(time.RFC3339Nano) || second.Text != "No id on this one." {
		t.Fatalf("a send without a client message id: %+v", second)
	}
	// The work event keeps the client message id, so the backfill names the send the same way.
	var ids []string
	for _, e := range ownerInputEvents(s) {
		ids = append(ids, ownerwords.OwnerInputClientMsgID(e.Detail))
	}
	if !slices.Contains(ids, "c-9") || !slices.Contains(ids, "") {
		t.Fatalf("the events' client message ids: %q", ids)
	}
}
