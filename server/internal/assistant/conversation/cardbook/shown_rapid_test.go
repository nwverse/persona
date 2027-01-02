package cardbook

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// shownCard is a card of task todo_1 held by lead until every reminder ran out, and then shown to the user in silence.
func shownCard(t rapid.TB, b *Book, ix proto.Interaction) (shown proto.Interaction, save cardburst.EscalatedSnapshot, at time.Time) {
	t.Helper()
	put(b, ix)
	at = time.Now()
	if b.RouteAsk(ix, "todo_1", NewLadder("mac", []string{"mac"}, []string{"lead"}), at) != RouteAttached {
		t.Fatal("the card was not routed")
	}
	holds := NewHolds(time.Minute, time.Hour, 3)
	for range 4 {
		at = at.Add(2 * time.Minute)
		if due := tickAll(b, at, holds); len(due.Exhausted) > 0 {
			out := b.ShowExhausted(due.Exhausted, assistantwire.LevelP1, at)
			if len(out.Cards) != 1 {
				t.Fatalf("shown: %+v", out.Cards)
			}
			return out.Cards[0], out.Save, at
		}
	}
	t.Fatal("the reminders never ran out")
	return shown, save, at
}

// tickAll is one askTick of the book: what KeepParked keeps comes back in the same Overdue.
func tickAll(b *Book, at time.Time, holds Holds) Overdue {
	due := b.AdvanceOverdue(at, holds, &sessionList{}, func(string) bool { return false }, "", func(proto.Interaction) bool { return false })
	for _, c := range due.Check {
		b.KeepParked(c, holds, &due)
	}
	return due
}

// Only an ordinary parked card is shown. A private one, one that climbs a custody chain and one still being reminded of
// never are, whatever their kind and however long they wait.
func TestRapidOnlyOrdinaryParkedCardsAreShown(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		route := rapid.SampledFrom([]string{"ladder", "private", "chain"}).Draw(t, "route")
		kind := rapid.SampledFrom([]string{"question", "permission", "plan", "screen", "own_agent"}).Draw(t, "kind")
		rungs := rapid.IntRange(1, 3).Draw(t, "rungs")
		reminders := rapid.IntRange(1, 4).Draw(t, "reminders")
		ix := permission("ix")
		ix.ExpiresAt = time.Now().Add(1000 * time.Hour)
		switch kind {
		case "question":
			ix = question("ix")
			ix.ExpiresAt = time.Now().Add(1000 * time.Hour)
		case "plan":
			ix.Kind = proto.IxPlan
		case "own_agent": // may be the owner's alone, and is not once its custody is read: kept by KeepParked
			reversible := false
			ix.Reversible = &reversible
		}
		ix.Private = route == "private"
		ladder, machines := []string{"lead", "space", "main"}[:rungs], []string{"mac", "mac", "mac"}[:rungs]
		if kind == "screen" {
			ix.Kind = proto.IxScreen
		}
		var b Book
		put(&b, ix)
		at := time.Now()
		if route == "chain" {
			b.RouteChain(ix, NewLadder("mac", machines, ladder), make([]string, rungs), "work", at)
		} else {
			b.RouteAsk(ix, "todo_1", NewLadder("mac", machines, ladder), at)
		}
		holds := NewHolds(time.Minute, time.Hour, reminders)
		reminded, shown := 0, 0
		for range 3*rungs + 3*reminders + 6 {
			at = at.Add(time.Duration(rapid.IntRange(61, 200).Draw(t, "seconds")) * time.Second)
			if held, _, _ := b.RungOf("ix", ladder[rungs-1]); route == "chain" && !held.IsZero() {
				b.NoteDelivered(NewWake("ix", ladder[rungs-1], ix.CreatedAt, held, true), at.Add(-2*time.Minute))
			}
			due := tickAll(&b, at, holds)
			reminded += len(due.Remind)
			if len(due.Exhausted) > 0 && reminded != reminders {
				t.Fatalf("ran out after %d reminders, want %d", reminded, reminders)
			}
			out := b.ShowExhausted(due.Exhausted, assistantwire.LevelP1, at)
			shown += len(out.Cards)
			if v, _ := b.View("ix"); v.Ix().Delegating != (shown == 0) || v.Told() {
				t.Fatalf("shown %d times: delegating=%v told=%v", shown, v.Ix().Delegating, v.Told())
			}
			if len(due.ToUser) != 0 {
				t.Fatalf("the user is rung for %v", due.ToUser)
			}
		}
		if want := map[bool]int{true: 1}[route == "ladder"]; shown != want {
			t.Fatalf("a %s card on %s was shown %d times, want %d", kind, route, shown, want)
		}
	})
}

