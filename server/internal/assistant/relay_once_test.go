//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A supervision message in doubt keeps the conversation's pushes held while its line is found (its turn is a side
// exchange), and lets them go when it is not.
func TestSupervisionRelayInDoubtKeepsItsHoldOnlyWhenItWentIn(t *testing.T) {
	for _, wentIn := range []bool{true, false} {
		t.Run(fmt.Sprint("went in ", wentIn), func(t *testing.T) {
			s, f := newQuietService(t)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			s.queueRelay("conv1", relay.Message{Tool: relay.SuperviseTool, Text: "a task waits for your review", At: time.Now().UTC()})
			tries := relayTries(f, "conv1")
			f.mu.Lock()
			prev := f.onAssistantSend
			f.onAssistantSend = func(f *fakeHub, p map[string]any) {
				prev(f, p)
				if wentIn {
					text, _ := p["text"].(string)
					f.items = append(f.items, proto.Item{Seq: len(f.items) + 1, Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()})
				}
			}
			f.failAssistant = context.DeadlineExceeded
			f.mu.Unlock()
			s.drainRelays("server", []proto.Session{idle})
			waitFor(t, "the try in doubt to settle", func() bool { return len(triesOf(f, tries)) == 1 && !drainingNow(s, "conv1") })
			if got := s.supervising("conv1"); got != wentIn {
				t.Fatalf("pushes held %v, want %v", got, wentIn)
			}
		})
	}
}

// A logical relay can reach the model before it appears in the manager's first transcript read.
func TestLogicalSupervisionFinishAfterUnconfirmedSend(t *testing.T) {
	for _, queued := range []bool{false, true} {
		for _, state := range []string{"landed", "legacy_echo", "absent", "other_id", "no_id", "owner_paste", "newer_input", "owner_spoke", "owner_spoke_ended", "owner_spoke_promoted", "turn_ended", "promoted"} {
			t.Run(fmt.Sprintf("queued=%v/%s", queued, state), func(t *testing.T) {
				store := &memStore{}
				s, f := newQuietServiceOn(t, store)
				ctx := context.Background()
				at := time.Now()
				text := prompts.RenderSupervise(prompts.Supervise{Entries: []prompts.SuperviseEntry{{Kind: "review", Title: "Example task"}}})
				msg := relay.Message{Tool: relay.SuperviseTool, Text: text, At: at}
				relayID := relay.MessageID("conv1", msg)
				var sentText string
				f.mu.Lock()
				f.onAssistantSend = func(_ *fakeHub, params map[string]any) {
					if params["once_id"] == relayID {
						sentText, _ = params["text"].(string)
					}
				}
				f.failAssistant = context.DeadlineExceeded
				f.mu.Unlock()
				if queued {
					s.queueRelay("conv1", msg)
					t.Cleanup(func() { stopRelayTimer(s, "conv1") })
					idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
					drainRelayTest(t, s, idle)
					stopRelayTimer(s, "conv1")
				} else if err := s.tryDirectRelay(ctx, "server", "conv1", &msg); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("initial send error = %v", err)
				}
				failSupervisionIf(t, s.supervising("conv1"), "an unconfirmed delivery is still suppressing pushes")
				f.mu.Lock()
				delivered := sentText
				f.mu.Unlock()
				if got := prompts.RelayMessageID(delivered); got != relayID {
					t.Fatalf("sent relay envelope ID = %q, want %q", got, relayID)
				}
				// The node records synthetic IDs as delivery receipts separately
				// and omits them from current runtime transcript items.
				var clientID string
				switch state {
				case "legacy_echo":
					clientID = proto.SegmentOnceIDPrefix + relayID
				case "other_id":
					delivered = prompts.RelayMessageText(text, msg.Source(), relayID+"-different")
				case "no_id":
					delivered = prompts.MessageSourceText(text, msg.Source())
				case "owner_paste":
					delivered = prompts.ProtectUserMessage(delivered)
				}
				f.mu.Lock()
				if state != "absent" {
					f.items = []proto.Item{
						{Seq: 1, Role: "user", Kind: proto.KindText, Text: "Earlier owner request"},
						{Seq: 2, Role: "user", Kind: proto.KindText, TS: at, ClientMsgID: clientID, Text: delivered},
						{Seq: 3, Role: "system", Kind: proto.KindNotice, Text: "Example runtime notice"},
					}
				}
				if state == "newer_input" {
					f.items = append(f.items, proto.Item{Seq: 4, Role: "user", Kind: proto.KindText, Text: "Next owner request"})
				}
				f.mu.Unlock()
				if state == "other_id" {
					if arrived, err := s.relayArrived("server", "conv1", msg); arrived || err != nil {
						t.Fatalf("a different delivery with the same words confirmed the relay: arrived=%v err=%v", arrived, err)
					}
				}
				spoke := strings.HasPrefix(state, "owner_spoke")
				if spoke {
					s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
				}
				switch state {
				case "turn_ended", "owner_spoke_ended":
					s.endSupervisionTurn(ctx, "conv1", time.Now(), false)
				case "promoted", "owner_spoke_promoted":
					requireSupervisionOK(t, s.promoteSupervision("conv1"))
				}
				receipt, err := s.toolSupervisionFinish(ctx, "conv1", json.RawMessage(`{"visibility":"silent","summary":"Checked the example task."}`))
				if state == "landed" || state == "legacy_echo" || state == "owner_spoke" {
					failSupervisionIf(t, err != nil || !strings.Contains(receipt, `"visibility":"silent"`) || s.supervising("conv1") == spoke, "late delivery did not keep its supervision hold: result %q, error %v", receipt, err)
					restarted, _ := newQuietServiceOn(t, store)
					failSupervisionIf(t, restarted.supervising("conv1") == spoke, "verified supervision push state changed after restart")
				} else if promoted := strings.HasSuffix(state, "promoted"); promoted && !keptVisible(receipt, err) || !promoted && err == nil {
					t.Fatalf("%s allowed a silent finish: %q, %v", state, receipt, err)
				}
			})
		}
	}
}

