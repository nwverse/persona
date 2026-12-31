package relay

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

func digestOf(kind string, now time.Time) Message {
	signals := []supervisequeue.Signal{{Kind: kind}}
	return Message{From: SuperviseTool, Tool: SuperviseTool, At: now, Urgent: AnyDecision(signals), Signals: supervisequeue.EncodeSignals(signals)}
}

func pickNext(b *Ledger, now time.Time) (int, time.Duration) {
	return b.delivery().Next(line{b: b, to: "conv1"}, b.st.Queue.of("conv1"), now)
}

// @ relay_presence_test.go 51
func TestFailedStartMayUseAgyQueueDuringUnknownStatus(t *testing.T) {
	b := newLedger(&ledgerHost{})
	now := time.Now()
	const id = "lead"
	b.spoke(id, now)
	msg := digestOf(supervisequeue.SigFailed, now)
	row := proto.Session{SessionID: id, SourceKind: proto.SourceRuntime, SourceInstanceID: proto.HostAgy, Agent: "agy", Status: proto.StatusUnknown}
	b.observeOwners([]proto.Session{row}, now)
	if b.holdFor(id, msg, now, false) <= 0 {
		t.Fatal("the owner's input has not started yet")
	}
	row.Status = proto.StatusWorking
	b.observeOwners([]proto.Session{row}, now)
	row.Status = proto.StatusUnknown
	row.SourceInstanceID = "other"
	b.observeOwners([]proto.Session{row}, now)
	if b.holdFor(id, msg, now, false) <= 0 {
		t.Fatal("an unrelated runtime's unknown status must keep the gate")
	}
	row.SourceInstanceID = proto.HostAgy
	b.observeOwners([]proto.Session{row}, now)
	if b.holdFor(id, msg, now, false) != 0 {
		t.Fatal("an actionable failed start can use the companion's own queue")
	}
	if b.holdFor(id, digestOf(supervisequeue.SigNeedsYou, now), now, false) <= 0 {
		t.Fatal("other supervision still waits for the owner")
	}
	b.spoke(id, now)
	b.observeOwners([]proto.Session{row}, now)
	if b.holdFor(id, msg, now, false) <= 0 {
		t.Fatal("new owner input must close the gate again")
	}
}

// @ relay_presence_test.go 330
// Every rank waits for an active owner turn and is eligible immediately after it ends.
func TestRelayHoldEndsWithOwnerTurn(t *testing.T) {
	b := newLedger(&ledgerHost{})
	now := time.Now()
	b.spoke("conv1", now.Add(-30*time.Second))
	// While the owner's round is on, the gate holds every rank alike until its safety limit; the owner's own answer
	// and another conversation are not held (#6394).
	gateWait := usual.Start - 30*time.Second
	for _, tc := range []struct {
		name string
		msg  Message
		want time.Duration
	}{
		{"an ordinary message waits out the owner's round", Message{Tool: "conversation_send", At: now.Add(-10 * time.Minute)}, gateWait},
		{"a fresh decision waits just as long", Message{Tool: SuperviseTool, Urgent: true, At: now}, gateWait},
		{"a decision past the old five-minute cap still waits", Message{Tool: AskAnswerTool, At: now.Add(-5 * time.Minute)}, gateWait},
		{"the owner's own answer is not held", Message{Tool: AskAnswerTool, Owner: true, At: now}, 0},
	} {
		if got := b.holdFor("conv1", tc.msg, now, false); got != tc.want {
			t.Errorf("%s: held %s, want %s", tc.name, got, tc.want)
		}
	}
	if got := b.holdFor("other", Message{Tool: "conversation_send", At: now}, now, false); got != 0 {
		t.Fatalf("a conversation the owner did not speak in is held %s", got)
	}
	// A round seen working moves the gate to its hard cap; a list showing it stopped releases the gate.
	b.observeOwners([]proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}, now)
	if got := b.holdFor("conv1", Message{Tool: "conversation_send"}, now, false); got != usual.MaxTurn-30*time.Second {
		t.Fatalf("the working round is held %s, want the hard cap", got)
	}
	b.observeOwners([]proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}, now)
	if got := b.holdFor("conv1", Message{Tool: "conversation_send"}, now, false); got != 0 {
		t.Fatalf("after the round a relay is held %s, want no silence delay", got)
	}
	// No rank has a presence hold after the round ends.
	for _, msg := range []Message{
		{Tool: "conversation_send", At: now},
		{Tool: SuperviseTool, Urgent: true, At: now},
		{Tool: AskAnswerTool, At: now},
		{Tool: NoticeTool, State: "needs", At: now},
		{Tool: NoticeTool, State: "needs", At: now, QueuedAt: now.Add(-4 * time.Minute), DecisionAt: now},
	} {
		if got := b.holdFor("conv1", msg, now, false); got != 0 {
			t.Errorf("%s: held %s after the round, want 0", msg.Tool, got)
		}
	}
	if got := b.holdFor("other", Message{Tool: "conversation_send", At: now}, now, false); got != 0 {
		t.Fatalf("a conversation the owner did not speak in is held %s", got)
	}
	// The pick skips what is held and says how long until the first may go.
	b.st.Queue.put("conv1", []Message{
		{Tool: "conversation_send", Text: "other", At: now},
		{Tool: SuperviseTool, Urgent: true, Text: "soon", At: now.Add(-4 * time.Minute)},
	})
	if i, wait := pickNext(b, now); i != 1 || wait != 0 {
		t.Fatalf("pick %d, wait %s", i, wait)
	}
	if i, wait := pickNext(b, now.Add(time.Minute)); i != 1 || wait != 0 {
		t.Fatalf("after the decision's hold: pick %d, wait %s", i, wait)
	}
	Begin(&b.sending, "conv1", b.st.Queue.of("conv1"), 1)
	if q := b.st.Queue.of("conv1"); q[0].Text != "soon" || q[1].Text != "other" {
		t.Fatalf("the picked message is not at the head: %+v", q)
	}
}

