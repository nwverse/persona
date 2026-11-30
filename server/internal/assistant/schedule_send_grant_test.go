package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// postTask is a routine whose whole job is to post one text message into one chat, in bypassPermissions (#18642).
func postTask() Task {
	return Task{ID: "post", Title: "Weekly reminder", Prompt: "Post the weekly reminder to the team chat", Repeat: repeatDaily,
		Time: "09:00", Enabled: true, PermissionMode: proto.ModeBypass, CreatedBy: "assistant"}
}

func sendCommand(chat string) string {
	return `ex POST /conversations/` + chat + `/messages '{"text":"Weekly reminder"}'`
}

// bashUse is the agent's Bash call id of command, as its transcript has it while the hook asks.
func bashUse(id, command string) proto.Item {
	input, _ := json.Marshal(map[string]string{"command": command, "description": "Post the reminder"})
	return proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: id, ToolInput: input}
}

// sendRound is round for a send: the round's conversation ends with the Bash call (toolu_<chat>) of the send into chat
// instead of a task_plan call, and the computer lists the conversation as Claude Code's.
func (g *sendFixture) sendRound(id, chat string, extra ...proto.Item) (string, string) {
	g.t.Helper()
	machine, session := g.round(id, nil, extra...)
	g.grantFixture.mu.Lock()
	g.items[len(g.items)-1] = bashUse("toolu_"+chat, sendCommand(chat))
	numberItems(g.items)
	g.grantFixture.mu.Unlock()
	g.f.setSessions(machine, proto.Session{MachineID: machine, SessionID: session, Agent: "claude"})
	return machine, session
}

// sendFixture is a grantFixture behind a hub that relays the grant's removal (Hello.SendGrantRevoke), whose node
// acknowledges a strict read as one (strict_read), as the native node does; it records whether each read was strict.
type sendFixture struct {
	*grantFixture
	mu     sync.Mutex
	reads  []bool
	noAck  bool                     // the node does not acknowledge strict reads (a runtime's page)
	before func(n int) []proto.Item // what the n-th read sees instead of the fixture's items (nil: them)
}

func newSendFixture(t *testing.T, tasks ...Task) *sendFixture {
	t.Helper()
	g := &sendFixture{grantFixture: newGrantFixture(t, tasks...)}
	g.f.setHello(func(h *Hello) { h.SendGrantRevoke = true })
	g.f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Strict bool `json:"strict_read"`
		}
		_ = json.Unmarshal(raw, &p)
		g.mu.Lock()
		g.reads = append(g.reads, p.Strict)
		n, noAck, before := len(g.reads), g.noAck, g.before
		g.mu.Unlock()
		g.grantFixture.mu.Lock()
		items := slices.Clone(g.items)
		g.grantFixture.mu.Unlock()
		if before != nil {
			if early := before(n); early != nil {
				items = early
			}
		}
		out := map[string]any{"items": items, "has_more": false}
		if p.Strict && !noAck {
			out["strict_read"] = true
		}
		return out, nil
	})
	return g
}

func (g *sendFixture) strictReads() []bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reads)
}

// sendCard is the node's bypass card for the send into chat from session: one plain text message, as the gate names
// it, with the hook's tool-use id.
func sendCard(id, machine, session, chat string) proto.Interaction {
	input, _ := json.Marshal(map[string]string{"command": sendCommand(chat), "description": "Post the reminder"})
	return proto.Interaction{ID: id, MachineID: machine, SessionID: session, Kind: proto.IxPermission, ToolName: "Lark",
		ToolUseID: "toolu_" + chat, ToolInput: input, OutwardWrite: true, Detachable: true, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour),
		RoutineSends: []proto.RoutineSend{{Plugin: "chat-ext", Gate: "ex", Chat: chat, Route: proto.RoutineSendRoute(chat), ChatName: "Team"}}}
}

// ownerAnswer is an answer the hub vouches came from the owner's own full-access device (devicewire.IsOwnerAnswer).
func ownerAnswer() context.Context { return devicewire.WithOwnerAnswer(context.Background()) }

// shownCard is a card the apps were shown, with what the node hears once it is answered.
type shownCard struct {
	t     *testing.T
	s     *Service
	ix    proto.Interaction
	heard chan proto.Resolution
}