func TestQueuedOwnerInputSupervisionRelayRetry(t *testing.T) {
	const machine, session = "server", "conv1"
	for _, tc := range []struct {
		name                    string
		confirm, promote, fresh bool
	}{
		{name: "pending"},
		{name: "confirmed before retry", confirm: true},
		{name: "promoted before retry", promote: true},
		{name: "different relay", promote: true, fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, f := newQuietServiceOn(t, &memStore{})
			msg := relay.Message{Tool: relay.SuperviseTool, Text: "Check the example task.", At: time.Now()}
			f.mu.Lock()
			f.failAssistant = context.DeadlineExceeded
			f.mu.Unlock()
			if err := s.tryDirectRelay(ctx, machine, session, &msg); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("first delivery should be unconfirmed: %v", err)
			}
			s.UserSpoke(ctx, SessionRef{MachineID: machine, SessionID: session})
			if tc.confirm {
				f.mu.Lock()
				f.items = []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText,
					Text: prompts.RelayMessageText(msg.Text, msg.Source(), msg.OnceID)}}
				f.mu.Unlock()
				if _, err := s.toolSupervisionFinish(ctx, session, silentSupervisionFinish); err != nil {
					t.Fatalf("late transcript echo should restore the hold: %v", err)
				}
			}
			if tc.promote {
				requireSupervisionOK(t, s.promoteSupervision(session))
			}
			if tc.fresh {
				msg = relay.Message{Tool: relay.SuperviseTool, Text: "Check a separate example task.", At: time.Now()}
			}
			requireSupervisionEqual(t, s.queueRelay(session, msg), 1, "queued deliveries = %d, want 1")
			rs := relayNow(t, s)
			head := rs.Queue[session][0]
			f.mu.Lock()
			f.failAssistant = nil
			f.mu.Unlock()
			if _, wait, err := s.tryQueuedRelay(ctx, machine, session, &head); err != nil || wait != 0 {
				t.Fatalf("queued delivery should be confirmed: wait %v, error %v", wait, err)
			}
			if got := s.supervising(session); got != tc.fresh {
				t.Errorf("conversation-wide push hold after delivery = %t, want %t", got, tc.fresh)
			}
			if receipt, err := s.toolSupervisionFinish(ctx, session, silentSupervisionFinish); err != nil || (tc.promote && !tc.fresh && (!strings.Contains(receipt, `"downgraded":true`) || !strings.Contains(receipt, `"visibility":"user"`) || strings.Contains(receipt, `"visibility":"silent"`))) || (!(tc.promote && !tc.fresh) && !strings.Contains(receipt, `"visibility":"silent"`)) {
				t.Errorf("silent finish of the supervision delivery = %q, %v", receipt, err)
			}
			if tc.fresh {
				return
			}

			// The next input can appear without a stopped row between the two turns.
			f.mu.Lock()
			sent := f.sentItems[session]
			f.items = []proto.Item{sent[len(sent)-1], {Seq: 2, Role: "user", Kind: proto.KindText, Text: "Show my result."}}
			delete(f.sentItems, session)
			f.mu.Unlock()
			if _, err := s.toolSupervisionFinish(ctx, session, silentSupervisionFinish); err == nil {
				t.Error("the retried delivery let the owner turn finish silently")
			}
			end := s.endSupervisionTurn(ctx, session, time.Now(), false)
			if s.endedSupervisionMatches(ctx, session, end) {
				t.Error("the retried delivery could suppress the owner's completion push")
			}
		})
	}
}

