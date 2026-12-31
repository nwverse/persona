package taskapp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestOwnerOnlyAsks(t *testing.T) {
	no := false
	card := func(todo, id, input string, class proto.DecisionClass, reversible *bool) proto.Interaction {
		return proto.Interaction{ID: id, TodoID: wireids.TodoID(todo), ToolName: "ask_user", ToolInput: json.RawMessage(input), DecisionClass: class, Reversible: reversible}
	}
	review := func(why string, reversible *bool) []assistantwire.PendingOwnerAsk {
		return []assistantwire.PendingOwnerAsk{{Class: AskClass(why, reversible)}}
	}
	for _, tc := range []struct {
		name    string
		asks    []assistantwire.PendingOwnerAsk
		step    string
		pending []proto.Interaction
		want    string
	}{
		{name: "irreversible", asks: review("irreversible", nil), want: "irreversible"},
		{name: "visible to others", asks: review("visible_to_others", nil), want: "outward"},
		{name: "priority", asks: review("priority", nil)},
		{name: "acceptance", asks: review("acceptance", nil)},
		{name: "only the owner knows", asks: review("only_owner_knows", nil)},
		{name: "priority said not to be reversible", asks: review("priority", &no), want: "irreversible"},
		{name: "no class", asks: review("", nil)},
		{name: "no class on a money step", asks: review("", nil), step: "money", want: "money"},
		{name: "no class on an outward step", asks: review("", nil), step: "outward", want: "outward"},
		{name: "no class on an irreversible step", asks: review("", nil), step: "irreversible", want: "irreversible"},
		{name: "a named low class outranks the step", asks: review("priority", nil), step: "money"},
		{name: "the step covers each ask that names no class", asks: append(review("priority", nil), assistantwire.PendingOwnerAsk{}), step: "money", want: "money"},
		{name: "spending card", asks: review("priority", nil), pending: []proto.Interaction{card("t1", "a", `{"owner_action":"spending"}`, proto.DecisionMoney, nil)}, want: "money"},
		{name: "sign-in card", pending: []proto.Interaction{card("t1", "a", `{"owner_action":"login"}`, proto.DecisionInPerson, nil)}, want: "in_person"},
		{name: "priority card that cannot be undone", pending: []proto.Interaction{card("t1", "a", `{"why_owner":"priority"}`, proto.DecisionDirection, &no)}, want: "irreversible"},
		{name: "priority card", pending: []proto.Interaction{card("t1", "a", `{"why_owner":"priority"}`, proto.DecisionDirection, nil)}, step: "money"},
		{name: "spending card of another task", pending: []proto.Interaction{card("t2", "a", `{"owner_action":"spending"}`, proto.DecisionMoney, nil)}},
		{name: "two cards", pending: []proto.Interaction{card("t1", "a", `{"owner_action":"spending"}`, proto.DecisionMoney, nil),
			card("t1", "b", `{"why_owner":"visible_to_others"}`, proto.DecisionOutward, nil)}, want: "money outward"},
		{name: "a wait without its card's class", asks: []assistantwire.PendingOwnerAsk{{Card: "a"}}, pending: []proto.Interaction{card("t1", "a", `{"owner_action":"spending"}`, proto.DecisionMoney, nil)}, want: "money"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, a := range OwnerOnlyAsks(append(tc.asks, PendingCardAsks("t1", tc.pending)...), tc.step) {
				got = append(got, string(a.Class))
			}
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("owner-only asks = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHoldAsks(t *testing.T) {
	type ask = assistantwire.PendingOwnerAsk
	buy, send := ask{Class: proto.DecisionMoney, Questions: []string{"Buy it?", "It is cheap"}}, ask{Class: proto.DecisionMoney, Questions: []string{"Buy the other one?"}}
	card, low := ask{Class: proto.DecisionMoney, Card: "ix_1", Questions: []string{"Buy it?"}}, ask{Class: proto.DecisionDirection, Questions: []string{"Buy it?"}}
	for _, tc := range []struct {
		name      string
		asks      []ask
		next      proto.DecisionClass
		words     string
		unclassed bool
		want      int
	}{
		{name: "the same question with a low class", asks: []ask{buy}, next: proto.DecisionDirection, words: "Buy it?", want: 1},
		{name: "what was held before is held on", asks: []ask{low, buy, send}, next: proto.DecisionDirection, words: "Which first?", want: 2},
		{name: "another question of the same class", asks: []ask{buy}, next: proto.DecisionMoney, words: "Buy the other one?", want: 1},
		{name: "only the question put again is replaced", asks: []ask{buy, send}, next: proto.DecisionMoney, words: "Buy the other one?", want: 1},
		{name: "the same question of another owner-only class", asks: []ask{buy}, next: proto.DecisionIrreversible, words: " buy  it? "},
		{name: "a shared reason is not the question", asks: []ask{buy}, next: proto.DecisionMoney, words: "It is cheap", want: 1},
		{name: "a card listed twice", asks: []ask{card, card}, next: proto.DecisionMoney, words: "Which first?", want: 1},
		{name: "a low ask", asks: []ask{low}, next: proto.DecisionOwnerKnows},
		{name: "an ask without a class off a plan", asks: []ask{{}}, next: proto.DecisionDirection},
		{name: "an ask without a class on a plan", asks: []ask{{}}, next: proto.DecisionDirection, unclassed: true, want: 1},
		{name: "an owner-only ask covers one without a class", asks: []ask{{}}, next: proto.DecisionMoney, unclassed: true},
		{name: "a judge's next wait covers its last one", asks: []ask{{}}, unclassed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HoldAsks(tc.asks, tc.next, []string{"", tc.words}, tc.unclassed); len(got) != tc.want {
				t.Fatalf("held %+v, want %d", got, tc.want)
			}
		})
	}
}

func TestWithdrawalDecision(t *testing.T) {
	created := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	raised := created.Add(time.Hour)
	asked := raised.Add(time.Second + 123)
	reopened := asked.Add(3 * time.Hour)
	round := func(at time.Time) string { return "todo:decision@" + at.Format(time.RFC3339Nano) }
	const question = "Delete the  old table?"
	onCard := assistantwire.PendingOwnerAsk{Class: proto.DecisionMoney, At: asked, Card: "ix_1", Questions: []string{question}}
	inRound := assistantwire.PendingOwnerAsk{Class: proto.DecisionMoney, At: raised, Round: asked, Questions: []string{"", question}}
	wordsOnly := assistantwire.PendingOwnerAsk{Class: proto.DecisionMoney, At: raised, Questions: []string{question}}
	granted := onCard
	granted.Round = raised
	base := db.TodoDecisionRow{ID: "dec", TodoID: "t1", Question: "Delete the old table?", Choice: "Keep it", Source: db.DecisionCard,
		SourceMachine: "box", SourceSession: "worker", SourceMessage: "ix_1", CreatedAt: asked.Add(time.Minute)}
	with := func(change func(*db.TodoDecisionRow)) db.TodoDecisionRow { d := base; change(&d); return d }
	bound := func(at time.Time) db.TodoDecisionRow {
		return with(func(d *db.TodoDecisionRow) {
			d.Source, d.SourceMachine, d.SourceSession, d.SourceMessage, d.AskID = db.DecisionManual, "", "", "", round(at)
		})
	}
	other := with(func(d *db.TodoDecisionRow) { d.ID, d.SourceMessage = "dec2", "ix_2" })
	second := assistantwire.PendingOwnerAsk{Class: proto.DecisionOutward, At: asked, Card: "ix_2", Questions: []string{"Send the mail?"}}
	const missing, unnamed, another = "needs owner_withdraw_decision_id", "does not name a current owner answer", "has not answered another"
	for _, tc := range []struct {
		name     string
		asks     []assistantwire.PendingOwnerAsk
		rows     []db.TodoDecisionRow
		id       string
		reopened *time.Time
		refusal  string
	}{
		{name: "nothing owner-only"},
		{name: "press on the card", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.Question = "other words" })}, id: "dec"},
		{name: "same question on another card", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.SourceMessage = "ix_2" })}, id: "dec", refusal: unnamed},
		{name: "same question in a round, asked on a card", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{bound(asked)}, id: "dec", refusal: unnamed},
		{name: "grant recorded under the card's time", asks: []assistantwire.PendingOwnerAsk{granted}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.SourceMessage = round(raised) })}, id: "dec"},
		{name: "grant of another question at the card's time", asks: []assistantwire.PendingOwnerAsk{granted}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.Question, d.SourceMessage = "Which color?", round(raised) })}, id: "dec", refusal: unnamed},

		{name: "answer bound to the round", asks: []assistantwire.PendingOwnerAsk{inRound}, rows: []db.TodoDecisionRow{bound(asked)}, id: "dec"},
		{name: "round stored with an offset", asks: []assistantwire.PendingOwnerAsk{inRound}, rows: []db.TodoDecisionRow{bound(asked.In(time.FixedZone("", 8*3600)))}, id: "dec"},
		{name: "round stored to the microsecond", asks: []assistantwire.PendingOwnerAsk{inRound}, rows: []db.TodoDecisionRow{bound(asked.Truncate(time.Microsecond))}, id: "dec"},
		{name: "same question in an earlier round", asks: []assistantwire.PendingOwnerAsk{inRound}, rows: []db.TodoDecisionRow{bound(raised)}, id: "dec", refusal: unnamed},
		{name: "same question on a card, asked in a round", asks: []assistantwire.PendingOwnerAsk{inRound}, rows: []db.TodoDecisionRow{base}, id: "dec", refusal: unnamed},
		{name: "after the review and before its round was asked", asks: []assistantwire.PendingOwnerAsk{inRound}, rows: []db.TodoDecisionRow{func() db.TodoDecisionRow {
			d := bound(asked)
			d.CreatedAt = asked.Add(-time.Millisecond)
			return d
		}()}, id: "dec", refusal: unnamed},

		{name: "same words when the ask has no identity", asks: []assistantwire.PendingOwnerAsk{wordsOnly}, rows: []db.TodoDecisionRow{base}, id: "dec"},
		{name: "other words when the ask has no identity", asks: []assistantwire.PendingOwnerAsk{wordsOnly}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.Question = "Which color?" })}, id: "dec", refusal: unnamed},

		{name: "no id", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{base}, refusal: missing},
		{name: "unknown id", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{base}, id: "dec_forged", refusal: unnamed},
		{name: "another task", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.TodoID = "t2" })}, id: "dec", refusal: unnamed},
		{name: "agent note", asks: []assistantwire.PendingOwnerAsk{inRound}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.Source, d.AskID = db.DecisionAgent, round(asked) })}, id: "dec", refusal: unnamed},
		{name: "manual row without a round", asks: []assistantwire.PendingOwnerAsk{wordsOnly}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.Source = db.DecisionManual })}, id: "dec", refusal: unnamed},
		{name: "card without a session", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.SourceSession = "" })}, id: "dec", refusal: unnamed},
		{name: "before the ask", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.CreatedAt = asked.Add(-time.Minute) })}, id: "dec", refusal: unnamed},
		{name: "before a reopen", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{base}, id: "dec", reopened: &reopened, refusal: unnamed},
		{name: "superseded", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{with(func(d *db.TodoDecisionRow) { d.SupersededBy = "dec2" })}, id: "dec", refusal: unnamed},
		{name: "a later answer on the same card", asks: []assistantwire.PendingOwnerAsk{onCard}, rows: []db.TodoDecisionRow{base, with(func(d *db.TodoDecisionRow) { d.ID, d.CreatedAt = "dec3", d.CreatedAt.Add(time.Minute) })}, id: "dec", refusal: unnamed},

		{name: "two cards, one answered", asks: []assistantwire.PendingOwnerAsk{onCard, second}, rows: []db.TodoDecisionRow{base}, id: "dec", refusal: another},
		{name: "two cards, both answered", asks: []assistantwire.PendingOwnerAsk{onCard, second}, rows: []db.TodoDecisionRow{base, other}, id: "dec"},
		{name: "two cards, both answered, neither named", asks: []assistantwire.PendingOwnerAsk{onCard, second}, rows: []db.TodoDecisionRow{base, other}, id: "dec_forged", refusal: unnamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := WithdrawalDecisionError(tc.rows, "t1", tc.id, created, tc.reopened, tc.asks)
			if tc.refusal == "" && err != nil || tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)) {
				t.Fatalf("err = %v, want %q", err, tc.refusal)
			}
		})
	}
	if err := WithdrawalDecisionError([]db.TodoDecisionRow{base}, "t1", "dec", created, nil, []assistantwire.PendingOwnerAsk{onCard, second}); !strings.Contains(err.Error(), "(outward)") || !strings.Contains(err.Error(), "Send the mail?") {
		t.Fatalf("the refusal must name the ask that is still open: %v", err)
	}
}