// shown asks with ix and returns the card as the apps get it.
func shown(t *testing.T, s *Service, ix proto.Interaction) *shownCard {
	t.Helper()
	c := &shownCard{t: t, s: s, heard: make(chan proto.Resolution, 1)}
	go func() { res, _ := s.nodeInteraction(context.Background(), ix); c.heard <- res }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, p := range s.pendingInteractions() {
			if p.ID == ix.ID {
				c.ix = p
				return c
			}
		}
		select {
		case got := <-c.heard:
			t.Fatalf("%s was answered without a card: %+v", ix.ID, got)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never showed", ix.ID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// try answers the card from ctx and returns the error the answer got (the card stays when there is one).
func (c *shownCard) try(ctx context.Context, r proto.Resolution) error {
	return c.s.resolveApproved(ctx, c.ix.ID, r, nil)
}

// answer answers the card as the owner and returns what the node hears.
func (c *shownCard) answer(r proto.Resolution) proto.Resolution {
	c.t.Helper()
	if err := c.try(ownerAnswer(), r); err != nil {
		c.t.Fatalf("answer %s: %v", c.ix.ID, err)
	}
	select {
	case got := <-c.heard:
		return got
	case <-time.After(5 * time.Second):
		c.t.Fatalf("%s: no answer", c.ix.ID)
	}
	return proto.Resolution{}
}

func (c *shownCard) pending() bool {
	return slices.ContainsFunc(c.s.pendingInteractions(), func(p proto.Interaction) bool { return p.ID == c.ix.ID })
}

// answeredAtOnce asks with ix and returns what the node hears, failing when a card shows instead.
func answeredAtOnce(t *testing.T, s *Service, ix proto.Interaction) proto.Resolution {
	t.Helper()
	out := make(chan proto.Resolution, 1)
	go func() { res, _ := s.nodeInteraction(context.Background(), ix); out <- res }()
	select {
	case got := <-out:
		return got
	case <-time.After(3 * time.Second):
		t.Fatalf("%s showed a card (pending %d)", ix.ID, len(s.pendingInteractions()))
	}
	return proto.Resolution{}
}

var yes, no = true, false

// grantOnce runs the first round of post, whose send card offers the grant, and answers it Always allow as the owner.
func grantOnce(t *testing.T, g *sendFixture) {
	t.Helper()
	machine, session := g.sendRound("post", "oc_team")
	card := shown(t, g.s, sendCard("ix_first", machine, session, "oc_team"))
	if card.ix.AlwaysHonored == nil || !*card.ix.AlwaysHonored || !strings.Contains(card.ix.AlwaysLabel, "Weekly reminder") ||
		!strings.Contains(card.ix.AlwaysLabel, "Team") {
		t.Fatalf("a routine's send card does not offer its grant for the chat: honored %v label %q", card.ix.AlwaysHonored, card.ix.AlwaysLabel)
	}
	if got := card.answer(proto.Resolution{Allow: &yes, Always: true}); got.Allow == nil || !*got.Allow || got.Remembered || got.RoutineGranted {
		t.Fatalf("the owner's own answer: %+v", got)
	}
	task, _ := taskByID(g.s, "post")
	g2 := task.liveSendGrant()
	want := machine + "|chat-ext|ex||POST /conversations/oc_team/messages"
	if g2 == nil || len(g2.Sends) != 1 || g2.Sends[0].Chat != "oc_team" || g2.Sends[0].Key != want || g2.Sends[0].Machine != machine ||
		g2.Sends[0].Plugin != "chat-ext" || g2.Sends[0].ChatName != "Team" || g2.Sends[0].Title != "Lark" {
		t.Fatalf("the routine's send grant: %+v", task.SendGrant)
	}
	g.s.endRound(machine, session, "post")
}

// The owner answers Always allow on the send card of a routine's round; its next round, a clean one, sends into that
// chat with no card (#18642), after a strict read of the round. On main every round asked and the Always was dropped.
func TestRoutineSendsWhereItsOwnerGranted(t *testing.T) {
	g := newSendFixture(t, postTask())
	grantOnce(t, g)

	machine, session := g.sendRound("post", "oc_team", toolUse("ToolSearch"), toolResult())
	if !g.s.cleanRoundSession(session) {
		t.Fatal("a routine with a send grant did not start a clean round")
	}
	got := answeredAtOnce(t, g.s, sendCard("ix_granted", machine, session, "oc_team"))
	if got.Allow == nil || !*got.Allow || !got.Remembered || !got.RoutineGranted {
		t.Fatalf("the granted send: %+v", got)
	}
	if n := len(g.s.pendingInteractions()); n != 0 {
		t.Fatalf("%d cards pending for a granted send", n)
	}
	if r := g.strictReads(); len(r) == 0 || !r[len(r)-1] {
		t.Fatalf("the round's conversation was not read strictly: %v", r)
	}
}

// What the grant does not cover still asks, and its card does not take the routine's grant for a conversation that
// is not the routine's.
func TestRoutineSendGrantStillAsks(t *testing.T) {
	t.Run("another chat", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_other")
		shown(t, g.s, sendCard("ix_other", machine, session, "oc_other")).answer(proto.Resolution{Allow: &no})
	})
	t.Run("not the routine's conversation", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		card := shown(t, g.s, sendCard("ix_ordinary", "box", "ordinary-chat", "oc_team"))
		if card.ix.AlwaysLabel != "" {
			t.Fatalf("an ordinary conversation's card offers a routine's grant: %q", card.ix.AlwaysLabel)
		}
		card.answer(proto.Resolution{Allow: &no})
	})
	t.Run("after outside content", func(t *testing.T) {
		for _, tool := range []string{"Read", "WebFetch", "Bash", "mcp__persona__inbox_list"} {
			g := newSendFixture(t, postTask())
			grantOnce(t, g)
			machine, session := g.sendRound("post", "oc_team", toolUse(tool), toolResult())
			shown(t, g.s, sendCard("ix_outside", machine, session, "oc_team")).answer(proto.Resolution{Allow: &no})
		}
	})
	t.Run("a message in the round", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team", proto.Item{Role: "user", Kind: proto.KindText, Text: "also say hi"})
		shown(t, g.s, sendCard("ix_msg", machine, session, "oc_team")).answer(proto.Resolution{Allow: &no})
	})
	t.Run("another command than the transcript's", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		ix := sendCard("ix_cmd", machine, session, "oc_team")
		ix.ToolInput = json.RawMessage(`{"command":"ex POST /conversations/oc_team/messages '{\"text\":\"other\"}'"}`)
		shown(t, g.s, ix).answer(proto.Resolution{Allow: &no})
	})
	// Review finding 6: a read that has not caught up with the hook ends with an earlier identical Bash call; its
	// tool-use id is not the hook's, so it is not this call.
	t.Run("an earlier identical call in a stale read", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		ix := sendCard("ix_stale", machine, session, "oc_team")
		ix.ToolUseID = "toolu_new_call_not_read_yet"
		shown(t, g.s, ix).answer(proto.Resolution{Allow: &no})
	})
	t.Run("a card without the hook's tool-use id", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		ix := sendCard("ix_noid", machine, session, "oc_team")
		ix.ToolUseID = ""
		shown(t, g.s, ix).answer(proto.Resolution{Allow: &no})
	})
	t.Run("a route the grant does not name", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		ix := sendCard("ix_route", machine, session, "oc_team")
		ix.RoutineSends[0].Route = "POST /conversations/oc_team/files"
		card := shown(t, g.s, ix)
		if card.ix.AlwaysLabel != "" {
			t.Fatalf("a malformed send is offered a grant: %q", card.ix.AlwaysLabel)
		}
		card.answer(proto.Resolution{Allow: &no})
	})
	// Review finding 7: a grant is the computer's its round ran on; the same routine running elsewhere asks.
	t.Run("another computer", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		task, _ := taskByID(g.s, "post")
		moved := *task.SendGrant
		moved.Sends = slices.Clone(moved.Sends)
		moved.Sends[0].Machine = "elsewhere"
		moved.Sends[0].Key = strings.Replace(moved.Sends[0].Key, "server|", "elsewhere|", 1)
		task.SendGrant = &moved
		setTasks(g.s, task)
		machine, session := g.sendRound("post", "oc_team")
		shown(t, g.s, sendCard("ix_elsewhere", machine, session, "oc_team")).answer(proto.Resolution{Allow: &no})
	})
	t.Run("another account", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		ix := sendCard("ix_account", machine, session, "oc_team")
		ix.RoutineSends[0].Account = "2"
		card := shown(t, g.s, ix)
		if !strings.Contains(card.ix.AlwaysLabel, "account 2") && !strings.Contains(card.ix.AlwaysLabel, "账号 2") {
			t.Fatalf("the offer does not name the account it sends as: %q", card.ix.AlwaysLabel)
		}
		card.answer(proto.Resolution{Allow: &no})
	})
	t.Run("another extension's gate of the same name", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		ix := sendCard("ix_plugin", machine, session, "oc_team")
		ix.RoutineSends[0].Plugin = "other-ext"
		shown(t, g.s, ix).answer(proto.Resolution{Allow: &no})
	})
	// Review finding 4: a conversation the machine does not list as Claude Code's is not offered a grant.
	t.Run("a conversation not listed as Claude Code's", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		g.f.setSessions(machine)
		card := shown(t, g.s, sendCard("ix_unlisted", machine, session, "oc_team"))
		if card.ix.AlwaysLabel != "" || card.ix.AlwaysHonored == nil || *card.ix.AlwaysHonored {
			t.Fatalf("an unlisted conversation's card offers a grant: %v %q", card.ix.AlwaysHonored, card.ix.AlwaysLabel)
		}
		card.answer(proto.Resolution{Allow: &no})
	})
	t.Run("the prompt changed", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		body := `{"title":"Weekly reminder","prompt":"Post the weekly reminder and the agenda","repeat":"daily","time":"09:00","enabled":true,"permission_mode":"bypassPermissions"}`
		if w := scheduleRequest(g.s, "PUT", "tasks/post", body); w.Code != http.StatusOK {
			t.Fatalf("PUT: %d %s", w.Code, w.Body)
		}
		if task, _ := taskByID(g.s, "post"); task.SendGrant != nil {
			t.Fatalf("a prompt change kept the send grant: %+v", task.SendGrant)
		}
		machine, session := g.sendRound("post", "oc_team")
		shown(t, g.s, sendCard("ix_changed", machine, session, "oc_team")).answer(proto.Resolution{Allow: &no})
	})
}