func TestRelayContextOnlySurvivesTranscriptParsing(t *testing.T) {
	for _, codex := range []bool{false, true} {
		t.Run(fmt.Sprintf("codex=%v", codex), func(t *testing.T) {
			s, f := newQuietService(t)
			t.Cleanup(func() { stopRelayTimer(s, "conv1") })
			idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
			const body = "The only content was in this block."
			msg := relay.Message{From: "conv2", Tool: "conversation_send", At: time.Now().UTC(),
				Text: "<persona-context>" + body + "</persona-context>"}
			s.queueRelay("conv1", msg)
			tries := relayTries(f, "conv1")
			var line string
			f.mu.Lock()
			prev := f.onAssistantSend
			f.onAssistantSend = func(f *fakeHub, p map[string]any) {
				prev(f, p)
				line = p["text"].(string)
			}
			f.failAssistant = context.DeadlineExceeded
			f.mu.Unlock()
			drainRelayTest(t, s, idle)

			chat := newTranscriptChat(t, codex)
			chat.user(line)
			items, _, _ := chat.file.PageTurns(0, 3, 2000)
			failSupervisionIf(t, len(items) != 1 || strings.Contains(items[0].Text, body), "expected one transcript line with the bare context removed, got %+v", items)
			items[0].TS = time.Now() // the transcript fixture uses a fixed timestamp
			f.mu.Lock()
			f.items = items
			f.failAssistant = nil
			f.mu.Unlock()
			advanceRelayLook(t, s, "conv1", 1)
			drainRelayTest(t, s, idle)
			if got := triesOf(f, tries); len(got) != 1 || s.relays.QueueCount("conv1") != 0 {
				t.Fatalf("parsed transcript did not settle the relay: tries %v, queue depth %d", got, s.relays.QueueCount("conv1"))
			}
		})
	}
}

func TestConversationSendReportsNodeReceipt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt bool
		queued    bool
		err       error
		want      string
	}{
		{name: "older node delivered", want: "Sent to"},
		{name: "node queued", queued: true, want: "Queued for"},
		{name: "interjection queued", interrupt: true, queued: true, want: "Queued for"},
		{name: "interjection refused while busy", interrupt: true, err: &rpc.Error{Code: "busy"}, want: "is queued"},
		{name: "reply lost", err: context.DeadlineExceeded, want: "Waiting to confirm delivery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &memStore{}
			s, f := newQuietServiceOn(t, store)
			ctx := t.Context()
			setSettings(t, s, func(v *Settings) { v.UrgentRelay = true })
			f.setLocale(string(i18n.En))
			status := proto.StatusIdle
			if tc.interrupt {
				status = proto.StatusWorking
			}
			f.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: status})
			f.mu.Lock()
			f.known["conv2"] = true
			f.failAssistant = tc.err
			f.assistantAnswer = func(map[string]any) map[string]any {
				if tc.queued {
					return map[string]any{"queued": true} // no queue diagnostics on older nodes
				}
				return nil
			}
			f.mu.Unlock()
			tries := relayTries(f, "conv2")
			args := fmt.Appendf(nil, `{"id":"conv2","text":"status","priority":"urgent","interrupt":%t}`, tc.interrupt)
			out, err := s.toolConversationSend(ctx, "conv1", args)
			failSupervisionIf(t, err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "interjecting"), "receipt = %q, %v, want %q", out, err, tc.want)
			q := queuedRelays(s, "conv2")
			ids := triesOf(f, tries)
			failSupervisionIf(t, len(ids) != 1, "sends = %q, want one", ids)
			if tc.queued || tc.err != nil {
				msg := storedMessage(t, store, "conv2")
				if msg.Interject || msg.DeliveryQueued != tc.queued || relay.MessageID("conv2", msg) != ids[0] ||
					((tc.queued || supervisequeue.RelayInDoubt(tc.err)) && msg.TriedAt.IsZero()) {
					t.Fatalf("saved relay = %+v", msg)
				}
				failSupervisionIf(t, supervisequeue.RelayInDoubt(tc.err) && !msg.LookAfter.IsZero(), "a lost reply should be eligible for an immediate transcript check")
			} else if len(q) != 0 {
				t.Fatalf("delivered relay still queued: %+v", q)
			}
		})
	}
}

