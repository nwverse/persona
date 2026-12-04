package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

// keptFor answers what Later holds for to, under the relay lock.
func keptFor(s *Service, to string) []relayMsg {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	return append([]relayMsg(nil), s.relays.st.Later[to]...)
}

// keptNotes answers the notes waiting for a sweep, under the relay lock.
func keptNotes(s *Service) []relayKeptNote {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	return append([]relayKeptNote(nil), s.relays.st.KeptNotes...)
}

func handoffEventsOf(s *Service, kind string) int {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	n := 0
	for _, e := range s.work.testEvents {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// #22428: a message conversation_send keeps carries a look-by time; other kept relays do not.
func TestKeptSendCarriesALookBy(t *testing.T) {
	s, _ := newQuietService(t)
	if _, ok := s.keepRelayLater("lead1", relayMsg{From: "worker", Tool: "conversation_send", Text: "FYI.", At: time.Now().UTC()}); !ok {
		t.Fatal("could not keep")
	}
	if _, ok := s.keepRelayLater("lead1", relayMsg{From: "todo_1", Tool: prFollowupTool, Text: "A PR follow-up.", At: time.Now().UTC()}); !ok {
		t.Fatal("could not keep")
	}
	kept := keptFor(s, "lead1")
	if len(kept) != 2 {
		t.Fatalf("kept %d, want 2", len(kept))
	}
	if got := kept[0].LookBy.Sub(kept[0].QueuedAt); got != relayLookBy {
		t.Fatalf("look-by %v after it was kept, want %v", got, relayLookBy)
	}
	if !kept[1].LookBy.IsZero() {
		t.Fatalf("a kept PR follow-up got a look-by: %v", kept[1].LookBy)
	}
}

// #22428: unread past its look-by, a kept message is told once to the conversation that answers for its receiver
// (main, for a receiver in no space); the receiver is not woken, and the message stays kept for its next message.
func TestSweepTellsTheCustodianOnceAboutAnUnreadKeptMessage(t *testing.T) {
	s, f := newQuietService(t)
	if _, ok := s.keepRelayLater("lead1", relayMsg{From: "worker", FromTitle: "Patrol", Tool: "conversation_send",
		Text: "Component X is far behind upstream.", At: time.Now().UTC()}); !ok {
		t.Fatal("could not keep")
	}
	now := time.Now()
	s.sweepKeptRelays(context.Background(), now)
	if got := len(assistantSendsTo(f, "conv1")); got != 0 {
		t.Fatalf("told before its look-by: %d sends", got)
	}
	later := now.Add(relayLookBy + time.Minute)
	s.sweepKeptRelays(context.Background(), later)
	waitFor(t, "the look-by notice to main", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
	text, _ := lastSendTo(f, "conv1")["text"].(string)
	for _, want := range []string{"lead1", "Patrol", "Component X is far behind upstream."} {
		if !strings.Contains(text, want) {
			t.Errorf("the notice lacks %q:\n%s", want, text)
		}
	}
	s.sweepKeptRelays(context.Background(), later.Add(time.Hour))
	if got := len(assistantSendsTo(f, "conv1")); got != 1 {
		t.Fatalf("told %d times, want once", got)
	}
	if got := len(assistantSendsTo(f, "lead1")); got != 0 {
		t.Fatalf("the receiver was woken: %d sends", got)
	}
	kept := keptFor(s, "lead1")
	if len(kept) != 1 || !kept[0].LookByTold {
		t.Fatalf("the message did not stay kept and marked: %+v", kept)
	}
	// The carry copied before the mark still settles it once it goes in.
	carry := kept[0]
	carry.LookByTold = false
	if !s.dropRelayLater(context.Background(), "lead1", []relayMsg{carry}) || len(keptFor(s, "lead1")) != 0 {
		t.Fatal("a carry copied before the look-by mark did not settle the message")
	}
	if handoffEventsOf(s, handoffTakenEvent) != 1 {
		t.Fatal("the read kept message was not recorded as taken")
	}
}

// #22428: a kept message that expires unread is told to its sender, not dropped silently.
func TestExpiredKeptMessageIsToldToItsSender(t *testing.T) {
	s, f := newQuietService(t)
	if _, ok := s.keepRelayLater("lead1", relayMsg{From: "conv1", FromTitle: "Main", Tool: "conversation_send",
		Text: "Please look at the release notes.", At: time.Now().UTC()}); !ok {
		t.Fatal("could not keep")
	}
	s.relays.mu.Lock()
	s.relays.st.Later["lead1"][0].QueuedAt = time.Now().Add(-relayLaterKeep - time.Hour)
	s.relays.mu.Unlock()
	s.sweepKeptRelays(context.Background(), time.Now())
	waitFor(t, "the expiry notice to the sender", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
	text, _ := lastSendTo(f, "conv1")["text"].(string)
	if !strings.Contains(text, "lead1") || !strings.Contains(text, "Please look at the release notes.") {
		t.Fatalf("the notice does not name the message:\n%s", text)
	}
	if len(keptFor(s, "lead1")) != 0 || len(keptNotes(s)) != 0 {
		t.Fatal("the expired message or its note stayed")
	}
	if handoffEventsOf(s, handoffDroppedEvent) != 1 {
		t.Fatal("the expired message was not recorded as dropped")
	}
}

// #22428: past relayLaterMax, the oldest kept message leaves and its sender is told.
func TestOverflowedKeptMessageIsToldToItsSender(t *testing.T) {
	s, f := newQuietService(t)
	for i := range relayLaterMax + 1 {
		text := "Update."
		if i == 0 {
			text = "The oldest update."
		}
		if _, ok := s.keepRelayLater("lead1", relayMsg{From: "conv1", Tool: "conversation_send", Text: text, At: time.Now().UTC()}); !ok {
			t.Fatal("could not keep")
		}
	}
	if got := len(keptFor(s, "lead1")); got != relayLaterMax {
		t.Fatalf("kept %d, want %d", got, relayLaterMax)
	}
	notes := keptNotes(s)
	if len(notes) != 1 || notes[0].Why != keptOverflow || notes[0].Excerpt != "The oldest update." {
		t.Fatalf("notes = %+v", notes)
	}
	s.sweepKeptRelays(context.Background(), time.Now())
	waitFor(t, "the overflow notice to the sender", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
	if text, _ := lastSendTo(f, "conv1")["text"].(string); !strings.Contains(text, "The oldest update.") {
		t.Fatalf("the notice does not name the dropped message:\n%s", text)
	}
}

// #22428: a deferred wake the relay refuses for good is told to its sender, and the message keeps its look-by.
func TestRefusedDeferredWakeIsToldToItsSender(t *testing.T) {
	f := newFakeHub().withMachine()
	s, ctx, _ := newFanoutTestService(t, nil, f, "worker", "lead3")
	now := time.Now()
	if _, ok := s.keepRelayLater("lead3", relayMsg{From: "worker", FromTitle: "worker", Tool: "conversation_send",
		Text: "Please rebase.", At: now.UTC(), DeferredWake: true}); !ok {
		t.Fatal("could not keep")
	}
	s.relays.mu.Lock()
	if s.relays.st.Hops == nil {
		s.relays.st.Hops = map[string]relayHop{}
	}
	s.relays.st.Hops["worker"] = relayHop{Hop: relayMaxHops, At: now}
	s.relays.mu.Unlock()
	if promoted, retry, _, transient := s.promoteFanoutWake(ctx, "worker", "lead3", now); promoted || transient || !retry.IsZero() {
		t.Fatalf("promote = %v, %v, transient %v; want a permanent refusal", promoted, retry, transient)
	}
	kept := keptFor(s, "lead3")
	if len(kept) != 1 || kept[0].DeferredWake || kept[0].LookBy.IsZero() {
		t.Fatalf("the refused message is not kept with a look-by: %+v", kept)
	}
	notes := keptNotes(s)
	if len(notes) != 1 || notes[0].Why != keptWakeRefused || notes[0].From != "worker" || notes[0].Reason == "" {
		t.Fatalf("notes = %+v", notes)
	}
	s.sweepKeptRelays(ctx, now)
	waitFor(t, "the refusal notice to the sender", func() bool { return f.sentTo("worker") == 1 })
	if f.sentTo("lead3") != 0 {
		t.Fatal("the receiver was woken")
	}
}