// @ extension_event_test.go 825
// Queued extension events still wait out the active owner turn (ownerTurns), then deliver without being held for the
// post-turn ownerPresentFor window (#18288). Since #27788 no relay source waits for owner silence after the turn:
// ordinary and supervision relays go in at the same boundary, and rate-limit Due still applies.
func TestExtensionEventWaitsForOwnerTurnNotPresenceWindow(t *testing.T) {
	b := newLedger(&ledgerHost{})
	now := time.Now()
	b.spoke("conv1", now.Add(-30*time.Second))

	extMsg := Message{Tool: ExtensionEventTool, From: "example-monitor", Key: "status", At: now}
	ordMsg := Message{Tool: "conversation_send", At: now}
	supMsg := Message{Tool: SuperviseTool, At: now}

	// While ownerTurns is armed (before working is seen), extension events wait for the turn gate.
	if got, want := b.holdFor("conv1", extMsg, now, false), usual.Start-30*time.Second; got != want {
		t.Fatalf("armed ownerTurns: held %s, want %s", got, want)
	}
	// Once the owner turn is seen working, extension events wait for the round to finish.
	b.observeOwners([]proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}, now)
	if got, want := b.holdFor("conv1", extMsg, now, false), usual.MaxTurn-30*time.Second; got != want {
		t.Fatalf("working ownerTurns: held %s, want %s", got, want)
	}
	// While the round runs, ordinary and supervision relays wait for it too.
	for _, msg := range []Message{ordMsg, supMsg} {
		if got, want := b.holdFor("conv1", msg, now, false), usual.MaxTurn-30*time.Second; got != want {
			t.Fatalf("working ownerTurns: %s held %s, want %s", msg.Tool, got, want)
		}
	}
	// When the round ends, nothing waits out ownerPresentFor, though the owner spoke 30 seconds ago.
	b.observeOwners([]proto.Session{{SessionID: "conv1", Status: proto.StatusDone}}, now)
	for _, msg := range []Message{extMsg, ordMsg, supMsg} {
		if got := b.holdFor("conv1", msg, now, false); got != 0 {
			t.Fatalf("post-turn %s held %s, want 0", msg.Tool, got)
		}
	}
	// Rate-limit Due still applies to extension events.
	dueMsg := extMsg
	dueMsg.Due = now.Add(20 * time.Second)
	if got, want := b.holdFor("conv1", dueMsg, now, false), 20*time.Second; got != want {
		t.Fatalf("rate-limited extension event held %s, want %s", got, want)
	}
}