func TestRelayMixedNodeReceiptsReconcileByID(t *testing.T) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	at := time.Now().UTC()
	index := map[string]int{}
	sent := map[string]proto.Item{}
	pending := map[string]bool{}
	for i := range 9 {
		tool := [3]string{"conversation_send", relay.ExtensionEventTool, relay.NoticeTool}[i/3]
		msg := relay.Message{From: map[bool]string{true: "conv3", false: "conv2"}[i == 2], Tool: tool, Text: "Same words for every delivery", At: at.Add(time.Duration(i))}
		id := relay.MessageID(idle.SessionID, msg)
		index[id] = i
		if i%3 != 0 {
			pending[id] = i%3 == 1 // queued downstream or an ambiguous send
		}
		s.queueRelay(idle.SessionID, msg)
	}
	f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			OnceID string `json:"once_id"`
			Text   string `json:"text"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		i, ok := index[p.OnceID]
		if !ok || sent[p.OnceID].Text != "" || prompts.RelayMessageID(p.Text) != p.OnceID {
			t.Errorf("unexpected send of relay %q", p.OnceID)
		}
		item := proto.Item{Seq: i + 1, Role: "user", Kind: proto.KindText, Text: p.Text, TS: at}
		sent[p.OnceID] = item
		switch i % 3 {
		case 1:
			return map[string]any{"queued": true}, nil
		case 2:
			return nil, context.DeadlineExceeded
		default:
			f.items = append(f.items, item)
			return map[string]any{}, nil
		}
	})
	verifyQueue := func() {
		t.Helper()
		var st savedRelay
		requireSupervisionOK(t, supervisionEditError(store.Setting(t.Context(), relayStateKey, &st)))
		q := st.Queue[idle.SessionID]
		failSupervisionIf(t, len(q) != len(pending), "durable queue has %d relays, want %d", len(q), len(pending))
		for _, m := range q {
			id := relay.MessageID(idle.SessionID, m)
			if queued, ok := pending[id]; !ok || m.DeliveryQueued != queued || m.TriedAt.IsZero() || m.LookAfter.IsZero() {
				t.Fatalf("unexpected queue state for %s: %+v", id, m)
			}
		}
	}
	for range index {
		drainRelayTest(t, s, idle)
	}
	verifyQueue()
	for id := range pending {
		f.mu.Lock()
		f.items = append(f.items, sent[id])
		f.mu.Unlock()
		editRelay(t, s, func(rs *savedRelay) {
			for i := range rs.Queue[idle.SessionID] {
				m := &rs.Queue[idle.SessionID][i]
				if relay.MessageID(idle.SessionID, *m) == id {
					m.LookAfter = time.Time{}
				}
			}
		})
		drainRelayTest(t, s, idle)
		delete(pending, id)
		verifyQueue()
	}
}

// settleRelay has s settle msg, the copy of conv1's head that a drain had, as one that leaves the queue. again: it is to be
// said again.
func settleRelay(t *testing.T, s *Service, msg relay.Message, again bool) (left bool, replay []supervisequeue.Signal) {
	t.Helper()
	settled, news, ok := s.relays.SettlePicked(relay.Sent{Row: relay.ListedSession{Session: proto.Session{SessionID: "conv1"}}, Machine: "server",
		Msg: msg, Outcome: relay.Tried(msg, msg).Leaves(), Leaves: true, Again: again})
	stopRelayTimer(s, "conv1")
	failSupervisionIf(t, !ok, "the relay state could not be read")
	return settled.Left(), news.Replay
}

// A second exact confirmation can rewrite a withdrawn head while its earlier copy is being drained. The old copy must
// not restore signals from a head it did not actually remove. The head's durable doubt time must also survive restart
// and a landed check that could not remove that changed head, or a later drain replays delivered signals (#5732).
func TestWithdrawnRelayReplayRequiresRemovingSameHead(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	start := supervisequeue.Signal{Todo: "todo-b", Kind: supervisequeue.SigUnjudged, Key: "start-unknown@todo-b", At: time.Now()}
	other := supervisequeue.Signal{Todo: "todo-c", Kind: supervisequeue.SigStalled, Key: "still-pending", At: time.Now()}
	oldSignals := []supervisequeue.Signal{start, other}
	msg := relay.Message{Tool: relay.SuperviseTool, Text: "mixed supervision", At: time.Now(), Withdrawn: true, DoubtedAt: time.Now().Add(-time.Second), Signals: supervisequeue.EncodeSignals(oldSignals)}
	failSupervisionIf(t, s.queueRelay("conv1", msg) != 1, "the withdrawn head was not queued")
	f.setItems(append(f.items, proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: msg.Text, TS: time.Now()})...)
	newSignals := []supervisequeue.Signal{other}
	updated := msg
	updated.Signals = supervisequeue.EncodeSignals(newSignals) // the second confirmation removed start from the durable head, retaining its doubt time
	editRelay(t, s, func(rs *savedRelay) { rs.Queue["conv1"][0] = updated })
	editRelayMemory(t, s, func(m *relayMemory) { m.Doubted = nil }) // only the durable head survives a real restart
	failSupervisionIf(t, !s.relayLanded("server", "conv1", msg), "the persisted in-doubt original was not recognized after restart")
	_, replay := settleRelay(t, s, msg, true)
	queued, restored := s.relays.QueueCount("conv1"), relayNow(t, s).SupervisePending[start.ID()]
	failSupervisionIf(t, len(replay) != 0 || restored.Key != "", "a stale head copy replayed confirmed signals: replay=%+v restored=%+v", replay, restored)
	failSupervisionIf(t, queued != 1, "the changed queue head was removed by an older copy: %d queued", queued)
	failSupervisionIf(t, !s.relayLanded("server", "conv1", updated), "the changed-head check discarded the durable delivery evidence before removal")
	_, replay = settleRelay(t, s, updated, false)
	queued = s.relays.QueueCount("conv1")
	failSupervisionIf(t, len(replay) != 0 || queued != 0, "the landed updated head was replayed or retained: replay=%+v queued=%d", replay, queued)
}

// A successful original digest covers only signals it actually carried. A concurrently retained new signal must keep
// both its queue head and durable outbox entry even when the narrowed head is withdrawn (#5732).
func TestSuccessfulRelayRemovalRejectsUncoveredSupervisionSignals(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	start := supervisequeue.Signal{Todo: "todo-a", Kind: supervisequeue.SigUnjudged, Key: "start", At: time.Now()}
	other := supervisequeue.Signal{Todo: "todo-b", Kind: supervisequeue.SigStalled, Key: "other", At: time.Now()}
	sent := relay.Message{Tool: relay.SuperviseTool, Text: "mixed supervision", At: time.Now(), Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{start, other})}
	failSupervisionIf(t, s.queueRelay("conv1", sent) != 1, "the mixed digest was not queued")
	newSignal := supervisequeue.Signal{Todo: "todo-c", Kind: supervisequeue.SigReview, Key: "new-after-send", At: time.Now()}
	editRelay(t, s, func(rs *savedRelay) {
		rs.Queue["conv1"][0].Withdrawn = true
		rs.Queue["conv1"][0].Signals = supervisequeue.EncodeSignals([]supervisequeue.Signal{newSignal})
		rs.SupervisePending = map[string]supervisequeue.Signal{newSignal.ID(): newSignal}
	})
	left, replay := settleRelay(t, s, sent, true)
	queued, retained := s.relays.QueueCount("conv1"), relayNow(t, s).SupervisePending[newSignal.ID()]
	failSupervisionIf(t, left || len(replay) != 0 || queued != 1 || retained.Key != newSignal.Key, "an uncovered new signal was acknowledged: replay=%+v queued=%d retained=%+v", replay, queued, retained)
}

// A manager can stop after the original send lands but before it removes a withdrawn durable head. That head has no
// in-doubt marker, yet its original line is already in the conversation: the remaining signals must not be replayed.
func TestWithdrawnRelayLandedBeforeRestartDoesNotReplayWithoutDoubt(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	start := supervisequeue.Signal{Todo: "todo-b", Kind: supervisequeue.SigUnjudged, Key: "start-unknown@todo-b", At: time.Now()}
	other := supervisequeue.Signal{Todo: "todo-c", Kind: supervisequeue.SigStalled, Key: "already-delivered", At: time.Now()}
	signals := []supervisequeue.Signal{start, other}
	msg := relay.Message{Tool: relay.SuperviseTool, Text: "mixed supervision", At: time.Now(), Withdrawn: true, Signals: supervisequeue.EncodeSignals(signals)}
	failSupervisionIf(t, s.queueRelay("conv1", msg) != 1, "the withdrawn head was not queued")
	f.setItems(append(f.items, proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: msg.Text, TS: time.Now()})...)
	s.drainRelays("server", []proto.Session{{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}})
	waitFor(t, "the landed withdrawn head to leave the queue", func() bool { return s.relays.QueueCount("conv1") == 0 })
	if got := storedSupervisePending(t, s); len(got) != 0 {
		t.Fatalf("the landed original left signals for a duplicate after restart: %+v", got)
	}
}

// Selective /stop owns the same doubtful-head boundary as start confirmation. If the original mixed text did not land,
// its stopped task must not be sent again; the remaining task is replayed without the old text (#5732).
func TestStopDoubtfulMixedDigestDoesNotResendStoppedTask(t *testing.T) {
	st := &memOver{memStore: &memStore{}}
	var failing atomic.Bool
	var refused atomic.Int32
	st.putSetting = func(ctx context.Context, key string, v any) error {
		if key == relayStateKey && failing.Load() {
			refused.Add(1)
			return errors.New("save failed")
		}
		return st.memStore.PutSetting(ctx, key, v)
	}
	s, f := newQuietServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	stopped := supervisequeue.Signal{Todo: "stopped-task", Kind: supervisequeue.SigReview, Key: "stopped-review", At: time.Now()}
	other := supervisequeue.Signal{Todo: "other-task", Kind: supervisequeue.SigReview, Key: "other-review", At: time.Now()}
	signals := []supervisequeue.Signal{stopped, other}
	msg := relay.Message{Tool: relay.SuperviseTool, Text: "stopped task\nremaining task", At: time.Now(), DoubtedAt: time.Now().Add(-time.Second), Signals: supervisequeue.EncodeSignals(signals)}
	s.queueRelay("conv1", msg)
	n, taken := s.dropQueuedSupervisionTasks("conv1", map[string]bool{stopped.Todo: true}, nil)
	failSupervisionIf(t, n != 0 || len(taken) != 1 || taken[0].Key != stopped.Key, "selective stop of a doubtful head = %d, %+v", n, taken)
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	failing.Store(true) // a head whose removal is not saved still holds its signals: nothing is said again yet
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "refused removals", func() bool { return refused.Load() >= 3 })
	s.supervise.mu.Lock()
	again := len(s.supervise.pending)
	s.supervise.mu.Unlock()
	if again != 0 || s.relays.QueueCount("conv1") != 1 {
		t.Fatalf("after refused removals %d signals are to be said again and %d messages are queued, want 0 and 1", again, s.relays.QueueCount("conv1"))
	}
	failing.Store(false)
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "the doubtful stopped head to settle", func() bool { return s.relays.QueueCount("conv1") == 0 })
	requireSupervisionText(t, strings.Join(f.noticesTo("conv1"), "\n"), "stopped task", false, "the failed original resent a stopped task: %q")
	if got := storedSupervisePending(t, s)[other.ID()]; got.Key != other.Key {
		t.Fatalf("the other mixed signal was not replayed after the doubtful head failed: %+v", got)
	}
}

// echoLostReplies has every assistant.send land in the chat as the user's item (at seq; 0: the next one) and still
// fail with context.DeadlineExceeded: the message went in, its reply was lost.
func echoLostReplies(f *fakeHub, seq int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		if prev != nil {
			prev(f, p)
		}
		text, _ := p["text"].(string)
		f.items = append(f.items, proto.Item{Seq: cmp.Or(seq, len(f.items)+1), Role: "user", Kind: proto.KindText, Text: text, TS: time.Now()})
	}
	f.failAssistant = context.DeadlineExceeded
}

func TestRelayCASChangedHeadBacksOff(t *testing.T) {
	st := newCASTestStore()
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	s.queueRelay("conv1", relay.Message{From: "source", Tool: "conversation_send", Text: "original", At: time.Now().UTC(), Quote: &quoteverify.Request{}})
	f.mu.Lock()
	prev := f.onAssistantSend
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		if prev != nil {
			prev(f, p)
		}
		competingRelay(st, func(rs *savedRelay) { rs.Queue["conv1"][0].Quote.Text = "replacement" })
		f.calls = nil // count only work scheduled after the in-flight send
	}
	f.mu.Unlock()
	drainRelayTest(t, s, idle)
	replacement := queuedRelays(s, "conv1")
	failSupervisionIf(t, len(replacement) != 1 || replacement[0].Quote.Text != "replacement", "replacement head lost")
	// Give an immediate callback enough time to fire.
	<-time.After(75 * time.Millisecond)
	f.mu.Lock()
	lists := 0
	for _, call := range f.calls {
		if call.Method == DeviceSessionsList {
			lists++
		}
	}
	f.mu.Unlock()
	failSupervisionIf(t, lists != 0, "replacement immediately reselected through %d session-list RPCs", lists)
	// A single completed RPC must not immediately select the replacement again.
	failSupervisionIf(t, relay.ResaveAfter <= 0, "replacement retry is immediate")
}

func TestRelayCASConfirmationFailureRetainsHead(t *testing.T) {
	st, failReceipt := newCASTestStore(), false
	st.update = func(key string) error {
		if failReceipt && strings.HasPrefix(key, "assistant.todo_outbox/") {
			return errors.New("synthetic receipt write failure")
		}
		return nil
	}
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	key := todoruntime.NewKey("synthetic-todo", "round", todoruntime.PRStatusWake())
	box := todoruntime.NewOutbox(st)
	e, _, err := box.Enqueue(t.Context(), key, "synthetic wake")
	requireSupervisionOK(t, err)
	if _, _, err = box.Dispatch(t.Context(), e, todoruntime.RelayTransport("delivery")); err != nil {
		t.Fatal(err)
	}
	g := supervisequeue.Signal{Todo: "synthetic-todo", Kind: supervisequeue.SigReview, Key: "round", Deliveries: []todoruntime.Key{key}}
	s.queueRelay("conv1", relay.Message{From: "source", Tool: "conversation_send", Text: "synthetic report", At: time.Now().UTC(), Quote: &quoteverify.Request{}, TodoDeliveryID: "delivery", Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{g})})
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	tries := relayTries(f, "conv1")
	echoLostReplies(f, 1)
	failReceipt = true
	drainRelayTest(t, s, idle)
	stopRelayTimer(s, "conv1")
	var durable savedRelay
	_, _ = st.Setting(t.Context(), relayStateKey, &durable)
	failSupervisionIf(t, len(durable.Queue["conv1"]) != 1 || s.relays.QueueCount("conv1") != 1, "failed confirmation deleted head")
	failReceipt = false
	editRelay(t, s, func(rs *savedRelay) {
		rs.Queue["conv1"][0].LookAfter = time.Time{}
	})
	drainRelayTest(t, s, idle)
	failSupervisionIf(t, s.relays.QueueCount("conv1") != 0 || len(triesOf(f, tries)) != 1, "confirmation recovery lost or resent message")
	e, _, err = box.Lookup(t.Context(), key)
	failSupervisionIf(t, err != nil || e.State() != todoruntime.Acked(), "receipt not acked: %v", err)
}