// The user and the supervisor answer a shown card at the same time: one answer counts, and both are told the same one.
func TestUserAndSupervisorAnswerAShownCardOnce(t *testing.T) {
	for i := range 200 {
		ix := []proto.Interaction{permission("ix"), question("ix")}[i%2]
		var b Book
		shownCard(t, &b, ix)
		user, supervisor := allow(true), allow(false)
		if ix.Kind == proto.IxQuestion {
			user = proto.Resolution{Answers: map[string]string{"which?": "a"}}
			supervisor = proto.Resolution{Answers: map[string]string{"which?": "b"}}
		}
		supervisor.AnsweredBy = proto.AnsweredByAssistant
		who := []Answerer{NewAnswerer("device", anyone), NewAnswerer("lead", anyone).Reviewing(HandedTo("lead", mainIs("main")))}
		var got [2]Answered
		var wg sync.WaitGroup
		for j, r := range []proto.Resolution{user, supervisor} {
			wg.Go(func() { got[j] = b.Answer(context.Background(), "ix", r, who[j], &sessionList{}, &nativeStore{}) })
		}
		wg.Wait()
		first, second := got[0], got[1]
		if first.Outcome() != AnswerTaken {
			first, second = second, first
		}
		if first.Outcome() != AnswerTaken || second.Outcome() != AnswerSecond {
			t.Fatalf("outcomes %v (%v) and %v (%v), want one taken and one second", got[0].Outcome(), got[0].Err(), got[1].Outcome(), got[1].Err())
		}
		if kept, _ := second.First(); fmt.Sprint(kept.Allow != nil && *kept.Allow, kept.Answers) != fmt.Sprint(first.Answer().Allow != nil && *first.Answer().Allow, first.Answer().Answers) {
			t.Fatalf("the second was told %+v, the first gave %+v", kept, first.Answer())
		}
	}
}

// After a restart a shown card is in the user's list, its supervisor may answer it, and no clock runs on it.
func TestAShownCardStaysShownAfterARestart(t *testing.T) {
	ix := permission("ix")
	ix.ExpiresAt = time.Now().Add(1000 * time.Hour)
	var before Book
	_, save, at := shownCard(t, &before, ix)
	raw, err := json.Marshal(save)
	if err != nil {
		t.Fatal(err)
	}
	var stored cardburst.EscalatedSnapshot
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	var b Book
	b.RestoreEscalations(stored, at)
	put(&b, ix)
	shown, ok := b.RouteRestored(ix, "todo_1", NewLadder("mac", []string{"mac"}, []string{"lead"}), at)
	if !ok || shown.Delegating || shown.PushLevel != assistantwire.LevelP1 {
		t.Fatalf("restored: %v delegating=%v level=%q", ok, shown.Delegating, shown.PushLevel)
	}
	for range 10 {
		at = at.Add(2 * time.Minute)
		if due := tickAll(&b, at, NewHolds(time.Minute, time.Hour, 3)); len(due.Up)+len(due.Remind)+len(due.Exhausted)+len(due.ToUser) != 0 {
			t.Fatalf("the restored card moved: %+v", due)
		}
	}
	if todo, ok := b.AnswersFrom("ix", "lead", false); !ok || todo != "todo_1" {
		t.Fatalf("its supervisor may not answer it: %q %v", todo, ok)
	}
	other := permission("other")
	put(&b, other)
	if held, _ := b.RouteRestored(other, "todo_1", NewLadder("mac", []string{"mac"}, []string{"lead"}), at); !held.Delegating {
		t.Fatal("a card the user never had came back shown")
	}
}

// Its supervisor may still pass a shown card up, which rings as it would have before.
func TestASupervisorMayStillPassUpAShownCard(t *testing.T) {
	var b Book
	shown, _, at := shownCard(t, &b, permission("ix"))
	out := b.ReleaseToUser([]string{shown.ID}, &proto.Delegate{Reason: "yours"}, NewEscalation("todo_1", true, false, assistantwire.LevelP0, "", "irreversible"),
		func(proto.Interaction) string { return "" }, at)
	if len(out.Cards) != 1 || out.Cards[0].PushLevel != assistantwire.LevelP0 || out.Cards[0].Delegate == nil {
		t.Fatalf("passed up: %+v", out.Cards)
	}
	if esc, ok := b.EscalationOf(shown.ID, "", at); !ok || esc.InApp() || !esc.Explicit() {
		t.Fatalf("escalation %+v (%v), want the supervisor's own", esc, ok)
	}
}
