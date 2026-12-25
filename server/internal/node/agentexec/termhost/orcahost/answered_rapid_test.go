package orcahost

// Property tests for the questions of a bot's items the owner answers in Persona (#41425), driven through the bridge's
// own delivery (bots_answer.go), its cards (bots.go) and the roster's own reads (roster.go):
//   - the bot's row asks exactly for the questions that still wait on the owner: those Orca lists and nobody put off,
//     less the ones answered here whose answer reached the bot. One handed back, one Orca turned down, one it is not
//     known of, and another question on the same item wait as before;
//   - nothing is remembered of a question Orca no longer asks;
//   - the options a bot recommends, and no others, carry the mark the clients show as "Recommended", nothing says that
//     the assistant recommends one, and what Orca gets are its own labels.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// answerLocal is the node's side of a bridge that has a roster, and counts how often the manager is told to read it.
type answerLocal struct {
	startLocal
	roster *BotRoster
	told   *int
}

func (l answerLocal) Roster() *BotRoster { return l.roster }
func (l answerLocal) BotsChanged()       { *l.told++ }

// rowStatus is the status the bot's row has with this roster.
func rowStatus(t *rapid.T, bot proto.OrcaBot) proto.BotStatus {
	registry := agents.NewBotRegistry(nil, nil)
	registry.UseLookup(func(string, string) (agents.BotRow, bool) {
		return agents.RowOfBot("studio", "Studio", bot, true), true
	})
	src, err := registry.Source(agents.DiscoveredBot("studio", string(bot.BotID), bot.Name))
	if err != nil {
		t.Fatal(err)
	}
	list, err := src.Sessions(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("rows %+v %v", list, err)
	}
	return list[0].Bot.Status
}