// Only the owner's own Always, from a full-access device the hub vouches for, adds to the grant (review finding 1:
// an extension may answer a visible card). An Allow once or the assistant's answer add nothing; an Always that cannot
// be kept is refused with its reason and the card stays (review finding 8), never taken as a one-time allow.
func TestRoutineSendGrantIsTheOwnersOnly(t *testing.T) {
	for name, task := range map[string]Task{
		"facts":          func() Task { t := postTask(); t.Facts = true; return t }(),
		"a space's task": func() Task { t := postTask(); t.Space = "health"; return t }(),
	} {
		t.Run(name, func(t *testing.T) {
			g := newSendFixture(t, task)
			machine, session := g.sendRound("post", "oc_team")
			card := shown(t, g.s, sendCard("ix_1", machine, session, "oc_team"))
			if card.ix.AlwaysLabel != "" {
				t.Fatalf("a round that may read outside content offers the grant: %q", card.ix.AlwaysLabel)
			}
			// An Always sent anyway (an older app) is refused, not taken as a one-time allow.
			if err := card.try(ownerAnswer(), proto.Resolution{Allow: &yes, Always: true}); !errors.Is(err, errRoutineSendStale) || !card.pending() {
				t.Fatalf("an Always on a card that offers none: %v (pending %v)", err, card.pending())
			}
			card.answer(proto.Resolution{Allow: &yes})
			if task, _ := taskByID(g.s, "post"); task.SendGrant != nil {
				t.Fatalf("granted: %+v", task.SendGrant)
			}
		})
	}
	t.Run("allow once and the assistant", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_once", machine, session, "oc_team"))
		card.answer(proto.Resolution{Allow: &yes})
		machine, session = g.sendRound("post", "oc_team")
		card = shown(t, g.s, sendCard("ix_assistant", machine, session, "oc_team"))
		card.answer(proto.Resolution{Allow: &yes, Always: true, AnsweredBy: proto.AnsweredByAssistant, Reason: "routine"})
		if task, _ := taskByID(g.s, "post"); task.SendGrant != nil {
			t.Fatalf("granted without the owner's own Always: %+v", task.SendGrant)
		}
	})
	t.Run("an extension's answer", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_ext", machine, session, "oc_team"))
		ext := db.WithEndedBy(context.Background(), db.EndedByExtension)
		if err := card.try(ext, proto.Resolution{Allow: &yes, Always: true}); !errors.Is(err, errRoutineSendOwner) {
			t.Fatalf("an extension's Always: %v", err)
		}
		if task, _ := taskByID(g.s, "post"); task.SendGrant != nil || !card.pending() {
			t.Fatalf("an extension's Always granted (%+v) or took the card (pending %v)", task.SendGrant, card.pending())
		}
		card.answer(proto.Resolution{Allow: &yes}) // the owner can still allow it once
	})
	t.Run("the task changed before the answer", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_edit", machine, session, "oc_team"))
		body := `{"title":"Weekly reminder","prompt":"Post the agenda instead","repeat":"daily","time":"09:00","enabled":true,"permission_mode":"bypassPermissions"}`
		if w := scheduleRequest(g.s, "PUT", "tasks/post", body); w.Code != http.StatusOK {
			t.Fatalf("PUT: %d %s", w.Code, w.Body)
		}
		if err := card.try(ownerAnswer(), proto.Resolution{Allow: &yes, Always: true}); !errors.Is(err, errRoutineSendStale) || !card.pending() {
			t.Fatalf("an Always for a changed task: %v (pending %v)", err, card.pending())
		}
		card.answer(proto.Resolution{Allow: &yes})
	})
	t.Run("an app cannot claim the manager's answer", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_forged", machine, session, "oc_team"))
		if got := card.answer(proto.Resolution{Allow: &yes, RoutineGranted: true}); got.RoutineGranted {
			t.Fatalf("an answer claimed a send grant: %+v", got)
		}
	})
}

// Review finding 5: the offer is the occurrence the apps were shown. Another occurrence under the same id (one that
// admission refused after it displaced the offer) cannot make the owner's Always grant a chat they never saw.
func TestRoutineSendOfferIsTheShownOccurrence(t *testing.T) {
	g := newSendFixture(t, postTask())
	machine, session := g.sendRound("post", "oc_team")
	card := shown(t, g.s, sendCard("ix_twice", machine, session, "oc_team"))
	other := sendCard("ix_twice", machine, session, "oc_other")
	other.CreatedAt = card.ix.CreatedAt.Add(time.Second)
	round, _ := taskByID(g.s, "post")
	g.s.noteSendOffer(other.ID, sendOffer{task: "post", basis: round.grantBasis(), ix: other, at: time.Now()})
	if err := card.try(ownerAnswer(), proto.Resolution{Allow: &yes, Always: true}); !errors.Is(err, errRoutineSendStale) {
		t.Fatalf("an Always after another occurrence displaced the offer: %v", err)
	}
	if task, _ := taskByID(g.s, "post"); task.SendGrant != nil {
		t.Fatalf("granted another occurrence's chat: %+v", task.SendGrant)
	}
	card.answer(proto.Resolution{Allow: &no})
}

// Review finding 8: the offer lives in memory, so a card restored after a restart no longer offers its Always.
func TestRestoredRoutineSendCardOffersNoAlways(t *testing.T) {
	g := newSendFixture(t, postTask())
	kept := true
	ix := sendCard("ix_restored", "server", "s1", "oc_team")
	ix.AlwaysHonored, ix.AlwaysLabel = &kept, "from now on…"
	g.s.restoreInteractionPolicy(context.Background(), &ix)
	if ix.AlwaysHonored == nil || *ix.AlwaysHonored || ix.AlwaysLabel != "" {
		t.Fatalf("a restored routine send card: honored %v label %q", ix.AlwaysHonored, ix.AlwaysLabel)
	}
}