// @ relay_no_quiet_test.go 16
func TestRelayRecentOwnerActivityDoesNotHoldIdleDelivery(t *testing.T) {
	now := time.Now()
	b := newLedger(&ledgerHost{})
	b.st.Spoke = map[string]time.Time{"conv1": now}
	for _, msg := range []Message{
		{Tool: "conversation_send"},
		{Tool: SuperviseTool},
		{Tool: NoticeTool},
		{Tool: AskAnswerTool},
		{Tool: ExtensionEventTool},
	} {
		t.Run(msg.Tool, func(t *testing.T) {
			msg.At = now
			if wait := b.holdFor("conv1", msg, now, false); wait != 0 {
				t.Fatalf("idle delivery held %s after recent owner input", wait)
			}
		})
	}
}

// If an assistant process exits or is stopped (StatusOffline) after the owner's turn started working, the owner-turn
// gate must release instead of holding queued messages for usual.MaxTurn.
func TestOwnerTurnGateReleasesWhenConversationGoesOffline(t *testing.T) {

	b := newLedger(&ledgerHost{})
	now := time.Now().UTC()
	b.spoke("conv1", now)
	b.observeOwners([]proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}, now.Add(time.Second))
	if _, ok := b.ownerTurns["conv1"]; !ok {
		t.Fatal("owner turn gate dropped while working")
	}
	b.observeOwners([]proto.Session{{SessionID: "conv1", Status: proto.StatusOffline}}, now.Add(2*time.Second))
	if _, ok := b.ownerTurns["conv1"]; ok {
		t.Fatal("owner turn gate stayed armed after working conversation went offline")
	}
}

// @ relay_presence_test.go 679
// New high-priority automatic messages must not consume every idle boundary
// ahead of an older ordinary relay. Aging changes rank only, never eligibility.
func TestRelayRankAgingPreventsAutomaticMessageStarvation(t *testing.T) {
	now := time.Now().UTC()
	old := Message{Tool: "conversation_send", At: now, QueuedAt: now}
	b := newLedger(&ledgerHost{})
	for minute := range 8 {
		at := now.Add(time.Duration(minute) * time.Minute)
		urgent := Message{Tool: NoticeTool, State: "done", At: at, QueuedAt: at}
		b.st.Queue.put("conv1", []Message{urgent, old})
		want := 0
		if minute >= 5 {
			want = 1
		}
		if got, _ := pickNext(b, at); got != want {
			t.Fatalf("minute %d: picked %d, want %d", minute, got, want)
		}
	}
	owner := Message{Tool: AskAnswerTool, Owner: true, At: now.Add(8 * time.Minute)}
	b.st.Queue.put("conv1", []Message{old, owner})
	if got, _ := pickNext(b, now.Add(8*time.Minute)); got != 1 {
		t.Fatalf("automatic message overtook the owner's answer: picked %d", got)
	}
	b.st.Queue.put("conv1", []Message{{Tool: NoticeTool, State: "done", At: now.Add(8 * time.Minute)}, old})
	b.tries.HeadMissed("conv1", MessageID("conv1", old), old, now.Add(-time.Hour), false, false)
	if got, _ := pickNext(b, now.Add(8*time.Minute)); got != 1 {
		t.Fatalf("previous failure starved aged eligible message: picked %d", got)
	}
	old.Due = now.Add(time.Hour)
	b.st.Queue.of("conv1")[1] = old
	if got, _ := pickNext(b, now.Add(8*time.Minute)); got != 0 {
		t.Fatalf("aging bypassed future Due: picked %d", got)
	}
	old.Due = time.Time{}
	old.LookAfter = now.Add(time.Hour)
	b.st.Queue.of("conv1")[1] = old
	if got, _ := pickNext(b, now.Add(8*time.Minute)); got != 0 {
		t.Fatalf("aging bypassed delivery reconciliation: picked %d", got)
	}
	old.LookAfter = time.Time{}
	b.st.Queue.of("conv1")[1] = old
	b.tries.Missed("conv1", MessageID("conv1", old), now.Add(8*time.Minute))
	if got, _ := pickNext(b, now.Add(8*time.Minute)); got != 0 {
		t.Fatalf("aging bypassed failure backoff: picked %d", got)
	}
}