func TestRapidBotRowAsksWhatStillWaits(t *testing.T) {
	m := newModelOrca(t)
	c := &orcart.Client{MetaPath: m.MetaPath}
	const home = "home-1"
	var outcome string   // what becomes of a message into the chat
	var takesOwners bool // this Orca takes an owner's comment from the local socket, and records it itself
	bot := &modelBot{}
	m.Handle("agentSession.send", func(orcarttest.Params) any {
		if outcome == "" {
			return orcarttest.Params{"ok": true, "replayed": false, "value": orcarttest.Params{}}
		}
		return orcarttest.Params{"ok": false, "refusal": orcarttest.Params{"code": outcome, "message": outcome}}
	})
	m.Handle("bots.items.owner.comment", func(p orcarttest.Params) any {
		if !takesOwners {
			return orcarttest.Refuse("invalid_argument", orcaOwnerOnlyItemMessage)
		}
		i := slices.IndexFunc(bot.items, func(it modelItem) bool { return it.uid == p["item"] })
		bot.items[i].status, bot.items[i].question = "working", ""
		return orcarttest.Params{"eventId": "answer"}
	})
	rapid.Check(t, func(t *rapid.T) {
		now, told := 100, 0
		bot = &modelBot{id: "b1", agent: "claude", home: &modelChat{id: home, agent: "claude", state: "done", listed: true, since: 50, moved: 50}}
		m.bots = []*modelBot{bot}
		takesOwners = rapid.Bool().Draw(t, "takes the owner's comment")
		roster := new(BotRoster)
		b := NewBridge(c, nil, answerLocal{roster: roster, told: &told}, func(string, ...any) {})
		b.bots.asks = map[string]*orcaItemAsk{}
		reached := map[string]bool{} // the questions whose answer the bot got
		still := func(it modelItem) bool { return it.waits() && !reached[it.uid+"/"+it.event()] }
		// asked is the bridge's entry of a question, with the item as Orca has it.
		asked := func(it modelItem) (key string, a *orcaItemAsk, item proto.OrcaBotItem) {
			items, err := c.BotItems(t.Context(), "b1", proto.OrcaItemNeedsYou)
			if err != nil {
				t.Fatal(err)
			}
			item = items.Items[slices.IndexFunc(items.Items, func(x proto.OrcaBotItem) bool { return string(x.ItemID) == it.uid })]
			key = orcaItemKey(item)
			if b.bots.asks[key] == nil {
				b.bots.asks[key] = &orcaItemAsk{bot: "b1"}
			}
			return key, b.bots.asks[key], item
		}
		for range rapid.IntRange(1, 25).Draw(t, "steps") {
			now++
			bot.home.moved = now
			waiting := []int{}
			for i, it := range bot.items {
				if still(it) && it.question != "" {
					waiting = append(waiting, i)
				}
			}
			steps := []string{"the bot asks", "the bot asks", "the bot goes on with an item", "the owner puts it off or takes it up"}
			if len(waiting) > 0 {
				steps = append(steps, "answer", "answer", "answer", "hand back")
			}
			step := rapid.SampledFrom(steps).Draw(t, "step")
			before := told
			switch step {
			case "the bot asks": // on a new item, or again on one it has
				if len(bot.items) == 0 || len(bot.items) < 3 && rapid.Bool().Draw(t, "a new item") {
					bot.items = append(bot.items, modelItem{uid: fmt.Sprintf("i%d", now)})
				}
				i := rapid.IntRange(0, len(bot.items)-1).Draw(t, "item")
				it := bot.items[i]
				it.status, it.asked, it.later, it.question = "needs_you", now, false, fmt.Sprintf("Question %d?", now)
				bot.items = slices.Insert(slices.Delete(bot.items, i, i+1), 0, it)
			case "the bot goes on with an item": // it recorded an answer, or needs none any more
				if len(bot.items) > 0 {
					i := rapid.IntRange(0, len(bot.items)-1).Draw(t, "item")
					bot.items[i].status, bot.items[i].question = rapid.SampledFrom([]string{"working", "done", "canceled"}).Draw(t, "status"), ""
				}
			case "the owner puts it off or takes it up":
				if i := slices.IndexFunc(bot.items, func(it modelItem) bool { return it.status == "needs_you" }); i >= 0 {
					bot.items[i].later = !bot.items[i].later
				}
			case "hand back":
				key, a, _ := asked(bot.items[waiting[0]])
				b.settleItem(key, a, "") // as when nobody answered the card in time
			case "answer":
				it := bot.items[rapid.SampledFrom(waiting).Draw(t, "question")]
				key, a, item := asked(it)
				outcome = rapid.SampledFrom([]string{"", "", "agent_session_conflict", "agent_session_operation_unknown"}).Draw(t, "Orca says")
				if a.unsure != nil { // the last answer went out and nobody knows: it is sent once more
					b.sendItemMessage(t.Context(), key, a, *a.unsure)
				} else {
					b.answerItem(t.Context(), key, a, item, orcaItemCardID(key, a.attempt), "Yes")
				}
				if takesOwners || outcome == "" { // it arrived: Orca records a comment itself, or the chat took the message
					reached[key] = true
					if told == before {
						t.Fatal("the manager was not told that the row asks less")
					}
				}
			}

			m.older = rapid.IntRange(0, 3).Draw(t, "an older Orca") == 0
			got, err := roster.Read(t.Context(), c, nil)
			if err != nil || len(got.Bots) != 1 {
				t.Fatalf("%s: roster %+v %v", step, got, err)
			}
			want, ask := 0, ""
			for _, it := range slices.Backward(bot.items) {
				if still(it) {
					want++
					if it.question != "" {
						ask = it.question
					}
				}
			}
			status := rowStatus(t, got.Bots[0])
			if b := got.Bots[0]; b.NeedsYou != want || b.Ask != ask || b.Open != bot.count(modelItem.open) || (status == proto.BotNeedsYou) != (want > 0) {
				t.Fatalf("%s: %s, %d wait, asks %q; of the items %+v %d still wait and %q is the newest question (answered: %v)",
					step, status, b.NeedsYou, b.Ask, bot.items, want, ask, reached)
			}
			for key := range roster.answered["b1"] {
				if !slices.ContainsFunc(bot.items, func(it modelItem) bool { return it.status == "needs_you" && key == it.uid+"/"+it.event() }) {
					t.Fatalf("%s: still remembers %s, which Orca no longer asks", step, key)
				}
			}
		}
	})
}