// The routine's page lists the grant and removes one send or all of it; no app body sets it.
func TestRoutineSendGrantRemoveAndNoAppBody(t *testing.T) {
	g := newSendFixture(t, postTask())
	grantOnce(t, g)
	w := scheduleRequest(g.s, "DELETE", "tasks/post/send-grant", `{"key":"server|chat-ext|ex||POST /conversations/oc_other/messages"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("remove another send: %d %s", w.Code, w.Body)
	}
	var v struct{ Task Task }
	if json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Task.SendGrant == nil || len(v.Task.SendGrant.Sends) != 1 {
		t.Fatalf("the page's view after removing nothing: %s", w.Body)
	}
	key := v.Task.SendGrant.Sends[0].Key
	if w := scheduleRequest(g.s, "DELETE", "tasks/post/send-grant", `{"key":"`+key+`"}`); w.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if task, _ := taskByID(g.s, "post"); task.SendGrant != nil {
		t.Fatalf("the page's Remove kept the grant: %+v", task.SendGrant)
	}
	grantOnce(t, g)
	if w := scheduleRequest(g.s, "DELETE", "tasks/post/send-grant", ``); w.Code != http.StatusOK {
		t.Fatalf("remove all: %d %s", w.Code, w.Body)
	}
	if task, _ := taskByID(g.s, "post"); task.SendGrant != nil {
		t.Fatalf("Remove all kept the grant: %+v", task.SendGrant)
	}
	if w := scheduleRequest(g.s, "DELETE", "tasks/gone/send-grant", ``); w.Code != http.StatusNotFound {
		t.Fatalf("remove on a deleted task: %d", w.Code)
	}
	grant := `"send_grant":{"basis":"x","sends":[{"key":"server|chat-ext|ex||POST /conversations/oc_team/messages","machine":"server","gate":"ex","chat":"oc_team","route":"POST /conversations/oc_team/messages"}]}`
	v = struct{ Task Task }{}
	created := scheduleRequest(g.s, "POST", "tasks", `{"title":"New","prompt":"x","repeat":"daily","time":"09:00","enabled":true,`+grant+`}`)
	if created.Code != http.StatusOK || json.Unmarshal(created.Body.Bytes(), &v) != nil || v.Task.SendGrant != nil {
		t.Fatalf("an app's new task carried a send grant: %d %s", created.Code, created.Body)
	}
	body := `{"title":"Weekly reminder","prompt":"Post the weekly reminder to the team chat","repeat":"daily","time":"10:00","enabled":true,"permission_mode":"bypassPermissions",` + grant + `}`
	if w := scheduleRequest(g.s, "PUT", "tasks/post", body); w.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	if task, _ := taskByID(g.s, "post"); task.SendGrant != nil {
		t.Fatalf("an app's edit set a send grant: %+v", task.SendGrant)
	}
}

// A node's command-gate card that names no Always keys (a bypassPermissions hard boundary) keeps nothing: the apps
// must not offer Always, even where the manager does not take the conversation for an assistant's (#18642).
func TestBypassGateCardOffersNoDroppedAlways(t *testing.T) {
	ix := alwaysIx("ix_gate", "conv")
	ix.Detachable = true
	if got := nodeCard(ix, true, false, false); honored(got) != "false" {
		t.Fatalf("a gate card with no keys: always_honored %s", honored(got))
	}
	ix.AlwaysKeys = []string{"lark:POST /conversations/*/messages"}
	if got := nodeCard(ix, true, false, true); honored(got) != "true" {
		t.Fatalf("a gate card with keys: always_honored %s", honored(got))
	}
	if got := nodeCard(alwaysIx("ix_agents", "agent"), true, false, false); honored(got) != "absent" {
		t.Fatalf("an Agents session's card: always_honored %s", honored(got))
	}
}

// Review 2, blocker 1: the grant is written only by the claim that wins the card, after every check that can still
// refuse the answer. An invalid answer writes nothing; a failed write releases the card for another answer.
func TestRoutineSendGrantIsWrittenOnlyByTheWinningClaim(t *testing.T) {
	t.Run("an invalid answer", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_invalid", machine, session, "oc_team"))
		if err := card.try(ownerAnswer(), proto.Resolution{Allow: &yes, Always: true, EditedText: "edited"}); err == nil {
			t.Fatal("an Always with edited text on a card without editable text was taken")
		}
		if task, _ := taskByID(g.s, "post"); task.SendGrant != nil || !card.pending() {
			t.Fatalf("an invalid answer wrote a grant (%+v) or took the card (pending %v)", task.SendGrant, card.pending())
		}
		card.answer(proto.Resolution{Allow: &yes, Always: true}) // the same card still takes a valid Always
		if task, _ := taskByID(g.s, "post"); task.liveSendGrant() == nil {
			t.Fatal("the valid Always after an invalid one granted nothing")
		}
	})
	t.Run("a write that fails", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_write", machine, session, "oc_team"))
		g.f.setHello(func(h *Hello) { h.SendGrantRevoke = false }) // the write refuses: the hub can no longer revoke
		if err := card.try(ownerAnswer(), proto.Resolution{Allow: &yes, Always: true}); !errors.Is(err, errRoutineSendStale) {
			t.Fatalf("a failed write: %v", err)
		}
		if task, _ := taskByID(g.s, "post"); task.SendGrant != nil || !card.pending() {
			t.Fatalf("a failed write left a grant (%+v) or took the card (pending %v)", task.SendGrant, card.pending())
		}
		if got := card.answer(proto.Resolution{Allow: &yes}); got.Allow == nil || !*got.Allow {
			t.Fatalf("Allow once after a failed write: %+v", got)
		}
	})
}

// Review 2, rows 8 and 9: a manager behind a hub that cannot relay the grant's removal neither offers nor uses one,
// and a late Always on a card whose offer is gone (restored after a restart) is refused, the card staying.
func TestRoutineSendGrantNeedsRevokeAndALiveOffer(t *testing.T) {
	t.Run("an older hub", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		g.f.setHello(func(h *Hello) { h.SendGrantRevoke = false })
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_old_hub", machine, session, "oc_team"))
		if card.ix.AlwaysLabel != "" || card.ix.AlwaysHonored == nil || *card.ix.AlwaysHonored {
			t.Fatalf("a card behind an older hub offers a grant: %v %q", card.ix.AlwaysHonored, card.ix.AlwaysLabel)
		}
		card.answer(proto.Resolution{Allow: &no})
	})
	t.Run("a late Always on a restored card", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		card := shown(t, g.s, sendCard("ix_late", machine, session, "oc_team"))
		// As restoreInteractionPolicy leaves it after a restart: no offer in memory, no Always shown.
		g.s.dropSendOffer(card.ix.ID)
		g.s.fleet.mu.Lock()
		notKept := false
		g.s.fleet.interactions[card.ix.ID].ix.AlwaysHonored, g.s.fleet.interactions[card.ix.ID].ix.AlwaysLabel = &notKept, ""
		g.s.fleet.mu.Unlock()
		if err := card.try(ownerAnswer(), proto.Resolution{Allow: &yes, Always: true}); !errors.Is(err, errRoutineSendStale) || !card.pending() {
			t.Fatalf("a late Always on a restored card: %v (pending %v)", err, card.pending())
		}
		card.answer(proto.Resolution{Allow: &yes})
	})
}

// Review 2, finding 5 (should-fix 4 and 5): the card waits a moment for its own call to reach the transcript, and
// only a read the node acknowledges as strict counts; past the wait, or without the acknowledgment, it asks.
func TestRoutineSendWaitsBrieflyForItsOwnCall(t *testing.T) {
	t.Run("published a moment later", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		start := len(g.strictReads())
		g.mu.Lock()
		g.before = func(n int) []proto.Item {
			if n-start <= 2 { // the first two reads come before Claude Code wrote the call
				g.grantFixture.mu.Lock()
				defer g.grantFixture.mu.Unlock()
				return slices.Clone(g.items[:len(g.items)-1])
			}
			return nil
		}
		g.mu.Unlock()
		if got := answeredAtOnce(t, g.s, sendCard("ix_late_write", machine, session, "oc_team")); !got.RoutineGranted {
			t.Fatalf("a call written a moment after the hook: %+v", got)
		}
	})
	t.Run("never published", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		g.mu.Lock()
		g.before = func(int) []proto.Item {
			g.grantFixture.mu.Lock()
			defer g.grantFixture.mu.Unlock()
			return slices.Clone(g.items[:len(g.items)-1])
		}
		g.mu.Unlock()
		started := time.Now()
		shown(t, g.s, sendCard("ix_never", machine, session, "oc_team")).answer(proto.Resolution{Allow: &no})
		if waited := time.Since(started); waited > 3*time.Second {
			t.Fatalf("the card waited %v for a call that never came", waited)
		}
	})
	// Review 3: one wall-clock deadline holds the whole wait, reads included: slow reads that never show the call
	// still give the card within about the deadline (it took about 1.9 s with 250 ms reads before).
	t.Run("slow reads", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		g.mu.Lock()
		g.before = func(int) []proto.Item {
			time.Sleep(250 * time.Millisecond)
			g.grantFixture.mu.Lock()
			defer g.grantFixture.mu.Unlock()
			return slices.Clone(g.items[:len(g.items)-1])
		}
		g.mu.Unlock()
		started := time.Now()
		ix := sendCard("ix_slow", machine, session, "oc_team")
		out := make(chan proto.Resolution, 1)
		go func() { res, _ := g.s.nodeInteraction(context.Background(), ix); out <- res }()
		for !slices.ContainsFunc(g.s.pendingInteractions(), func(p proto.Interaction) bool { return p.ID == ix.ID }) {
			if time.Since(started) > 5*time.Second {
				t.Fatal("the card never showed")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if waited := time.Since(started); waited > 1100*time.Millisecond {
			t.Fatalf("the card showed after %v: the wait is not bounded as a whole", waited)
		}
		if err := g.s.resolveApproved(ownerAnswer(), ix.ID, proto.Resolution{Allow: &no}, nil); err != nil {
			t.Fatal(err)
		}
		<-out
	})
	t.Run("a read not acknowledged as strict", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		grantOnce(t, g)
		machine, session := g.sendRound("post", "oc_team")
		g.mu.Lock()
		g.noAck = true
		g.mu.Unlock()
		shown(t, g.s, sendCard("ix_noack", machine, session, "oc_team")).answer(proto.Resolution{Allow: &no})
	})
	t.Run("a runtime's conversation", func(t *testing.T) {
		g := newSendFixture(t, postTask())
		machine, session := g.sendRound("post", "oc_team")
		g.f.setSessions(machine, proto.Session{MachineID: machine, SessionID: session, Agent: "claude", SourceKind: proto.SourceRuntime})
		card := shown(t, g.s, sendCard("ix_runtime", machine, session, "oc_team"))
		if card.ix.AlwaysLabel != "" {
			t.Fatalf("a runtime's conversation is offered a grant: %q", card.ix.AlwaysLabel)
		}
		card.answer(proto.Resolution{Allow: &no})
	})
}

// Review 2, item 7: the offer is noted only for the occurrence admitted under its id, so a second occurrence that
// admission refuses cannot take Always away from the card that was shown.
func TestRoutineSendOfferIsNotedOnAdmission(t *testing.T) {
	g := newSendFixture(t, postTask())
	machine, session := g.sendRound("post", "oc_team")
	card := shown(t, g.s, sendCard("ix_dup", machine, session, "oc_team"))
	dup := sendCard("ix_dup", machine, session, "oc_other")
	dup.ToolInput = card.ix.ToolInput // the same call, so that it too is in its round
	dup.ToolUseID = card.ix.ToolUseID
	dup.CreatedAt = card.ix.CreatedAt.Add(time.Second)
	if _, err := g.s.nodeInteraction(context.Background(), dup); err == nil {
		t.Fatal("a second occurrence under the same id was admitted")
	}
	card.answer(proto.Resolution{Allow: &yes, Always: true})
	task, _ := taskByID(g.s, "post")
	if g2 := task.liveSendGrant(); g2 == nil || len(g2.Sends) != 1 || g2.Sends[0].Chat != "oc_team" {
		t.Fatalf("the shown card's Always after a refused duplicate: %+v", task.SendGrant)
	}
}

// Review 2, blocker 1 on a prepared (detached) card, the shape a real gate card takes: while its caller waits, the
// owner's Always is written with the claim and the call is allowed; when the caller went away before the owner's
// Always, the answer ends without an allow (caller_gone) and no grant is left behind.
func TestRoutineSendGrantOnAPreparedCard(t *testing.T) {
	for _, gone := range []bool{false, true} {
		name := "the caller waits"
		if gone {
			name = "the caller is gone"
		}
		t.Run(name, func(t *testing.T) {
			ft := newFleetTest(t)
			preparedTestConversation(ft)
			ft.f.setHello(func(h *Hello) { h.SendGrantRevoke = true })
			setTasks(ft.s, postTask())
			ix := detachedTestCard("ix_routine_detached")
			ix.ToolUseID = "toolu_oc_team"
			ix.RoutineSends = []proto.RoutineSend{{Plugin: "chat-ext", Gate: "ex", Chat: "oc_team", Route: proto.RoutineSendRoute("oc_team")}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan proto.Resolution, 1)
			go func() { res, _ := ft.s.nodeInteraction(ctx, ix); done <- res }()
			ft.waitPending(1)
			// The card as a routine's round offers it.
			task, _ := taskByID(ft.s, "post")
			kept := true
			ft.s.fleet.mu.Lock()
			p := ft.s.fleet.interactions[ix.ID]
			p.ix.AlwaysHonored, p.ix.AlwaysLabel = &kept, "from now on…"
			shownIx := p.ix
			ft.s.fleet.mu.Unlock()
			ft.s.noteSendOffer(ix.ID, sendOffer{task: "post", basis: task.grantBasis(), ix: shownIx, at: time.Now()})

			if gone {
				cancel() // the original caller goes away before the owner decides
			}
			_ = ft.s.resolveApproved(ownerAnswer(), ix.ID, proto.Resolution{Allow: &yes, Always: true}, nil)
			var got proto.Resolution
			select {
			case got = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the call did not return")
			}
			allowed := got.Allow != nil && *got.Allow
			task, _ = taskByID(ft.s, "post")
			if gone && (allowed || task.SendGrant != nil) {
				t.Fatalf("a gone caller: allowed %v, grant %+v", allowed, task.SendGrant)
			}
			if !gone && (!allowed || task.liveSendGrant() == nil) {
				t.Fatalf("a waiting caller: %+v, grant %+v", got, task.SendGrant)
			}
		})
	}
}

// failingTasksStore is the fleet harness's store that runs after on the first saved task list (an owner's pending
// grant written under its prepared card's reservation), and then fails every later task-list write while failing.
type failingTasksStore struct {
	*fleetMem
	mu      sync.Mutex
	after   func()
	fired   bool
	failing bool
	writes  int
	// before runs before the n-th task-list write (from 1), outside the store's lock.
	before func(n int)
}

func (f *failingTasksStore) PutSetting(ctx context.Context, key string, v any) error {
	f.mu.Lock()
	if key == tasksKey {
		f.writes++
	}
	n, before := f.writes, f.before
	f.mu.Unlock()
	if key == tasksKey && before != nil {
		before(n)
	}
	f.mu.Lock()
	failing := f.failing && key == tasksKey
	f.mu.Unlock()
	if failing {
		return errors.New("synthetic task store outage")
	}
	err := f.fleetMem.PutSetting(ctx, key, v)
	f.mu.Lock()
	run := err == nil && key == tasksKey && !f.fired && f.after != nil
	if run {
		f.fired = true
	}
	f.mu.Unlock()
	if run {
		f.after()
	}
	return err
}

func (f *failingTasksStore) setFailing(on bool) {
	f.mu.Lock()
	f.failing = on
	f.mu.Unlock()
}

// storedTasks reads the task list as the store has it.
func storedTasks(t *testing.T, st Store) []Task {
	t.Helper()
	var tasks []Task
	if _, err := st.Setting(context.Background(), tasksKey, &tasks); err != nil {
		t.Fatal(err)
	}
	return tasks
}

// Review 3, blocker 1: on a prepared card the owner's Always is written pending, bound to the card's occurrence, and
// is never in force until that occurrence's claim ends in an applied allow. Here the original caller goes away right
// after the pending write and the store then fails, so the rollback cannot drop it: what is left is still not in force,
// and a manager started again on the same store drops it.
func TestPendingRoutineSendGrantIsNeverInForce(t *testing.T) {
	f := newFakeHub()
	d := newFleetDevs()
	d.add("mac", "Mac")
	st := &failingTasksStore{fleetMem: newFleetMem()}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: d})
	ft := &fleetTest{t: t, s: s, d: d, f: f, st: st.fleetMem}
	preparedTestConversation(ft)
	f.setHello(func(h *Hello) { h.SendGrantRevoke = true })
	setTasks(s, postTask())
	sends := []proto.RoutineSend{{Plugin: "chat-ext", Gate: "ex", Chat: "oc_team", Route: proto.RoutineSendRoute("oc_team")}}
	ix := detachedTestCard("ix_pending")
	ix.ToolUseID, ix.RoutineSends = "toolu_oc_team", sends
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan proto.Resolution, 1)
	go func() { res, _ := s.nodeInteraction(ctx, ix); done <- res }()
	ft.waitPending(1)
	task, _ := taskByID(s, "post")
	kept := true
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	p.ix.AlwaysHonored, p.ix.AlwaysLabel = &kept, "from now on…"
	shownIx := p.ix
	s.fleet.mu.Unlock()
	s.noteSendOffer(ix.ID, sendOffer{task: "post", basis: task.grantBasis(), ix: shownIx, at: time.Now()})
	st.mu.Lock()
	st.after = func() {
		cancel()            // the caller goes away between the write and the claim
		st.setFailing(true) // and the store is down for the rollback
	}
	st.mu.Unlock()

	_ = s.resolveApproved(ownerAnswer(), ix.ID, proto.Resolution{Allow: &yes, Always: true}, nil)
	select {
	case got := <-done:
		if got.Allow != nil && *got.Allow {
			t.Fatalf("the gone caller was allowed: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not return")
	}
	for _, tk := range storedTasks(t, st) {
		if tk.ID == "post" && sendGrantCovers(tk.SendGrant, "mac", sends) {
			t.Fatalf("a grant whose claim ended without an allow is in force in the store: %+v", tk.SendGrant)
		}
	}
	if live, _ := taskByID(s, "post"); sendGrantCovers(live.liveSendGrant(), "mac", sends) {
		t.Fatalf("a grant whose claim ended without an allow is in force: %+v", live.SendGrant)
	}

	// Started again on the same store: the pending entry is dropped, as after a crash between write and claim.
	st.setFailing(false)
	again := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: d})
	if tk, _ := taskByID(again, "post"); tk.SendGrant != nil {
		t.Fatalf("a restarted manager kept a pending grant: %+v", tk.SendGrant)
	}
	for _, tk := range storedTasks(t, st) {
		if tk.ID == "post" && tk.SendGrant != nil {
			t.Fatalf("the pending grant was not dropped from the store: %+v", tk.SendGrant)
		}
	}
}

// Review 3, blocker 1: a pending entry written for one occurrence is dropped by that occurrence, never by key, so a
// grant of the same chat put in force by another answer meanwhile stays. And a pending entry left by a crashed
// occurrence is never in force and goes when a manager loads the schedule again.
func TestPendingRoutineSendGrantIsDroppedByOccurrence(t *testing.T) {
	g := newSendFixture(t, postTask())
	task, _ := taskByID(g.s, "post")
	offer := sendOffer{task: "post", basis: task.grantBasis()}
	first := sendCard("ix_first_occurrence", "server", "s9", "oc_team")
	if err := g.s.grantRoutineSends(context.Background(), offer, first, occurrenceRef(first)); err != nil {
		t.Fatal(err)
	}
	if tk, _ := taskByID(g.s, "post"); sendGrantCovers(tk.liveSendGrant(), "server", first.RoutineSends) {
		t.Fatalf("a pending entry is in force: %+v", tk.SendGrant)
	}
	second := sendCard("ix_second_occurrence", "server", "s9", "oc_team") // another answer's, in force at once
	if err := g.s.grantRoutineSends(context.Background(), offer, second, ""); err != nil {
		t.Fatal(err)
	}
	if err := g.s.settlePendingSendGrant(first, false, "", ""); err != nil {
		t.Fatal(err)
	}
	tk, _ := taskByID(g.s, "post")
	if !sendGrantCovers(tk.liveSendGrant(), "server", second.RoutineSends) || len(tk.SendGrant.Sends) != 1 || tk.SendGrant.Sends[0].Pending != "" {
		t.Fatalf("dropping one occurrence's pending entry touched the grant in force: %+v", tk.SendGrant)
	}
	// A pending entry of a new chat, written for an occurrence that crashed before its claim.
	crashed := sendCard("ix_crashed", "server", "s9", "oc_new")
	if err := g.s.grantRoutineSends(context.Background(), offer, crashed, occurrenceRef(crashed)); err != nil {
		t.Fatal(err)
	}
	if tk, _ := taskByID(g.s, "post"); sendGrantCovers(tk.liveSendGrant(), "server", crashed.RoutineSends) {
		t.Fatalf("a pending entry is in force: %+v", tk.SendGrant)
	}
	again := newServiceOn(t, g.f, g.s.store())
	if tk, _ := taskByID(again, "post"); tk.SendGrant == nil || len(tk.SendGrant.Sends) != 1 || tk.SendGrant.Sends[0].Chat != "oc_team" {
		t.Fatalf("after a restart: %+v", tk.SendGrant)
	}
}

// Review 3: the auto-granted path drops only its own occurrence's offer. Another occurrence under the shown card's id
// that the grant covers is let through without touching the shown card's offer, whose Always still works.
func TestAutoGrantKeepsAnotherOccurrencesOffer(t *testing.T) {
	g := newSendFixture(t, postTask())
	grantOnce(t, g) // oc_team in force
	machine, session := g.sendRound("post", "oc_other")
	card := shown(t, g.s, sendCard("ix_shared", machine, session, "oc_other"))
	g.grantFixture.mu.Lock()
	g.items[len(g.items)-1] = bashUse("toolu_oc_team", sendCommand("oc_team"))
	g.grantFixture.mu.Unlock()
	covered := sendCard("ix_shared", machine, session, "oc_team")
	covered.CreatedAt = card.ix.CreatedAt.Add(time.Second)
	if got := answeredAtOnce(t, g.s, covered); !got.RoutineGranted {
		t.Fatalf("the covered occurrence: %+v", got)
	}
	card.answer(proto.Resolution{Allow: &yes, Always: true})
	if task, _ := taskByID(g.s, "post"); !sendGrantCovers(task.liveSendGrant(), machine, card.ix.RoutineSends) {
		t.Fatalf("the shown card's Always after another occurrence was let through: %+v", task.SendGrant)
	}
}

// preparedSendFixture is a manager on st with a prepared (detached) send card for "post" waiting on its caller, the
// card offered as a routine's round offers it. heard is what the caller hears.
type preparedSendFixture struct {
	s      *Service
	f      *fakeHub
	d      *fleetDevs
	ix     proto.Interaction
	sends  []proto.RoutineSend
	heard  chan proto.Resolution
	cancel context.CancelFunc
}

func newPreparedSendFixture(t *testing.T, st *failingTasksStore) *preparedSendFixture {
	t.Helper()
	f := newFakeHub()
	d := newFleetDevs()
	d.add("mac", "Mac")
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t), Devices: d})
	ft := &fleetTest{t: t, s: s, d: d, f: f, st: st.fleetMem}
	preparedTestConversation(ft)
	f.setHello(func(h *Hello) { h.SendGrantRevoke = true })
	setTasks(s, postTask())
	sends := []proto.RoutineSend{{Plugin: "chat-ext", Gate: "ex", Chat: "oc_team", Route: proto.RoutineSendRoute("oc_team")}}
	ix := detachedTestCard("ix_staged")
	ix.ToolUseID, ix.RoutineSends = "toolu_oc_team", sends
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	heard := make(chan proto.Resolution, 1)
	go func() { res, _ := s.nodeInteraction(ctx, ix); heard <- res }()
	ft.waitPending(1)
	task, _ := taskByID(s, "post")
	kept := true
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	p.ix.AlwaysHonored, p.ix.AlwaysLabel = &kept, "from now on…"
	shownIx := p.ix
	s.fleet.mu.Unlock()
	s.noteSendOffer(ix.ID, sendOffer{task: "post", basis: task.grantBasis(), ix: shownIx, at: time.Now()})
	return &preparedSendFixture{s: s, f: f, d: d, ix: shownIx, sends: sends, heard: heard, cancel: cancel}
}

func (x *preparedSendFixture) wait(t *testing.T) proto.Resolution {
	t.Helper()
	select {
	case got := <-x.heard:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not return")
	}
	return proto.Resolution{}
}

// restarted is a new manager on the same store, as after a restart.
func (x *preparedSendFixture) restarted(t *testing.T, st Store) *Service {
	return New(Options{Hub: x.f, Store: func() Store { return st }, Logf: testLogf(t), Devices: x.d})
}

// Review 4, blocker 1: the owner's Always on a prepared send card with a waiting caller. When the grant is put in
// force it survives a restart; when that write fails, the answer is recorded as what the owner got, an allow once (no
// Always in the receipt), and nothing is in force, before or after a restart.
func TestPreparedRoutineSendAlwaysIsKeptOrHonestlyNotKept(t *testing.T) {
	t.Run("put in force", func(t *testing.T) {
		st := &failingTasksStore{fleetMem: newFleetMem()}
		x := newPreparedSendFixture(t, st)
		if err := x.s.resolveApproved(ownerAnswer(), x.ix.ID, proto.Resolution{Allow: &yes, Always: true}, nil); err != nil {
			t.Fatal(err)
		}
		if got := x.wait(t); got.Allow == nil || !*got.Allow || !got.Always {
			t.Fatalf("the caller heard %+v", got)
		}
		if tk, _ := taskByID(x.restarted(t, st), "post"); !sendGrantCovers(tk.liveSendGrant(), "mac", x.sends) {
			t.Fatalf("after a restart the owner's Always is not in force: %+v", tk.SendGrant)
		}
	})
	t.Run("the write fails", func(t *testing.T) {
		st := &failingTasksStore{fleetMem: newFleetMem()}
		x := newPreparedSendFixture(t, st)
		st.mu.Lock()
		st.after = func() { st.setFailing(true) } // staged fine; putting it in force fails, twice
		st.mu.Unlock()
		if err := x.s.resolveApproved(ownerAnswer(), x.ix.ID, proto.Resolution{Allow: &yes, Always: true}, nil); err != nil {
			t.Fatal(err)
		}
		got := x.wait(t)
		if got.Allow == nil || !*got.Allow || got.Always {
			t.Fatalf("a standing permission that was not saved: the caller heard %+v, want an allow once", got)
		}
		waitFor(t, "the recorded answer", func() bool { status, _, ended := x.s.outcome(x.ix.ID); return ended && status == "resolved" })
		if _, res, _ := x.s.outcome(x.ix.ID); res.Always {
			t.Fatalf("the recorded answer says Always for a permission that was not saved: %+v", res)
		}
		if live, _ := taskByID(x.s, "post"); sendGrantCovers(live.liveSendGrant(), "mac", x.sends) {
			t.Fatalf("in force without being saved: %+v", live.SendGrant)
		}
		st.setFailing(false)
		if tk, _ := taskByID(x.restarted(t, st), "post"); tk.SendGrant != nil {
			t.Fatalf("after a restart: %+v", tk.SendGrant)
		}
	})
}

// Review 4, blocker 1: two Always answers to one occurrence both stage it; the one that loses the card (it finds the
// card claimed) leaves the staged entry alone, so the winner puts it in force.
func TestLosingContenderLeavesTheStagedGrant(t *testing.T) {
	wait := routineReceiptWait
	routineReceiptWait = 50 * time.Millisecond // the "winner" here never finishes: the loser stops waiting soon
	t.Cleanup(func() { routineReceiptWait = wait })
	st := &failingTasksStore{fleetMem: newFleetMem()}
	x := newPreparedSendFixture(t, st)
	task, _ := taskByID(x.s, "post")
	offer := sendOffer{task: "post", basis: task.grantBasis(), ix: x.ix}
	winner := &routineGrant{offer: offer, ix: x.ix, pending: true}
	loser := &routineGrant{offer: offer, ix: x.ix, pending: true}
	for _, g := range []*routineGrant{winner, loser} {
		if err := x.s.persistRoutineGrant(context.Background(), g); err != nil {
			t.Fatal(err)
		}
	}
	x.s.fleet.mu.Lock()
	p := x.s.fleet.interactions[x.ix.ID]
	p.claimed = true // the winner claimed the card and is about to put the grant in force
	x.s.fleet.mu.Unlock()
	if err := x.s.resolvePreparedGrantAt(ownerAnswer(), p, proto.Resolution{Allow: &yes, Always: true}, true, nil, nil, loser); err == nil {
		t.Fatal("the losing contender's answer was taken")
	}
	if err := x.s.settleRoutineOccurrence(x.ix, true, "post", task.grantBasis()); err != nil {
		t.Fatalf("the winner found nothing to put in force: %v", err)
	}
	if tk, _ := taskByID(x.s, "post"); !sendGrantCovers(tk.liveSendGrant(), "mac", x.sends) {
		t.Fatalf("the winner's grant is not in force: %+v", tk.SendGrant)
	}
	x.s.fleet.mu.Lock()
	p.claimed = false
	x.s.fleet.mu.Unlock()
}

// Review 4 and 5: the caller of a resumable prepared send card goes away while the owner's Always is being staged.
// The waiter waits for the reservation, which is held until the claim is published, and hears the claim's outcome
// (the caller was gone: nothing allowed), never a bare dismissal of an orphaned card; nothing is in force. Repeated,
// and run with -race: the handoff once lost about one run in a hundred.
func TestStagingOutlastsACallerThatLeaves(t *testing.T) {
	for i := range 20 {
		st := &failingTasksStore{fleetMem: newFleetMem()}
		x := newPreparedSendFixture(t, st)
		st.mu.Lock()
		st.after = func() {
			x.cancel()
			time.Sleep(10 * time.Millisecond) // the waiter sees its caller gone while the reservation is held
		}
		st.mu.Unlock()
		_ = x.s.resolveApproved(ownerAnswer(), x.ix.ID, proto.Resolution{Allow: &yes, Always: true}, nil)
		got := x.wait(t)
		if got.Allow != nil && *got.Allow || got.Reason != "caller_gone" {
			t.Fatalf("run %d: the waiter heard %+v, want the claim's caller_gone outcome", i, got)
		}
		if slices.ContainsFunc(x.s.pendingInteractions(), func(p proto.Interaction) bool { return p.ID == x.ix.ID }) {
			t.Fatalf("run %d: the card was left pending as an orphan", i)
		}
		if tk, _ := taskByID(x.s, "post"); sendGrantCovers(tk.liveSendGrant(), "mac", x.sends) {
			t.Fatalf("run %d: in force for a caller that left: %+v", i, tk.SendGrant)
		}
	}
}

// Review 5: between the staging write and the claim, a waiter whose caller left keeps waiting (the reservation is
// held until the claim is published), so it hears the claim's outcome; a gap there is widened on purpose.
func TestReservationHeldUntilTheClaim(t *testing.T) {
	stagedGrantHook = func() { time.Sleep(30 * time.Millisecond) }
	t.Cleanup(func() { stagedGrantHook = nil })
	for i := range 5 {
		st := &failingTasksStore{fleetMem: newFleetMem()}
		x := newPreparedSendFixture(t, st)
		st.mu.Lock()
		st.after = func() { x.cancel(); time.Sleep(5 * time.Millisecond) }
		st.mu.Unlock()
		_ = x.s.resolveApproved(ownerAnswer(), x.ix.ID, proto.Resolution{Allow: &yes, Always: true}, nil)
		if got := x.wait(t); got.Reason != "caller_gone" {
			t.Fatalf("run %d: the waiter heard %+v before the claim was published", i, got)
		}
	}
}

// postResolve answers the card through the manager's resolve route as the owner's full-access device and returns the
// response's status and body.
func postResolve(t *testing.T, s *Service, ix proto.Interaction, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(body))
	req = req.WithContext(devicewire.WithOwnerAnswer(req.Context()))
	w := httptest.NewRecorder()
	s.fleetHandler(http.NotFoundHandler()).ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// Review 5, blocker: the device that answered Always on a routine's send card is told what took effect. A saved
// standing permission comes back with the Always; one that could not be saved comes back as an allow once with
// standing_permission "not_saved", and so does a replay of the same answer.
func TestRoutineSendReceiptToTheAnsweringDevice(t *testing.T) {
	resolution := func(t *testing.T, out map[string]any) map[string]any {
		t.Helper()
		r, ok := out["resolution"].(map[string]any)
		if !ok {
			t.Fatalf("no effective resolution in %v", out)
		}
		return r
	}
	t.Run("saved", func(t *testing.T) {
		st := &failingTasksStore{fleetMem: newFleetMem()}
		x := newPreparedSendFixture(t, st)
		code, out := postResolve(t, x.s, x.ix, `{"allow":true,"always":true}`)
		if r := resolution(t, out); code != http.StatusOK || r["always"] != true || r["standing_permission"] != "saved" {
			t.Fatalf("%d %v", code, out)
		}
		x.wait(t)
	})
	t.Run("not saved", func(t *testing.T) {
		st := &failingTasksStore{fleetMem: newFleetMem()}
		x := newPreparedSendFixture(t, st)
		st.mu.Lock()
		st.after = func() { st.setFailing(true) }
		st.mu.Unlock()
		code, out := postResolve(t, x.s, x.ix, `{"allow":true,"always":true}`)
		r := resolution(t, out)
		if code != http.StatusOK || r["allow"] != true || r["always"] == true || r["standing_permission"] != "not_saved" {
			t.Fatalf("%d %v", code, out)
		}
		x.wait(t)
		// The same answer again (a retry through a gap): the same receipt, from what took effect, nothing sent again.
		waitFor(t, "the recorded answer", func() bool { status, _, ended := x.s.outcome(x.ix.ID); return ended && status == "resolved" })
		code, out = postResolve(t, x.s, x.ix, `{"allow":true,"always":true}`)
		if r := resolution(t, out); code != http.StatusOK || out["already"] != true || r["always"] == true || r["standing_permission"] != "not_saved" {
			t.Fatalf("replay: %d %v", code, out)
		}
	})
	t.Run("a body cannot claim it", func(t *testing.T) {
		st := &failingTasksStore{fleetMem: newFleetMem()}
		x := newPreparedSendFixture(t, st)
		code, out := postResolve(t, x.s, x.ix, `{"allow":true,"standing_permission":"saved"}`)
		if code != http.StatusOK || out["resolution"] != nil {
			t.Fatalf("an allow once claimed a standing permission: %d %v", code, out)
		}
		x.wait(t)
	})
}

// Review 5: putting a routine's grant in force counts only that routine's own grant: another routine's grant of the
// same chat never makes this one's receipt say its standing permission was saved.
func TestSettlementCountsOnlyTheRoutinesOwnGrant(t *testing.T) {
	g := newSendFixture(t, postTask(), func() Task { t := postTask(); t.ID, t.Prompt = "post2", "Another reminder"; return t }())
	other, _ := taskByID(g.s, "post2")
	ix := sendCard("ix_scope", "server", "s9", "oc_team")
	if err := g.s.grantRoutineSends(context.Background(), sendOffer{task: "post2", basis: other.grantBasis()}, ix, ""); err != nil {
		t.Fatal(err)
	}
	post, _ := taskByID(g.s, "post")
	if err := g.s.settleRoutineOccurrence(ix, true, "post", post.grantBasis()); err == nil {
		t.Fatal("another routine's grant of the same chat counted as this routine's saved permission")
	}
	if err := g.s.settleRoutineOccurrence(ix, true, "post2", other.grantBasis()); err != nil {
		t.Fatalf("the routine's own grant in force: %v", err)
	}
}

// Review 6, blocker: a second owner device answers Always while the first answer, which won the card, is still putting
// the standing permission in force. Its "already answered" receipt is the winner's final one (standing_permission
// included), never the winner's request: both devices say the same, saved or not saved.
func TestOverlappingDeviceGetsTheFinalReceipt(t *testing.T) {
	for _, saved := range []bool{true, false} {
		name := "saved"
		if !saved {
			name = "not saved"
		}
		t.Run(name, func(t *testing.T) {
			st := &failingTasksStore{fleetMem: newFleetMem()}
			x := newPreparedSendFixture(t, st)
			var second struct {
				code int
				out  map[string]any
			}
			done := make(chan struct{})
			st.mu.Lock()
			if !saved {
				st.after = func() { st.setFailing(true) } // staged fine; putting it in force fails, twice
			}
			st.before = func(n int) {
				if n != 2 { // the first write of putting it in force: the winner has claimed the card
					return
				}
				go func() {
					second.code, second.out = postResolve(t, x.s, x.ix, `{"allow":true,"always":true}`)
					close(done)
				}()
				time.Sleep(100 * time.Millisecond) // the second device's answer arrives while the winner settles
			}
			st.mu.Unlock()
			code, first := postResolve(t, x.s, x.ix, `{"allow":true,"always":true}`)
			<-done
			x.wait(t)
			want := "saved"
			if !saved {
				want = "not_saved"
			}
			r1, _ := first["resolution"].(map[string]any)
			r2, _ := second.out["resolution"].(map[string]any)
			if code != http.StatusOK || r1["standing_permission"] != want {
				t.Fatalf("the winning device: %d %v", code, first)
			}
			if second.code != http.StatusOK || second.out["already"] != true || r2["standing_permission"] != want ||
				(r2["always"] == true) != saved {
				t.Fatalf("the second device got %d %v while the winner's receipt is %v", second.code, second.out, first)
			}
		})
	}
}