func TestRapidOrcaItemOptions(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		labels := rapid.Permutation([]string{"Front end", "end", "Not now", "Yes, today", "Keep it (Recommended)", "前端"}).Draw(t, "labels")
		it := proto.OrcaBotItem{ItemID: "i1", Title: "An item", Question: &proto.OrcaItemQuestion{EventID: "e1", Text: "Which first?"}}
		for i := range rapid.IntRange(1, 3).Draw(t, "decisions") {
			d := proto.OrcaItemDecision{Question: fmt.Sprintf("Question %d?", i+1), Multi: rapid.Bool().Draw(t, "several")}
			for _, label := range labels[:rapid.IntRange(1, len(labels)).Draw(t, "replies")] {
				d.Replies = append(d.Replies, proto.OrcaItemReply{Label: label, Recommended: rapid.Bool().Draw(t, "recommended")})
			}
			it.Question.Decisions = append(it.Question.Decisions, d)
		}
		ix := orcaItemInteraction("persona-1", it)
		res, want := proto.Resolution{Answers: map[string]string{}}, []string{}
		for i, d := range it.Question.Decisions {
			q := ix.Questions[i]
			if q.Recommend != "" || len(q.Options) != len(d.Replies) {
				t.Fatalf("question %+v for %+v", q, d)
			}
			var shown, own []string
			for j, r := range d.Replies {
				// What a client shows of an option, and whether it tags it "Recommended" (web optionDisplay, iOS QuestionOption.display).
				words, tagged := strings.CutSuffix(q.Options[j].Label, " (Recommended)")
				if tagged != (r.Recommended || strings.HasSuffix(r.Label, "(Recommended)")) || !strings.HasPrefix(r.Label, words) {
					t.Fatalf("option %q for the reply %+v", q.Options[j].Label, r)
				}
				if (d.Multi || len(own) == 0) && rapid.Bool().Draw(t, "picked") {
					shown, own = append(shown, q.Options[j].Label), append(own, r.Label)
				}
			}
			if len(own) > 0 { // a client sends the labels it was given, several joined by ", "
				res.Answers[q.Question] = strings.Join(shown, ", ")
				line := strings.Join(own, ", ")
				if len(it.Question.Decisions) > 1 {
					line = d.Question + " → " + line
				}
				want = append(want, line)
			}
		}
		if got := orcaItemAnswer(ix, it, res); got != strings.Join(want, "\n") {
			t.Fatalf("Orca gets %q, want %q", got, strings.Join(want, "\n"))
		}
	})
}

// The whole way, on a running bridge: the card is answered as a client answers it, the bot gets its own label, and its
// row stops asking although Orca still lists the question, until the bot asks something else.
func TestAnsweredOrcaItemLeavesTheRow(t *testing.T) {
	h := newItemHub(t)
	roster := h.local.Roster()
	h.answer = func(n int, ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: ix.Questions[0].Options[0].Label}}
	}
	needs := func() int {
		got, err := roster.Read(context.Background(), &orcart.Client{MetaPath: h.bots.Fake.MetaPath}, nil)
		if err != nil || len(got.Bots) != 1 {
			t.Fatalf("roster %+v %v", got, err)
		}
		return got.Bots[0].NeedsYou
	}
	if n := needs(); n != 1 {
		t.Fatalf("%d wait before the answer, want 1", n)
	}
	h.run()
	h.delivered(1)
	if got := h.bots.Took()[0].Text; !strings.HasSuffix(got, " → Front end") {
		t.Fatalf("the bot got %q, want its own label", got)
	}
	if n := needs(); n != 0 {
		t.Fatalf("%d wait after the answer reached the bot, want none", n)
	}
	h.answer = func(int, proto.Interaction) proto.Resolution { return proto.Resolution{Dismiss: true} } // handed back
	h.bots.Set(func(o *orcaisotest.Bots) { o.Question = "e5" })
	h.eventually("the new question's card", func() bool { return len(h.asked()) == 2 })
	h.settled()
	if n := needs(); n != 1 {
		t.Fatalf("%d wait after the bot asked something else and the card was handed back, want 1", n)
	}
}
