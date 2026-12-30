//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The previous turn ended leaving its closing words, and the queued message still never showed up
// past QueuedMost: keep checking the original message without suggesting a resend.
func TestCheckChannelRunQueuedPastMostChecksOriginalRequest(t *testing.T) {
	s, sent, r := queuedRunHub(t, "")
	s.checkChannelRun(r.ID)
	s.channelProgressTick(r.ID)
	s.channelProgressTick(r.ID)
	if len(*sent) != 1 {
		t.Fatalf("got %d messages sent, want 1: %v", len(*sent), *sent)
	}
	text, _ := (*sent)[0]["text"].(string)
	if strings.Contains(text, "上一轮的收尾话") {
		t.Fatalf("the previous turn's words were answered with: %q", text)
	}
	if !strings.Contains(text, i18n.T("", "assistant-channels_runs.checking")) || (*sent)[0]["kind"] != channel.OutNote {
		t.Fatalf("want one pending notice, got %v", *sent)
	}
	if n := len(s.channels().Runs("examplechat")); n != 1 {
		t.Fatalf("%d runs left while waiting for the original receipt, want 1", n)
	}
}

// While the conversation is still working the run waits on: a not-found read never ends it.
func TestCheckChannelRunQueuedWhileWorkingKeepsWaiting(t *testing.T) {
	s, sent, r := queuedRunHub(t, proto.StatusWorking)
	s.checkChannelRun(r.ID)
	if len(*sent) != 0 {
		t.Fatalf("a working conversation answered the channel: %v", *sent)
	}
	if n := len(s.channels().Runs("examplechat")); n != 1 {
		t.Fatalf("%d runs left; want the run still waiting", n)
	}
}

// Done/idle with running compaction is still active: the queued turn's substantive answer can follow it.
func TestCheckChannelRunQueuedWhileCompactingWaitsThenAnswers(t *testing.T) {
	s, sent, r := queuedRunHub(t, proto.StatusDone)
	h := s.hub.(*pagedHub)
	h.Hub.(*fakeHub).setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone, Compaction: &proto.Compaction{State: proto.CompactionRunning}})
	turn := liveTurn(s, r)
	s.checkChannelRun(r.ID)
	if len(*sent) != 0 || len(s.channels().Runs("examplechat")) != 1 {
		t.Fatalf("compacting conversation ended the run: sent %v, runs %+v", *sent, s.channels().Runs("examplechat"))
	}
	h.items = append(h.items,
		proto.Item{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "全新的排队问题", ClientMsgID: "wechat-9"},
		proto.Item{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "answer after compaction"})
	h.Hub.(*fakeHub).setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone, Compaction: &proto.Compaction{State: proto.CompactionDone}, Background: []proto.BackgroundTask{{Kind: "shell", Daemon: true}}})
	s.checkChannelRun(r.ID)
	if len(*sent) != 1 || (*sent)[0]["text"] != "answer after compaction" || (*sent)[0]["reply_to"] != "m9" || len(s.channels().Runs("examplechat")) != 0 {
		t.Fatalf("answer after compaction = %v, runs %+v", *sent, s.channels().Runs("examplechat"))
	}
	select {
	case <-turn.Done():
	default:
		t.Fatal("the answered run did not close")
	}
}

// heldRunHub builds a run that already answered its channel message and was held with background work still running.
// Its base is the original answer; continuation is the next turn after that answer. The session's WokeByTask and
// Background fields reflect what the hub reports for that next turn.
func heldRunHub(t *testing.T, continuation []proto.Item, background int, pageSize ...int) (*Service, *[]map[string]any, *channel.Run) {
	t.Helper()
	page := 4
	if len(pageSize) > 0 {
		page = pageSize[0]
	}
	f := newFakeHub().withMachine()
	items := append([]proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "original channel question", ClientMsgID: "examplechat-m9"},
		{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "original channel answer"},
	}, continuation...)
	h := &pagedHub{Hub: f, page: page, full: map[string]string{}, items: items}
	sent := exampleChannelSink(f, 200)
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	driveChannels(s, func() time.Time { return now })
	sess := proto.Session{SessionID: "s1", MachineID: "server", Status: proto.StatusDone,
		WokeByTask: len(continuation) > 0 && continuation[0].Wake}
	for range background {
		sess.Background = append(sess.Background, proto.BackgroundTask{ID: "background-work", Kind: "shell"})
	}
	f.setSessions("server", sess)
	r := &channel.Run{ID: "examplechat_m9", Channel: "examplechat", MachineID: "server", SessionID: "s1", ReplyTo: "m9",
		Base: 2, Started: now.Add(-time.Minute), Held: true}
	s.channels().Start(r, nil)
	return s, sent, r
}

func assertHeldRunFinishedQuietly(t *testing.T, s *Service, sent *[]map[string]any) {
	t.Helper()
	if len(*sent) != 0 {
		t.Errorf("an unrelated user turn sent its answer to the original channel: %v", *sent)
	}
	if runs := s.channels().Runs("examplechat"); len(runs) != 0 {
		t.Errorf("the unrelated turn left %d held runs, want the run removed so it cannot claim later turns: %+v", len(runs), runs)
	}
}

// An unnamed held run must not treat an ordinary user turn from the app (or an older client without a client_msg_id)
// as its background continuation, even though other background work is still running.
func TestCheckChannelRunHeldIgnoresUnrelatedUserTurn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		clientMsgID string
	}{
		{name: "Persona app", clientMsgID: "3f2a9c1e-1111-4222-8333-444455556666"},
		{name: "no client message id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sent, r := heldRunHub(t, []proto.Item{
				{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "an unrelated question from another surface", ClientMsgID: tc.clientMsgID},
				{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "the unrelated private answer"},
			}, 1)
			s.checkChannelRun(r.ID)
			assertHeldRunFinishedQuietly(t, s, sent)
		})
	}
}

// Restoration preserves the same unnamed Held shape; the unrelated-turn guard applies after that JSON round-trip too.
func TestCheckChannelRunRestoredHeldIgnoresUnrelatedUserTurn(t *testing.T) {
	s, sent, r := heldRunHub(t, []proto.Item{
		{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "an unrelated question after a restart"},
		{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "the unrelated private answer"},
	}, 1)
	keepRuns(s, s.channels().Now, r)
	restored, _ := s.channels().Run(r.ID)
	if !restored.Held || restored.Base != 2 {
		t.Fatalf("the persisted run did not restore as held: %+v", restored)
	}
	logged := logCounter(s)
	s.checkChannelRun(restored.ID)
	assertHeldRunFinishedQuietly(t, s, sent)
	if logged("an ordinary user turn took over the conversation it waited on: ended with nothing more sent") != 1 {
		t.Error("the end that sends nothing left no log line (#31323)")
	}
}

// A real task notification is a wake notice, not user text. Its continuation is still read and answered: final when
// no background work remains, or sent with the background note and held again when more work remains.
func TestCheckChannelRunHeldAnswersBackgroundContinuation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		background int
	}{
		{name: "final"},
		{name: "still held", background: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sent, r := heldRunHub(t, []proto.Item{
				{ID: "n3", Seq: 3, Role: "user", Kind: proto.KindNotice, Text: "Background command finished", Wake: true,
					Task: &proto.TaskNote{Kind: "shell", TaskID: "background-work", ToolUseID: "call-1", Status: "completed"}},
				{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "the background continuation answer"},
			}, tc.background)
			s.checkChannelRun(r.ID)
			if len(*sent) != 1 {
				t.Fatalf("got %d channel sends, want the continuation answer: %v", len(*sent), *sent)
			}
			wantText := "the background continuation answer"
			if tc.background > 0 {
				wantText += "\n\n" + i18n.T("", "channel-turns.background", i18n.Args{"count": tc.background})
			}
			if text, _ := (*sent)[0]["text"].(string); text != wantText || (*sent)[0]["reply_to"] != "m9" {
				t.Fatalf("continuation send = %v, want text %q replying to m9", (*sent)[0], wantText)
			}
			runs := s.channels().Runs("examplechat")
			if tc.background == 0 {
				if len(runs) != 0 {
					t.Fatalf("final continuation left runs behind: %+v", runs)
				}
			} else if len(runs) != 1 || !runs[0].Held || runs[0].Base != 4 {
				t.Fatalf("continuation with background work was not held from the new answer: %+v", runs)
			}
		})
	}
}

// A genuine continuation followed by another user turn before one check must not supply the later private answer.
func TestCheckChannelRunHeldIgnoresUserTurnAfterWake(t *testing.T) {
	s, sent, r := heldRunHub(t, []proto.Item{
		{ID: "n3", Seq: 3, Role: "user", Kind: proto.KindNotice, Text: "Background command finished", Wake: true,
			Task: &proto.TaskNote{Kind: "shell", TaskID: "background-work", Status: "completed"}},
		{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "the background continuation answer"},
		{ID: "u5", Seq: 5, Role: "user", Kind: proto.KindText, Text: "an unrelated private question"},
		{ID: "a6", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "the unrelated private answer"},
	}, 1)
	s.checkChannelRun(r.ID)
	assertHeldRunFinishedQuietly(t, s, sent)
}

// The unrelated user item remains decisive even when a long turn pushes it out of ReadTurn's retained item buffer.
func TestCheckChannelRunHeldIgnoresUserTurnBeyondReadBuffer(t *testing.T) {
	items := []proto.Item{{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "an unrelated private question"}}
	for seq := 4; seq <= 1005; seq++ {
		items = append(items, proto.Item{Seq: seq, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash"})
	}
	items = append(items, proto.Item{ID: "a1006", Seq: 1006, Role: "assistant", Kind: proto.KindText, Text: "the unrelated private answer"})
	s, sent, r := heldRunHub(t, items, 1, 2000)
	s.checkChannelRun(r.ID)
	assertHeldRunFinishedQuietly(t, s, sent)
}

// Preparing an owner's own send ends the held run before any live progress can belong to that new turn. The manager's
// own answer-again message takes the other path and leaves the run waiting.
func TestSendParamsEndsHeldRunBeforeOwnerSend(t *testing.T) {
	s, sent, r := heldRunHub(t, nil, 1)
	_, err := s.SendParams(context.Background(), SendParams{MachineID: r.MachineID, SessionID: r.SessionID,
		Params: map[string]any{"text": "an unrelated owner question"}})
	if err != nil {
		t.Fatal(err)
	}
	assertHeldRunFinishedQuietly(t, s, sent)

	s, _, r = heldRunHub(t, nil, 1)
	_, err = s.messageParams(context.Background(), SendParams{MachineID: r.MachineID, SessionID: r.SessionID,
		Params: map[string]any{"text": "write out this turn's answer"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if runs := s.channels().Runs("examplechat"); len(runs) != 1 || !runs[0].Held {
		t.Fatalf("the manager's own message ended its held run: %+v", runs)
	}
}

// Tool-result images use the user role but belong to the background continuation. Both live
// session.items and polling (including restored held state) must retain and route its answer.
func TestHeldToolImageContinuation(t *testing.T) {
	for _, mode := range []string{"poll", "live", "restored live"} {
		for _, background := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/background=%d", mode, background), func(t *testing.T) {
				items := []proto.Item{
					{ID: "n3", Seq: 3, Role: "user", Kind: proto.KindNotice, Wake: true, Text: "Background command finished"},
					{ID: "t4", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "read-1", ToolName: "Read"},
					{ID: "i5", Seq: 5, Role: "user", Kind: proto.KindImage, ToolUseID: "read-1"},
					{ID: "a6", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "The screenshot confirms the result."},
				}
				s, sent, r := heldRunHub(t, items, background, 1)
				if mode == "restored live" {
					keepRuns(s, s.channels().Now, r)
				}
				if mode != "poll" {
					s.SessionItems(context.Background(), SessionItems{MachineID: r.MachineID, SessionID: r.SessionID, Items: items[:3]})
					if runs := s.channels().Runs("examplechat"); len(runs) != 1 || !runs[0].Held {
						t.Fatalf("tool image ended the live held run: %+v", runs)
					}
				}
				s.checkChannelRun(r.ID)
				if len(*sent) != 1 {
					t.Fatalf("sends = %v, want one continuation answer", *sent)
				}
				want := "The screenshot confirms the result."
				if background > 0 {
					want += "\n\n" + i18n.T("", "channel-turns.background", i18n.Args{"count": background})
				}
				if (*sent)[0]["text"] != want || (*sent)[0]["reply_to"] != "m9" {
					t.Fatalf("continuation routed incorrectly: %v", *sent)
				}
				runs := s.channels().Runs("examplechat")
				if background == 0 && len(runs) != 0 || background > 0 && (len(runs) != 1 || !runs[0].Held || runs[0].Base != 6) {
					t.Fatalf("unexpected final/held state: %+v", runs)
				}
				s.checkChannelRun(r.ID)
				if len(*sent) != 1 {
					t.Fatalf("repeated check duplicated answer: %v", *sent)
				}
			})
		}
	}
}

func TestHeldToolImageThenLiveOwnerInput(t *testing.T) {
	for _, kind := range []string{proto.KindText, proto.KindImage} {
		t.Run(kind, func(t *testing.T) {
			s, sent, r := heldRunHub(t, nil, 1)
			s.SessionItems(context.Background(), SessionItems{MachineID: r.MachineID, SessionID: r.SessionID, Items: []proto.Item{
				{ID: "i3", Seq: 3, Role: "user", Kind: proto.KindImage, ToolUseID: "read-1"},
				{ID: "u4", Seq: 4, Role: "user", Kind: kind, Text: "An unrelated question"},
				{ID: "a5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "A private answer."},
			}})
			assertHeldRunFinishedQuietly(t, s, sent)
		})
	}
}

// A repeated live image notification can race the polling completion. It must neither
// supersede the run nor produce another final answer.
func TestHeldToolImageConcurrentCompletion(t *testing.T) {
	items := []proto.Item{
		{ID: "i3", Seq: 3, Role: "user", Kind: proto.KindImage, ToolUseID: "read-1"},
		{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "The screenshot confirms the result."},
	}
	s, sent, r := heldRunHub(t, items, 0)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			<-start
			s.SessionItems(context.Background(), SessionItems{MachineID: r.MachineID, SessionID: r.SessionID, Items: items[:1]})
		})
		wg.Go(func() { <-start; s.checkChannelRun(r.ID) })
	}
	close(start)
	wg.Wait()
	if len(*sent) != 1 || (*sent)[0]["text"] != "The screenshot confirms the result." || (*sent)[0]["reply_to"] != "m9" {
		t.Fatalf("concurrent completion sent %v, want one routed answer", *sent)
	}
	if runs := s.channels().Runs("examplechat"); len(runs) != 0 {
		t.Fatalf("completed run retained: %+v", runs)
	}
}

func TestHeldToolImageAnswerRetriesFailedDelivery(t *testing.T) {
	s, sent, r := heldRunHub(t, []proto.Item{
		{ID: "i3", Seq: 3, Role: "user", Kind: proto.KindImage, ToolUseID: "read-1"},
		{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "The screenshot confirms the result."},
	}, 0)
	f := s.hub.(*pagedHub).Hub.(*fakeHub)
	attempts := 0
	f.answerApp(AppChannels, ChannelsSend, func(p json.RawMessage) (any, error) {
		attempts++
		if attempts == 1 {
			return nil, fmt.Errorf("synthetic send failure")
		}
		var m map[string]any
		if err := json.Unmarshal(p, &m); err != nil {
			return nil, err
		}
		*sent = append(*sent, m)
		return map[string]any{}, nil
	})
	s.checkChannelRun(r.ID)
	if len(*sent) != 0 || len(s.channels().Runs("examplechat")) != 1 {
		t.Fatalf("failed delivery lost the held run or sent an answer: %v", *sent)
	}
	s.checkChannelRun(r.ID)
	s.checkChannelRun(r.ID)
	if attempts != 2 || len(*sent) != 1 || (*sent)[0]["text"] != "The screenshot confirms the result." || (*sent)[0]["reply_to"] != "m9" {
		t.Fatalf("delivery retries = %d attempts, sent %v", attempts, *sent)
	}
	if runs := s.channels().Runs("examplechat"); len(runs) != 0 {
		t.Fatalf("delivered run retained: %+v", runs)
	}
}

func TestChannelReceiptSurvivesRestart(t *testing.T) {
	needsLarkLayer(t)
	s, f, r, posts := newCardHub(t)
	r.MsgIDs = []string{channel.ClientMsgID(channel.Feishu, r.ReplyTo)}
	r.Started = time.Now().Add(-16 * time.Minute)
	r.Seen = true
	keepRuns(s, time.Now, r)
	f.setSessions("server", proto.Session{MachineID: r.MachineID, SessionID: r.SessionID, Status: proto.StatusIdle})
	s.checkChannelRun(r.ID)
	s = newServiceOn(t, f, s.store())
	runs := s.channels().Runs(channel.Feishu)
	if len(runs) != 1 || !runs[0].ReceiptPending || runs[0].Ext["card"] != r.Ext["card"] {
		t.Fatalf("lost pending receipt across restart: %+v", runs)
	}
	keepRuns(s, time.Now, &runs[0])
	if v := s.ixRoute(t.Context(), proto.Interaction{MachineID: r.MachineID, SessionID: r.SessionID}); v.Driven || v.Private != nil {
		t.Fatal("a passive receipt watch captured a new approval")
	}
	next := &channel.Run{ID: "next", Channel: r.Channel, MachineID: r.MachineID, SessionID: r.SessionID, MsgIDs: []string{"next"}}
	s.channels().Start(next, nil)
	if !runWaits(s, r.ID) || len(s.channels().Runs(r.Channel)) != 2 {
		t.Fatal("a later send took ownership of an uncertain request")
	}
	keepRuns(s, time.Now, &runs[0])
	f.setItems(proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: r.MsgIDs[0]}, proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "restored answer"})
	s.checkChannelRun(r.ID)
	s.checkChannelRun(r.ID)
	if len(*posts) != 2 || (*posts)[0]["reply_to"] != r.ReplyTo || (*posts)[0]["uuid"] == "" ||
		!strings.Contains((*posts)[0]["card"].(string), "restored answer") || (*posts)[1]["message_id"] != r.Ext["card"] ||
		len(s.channels().Runs(r.Channel)) != 0 || sendOnceText(f) != "" {
		t.Fatalf("restored delivery: %v", *posts)
	}
}

type liveLookupHub struct {
	Hub
	mu                         sync.Mutex
	cachedHistory, liveHistory string
	cachedItems, liveItems     []proto.Item
	liveErr                    error
	liveCalls                  int
}

func (h *liveLookupHub) deviceCall(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	if p.Method != DeviceSessionItems {
		return h.Hub.DeviceCall(ctx, p)
	}
	var a struct{ After *int `json:"after_seq"` }
	_ = json.Unmarshal(p.Params, &a)
	h.mu.Lock()
	defer h.mu.Unlock()
	items, history := h.cachedItems, h.cachedHistory
	if histguard.LiveRead(ctx) {
		h.liveCalls++
		if h.liveErr != nil {
			return nil, h.liveErr
		}
		items, history = h.liveItems, h.liveHistory
	}
	after, toSeq := 0, 0
	if a.After != nil {
		after = *a.After
	}
	var page []proto.Item
	for _, it := range items {
		toSeq = max(toSeq, it.Seq)
		if it.Seq > after {
			page = append(page, it)
		}
	}
	return json.Marshal(map[string]any{"items": page, "more_after": false, "to_seq": toSeq, "history": history})
}

func newLiveLookupService(t *testing.T, lh *liveLookupHub, now *time.Time) (*Service, *fakeHub, *[]map[string]any, *channel.Run) {
	t.Helper()
	f := lh.Hub.(*fakeHub)
	sent := exampleChannelSink(f, 500)
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: lh.deviceCall}, Store: func() Store { return st }, Logf: testLogf(t)}))
	driveChannels(s, func() time.Time { return *now })
	r := &channel.Run{ID: "examplechat_m1", Channel: "examplechat", MachineID: "server", SessionID: "s1", ReplyTo: "m1",
		Base: 2, MsgIDs: []string{"examplechat-m1"}, Probe: "check status", Started: now.Add(-time.Minute), Seen: true}
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Status: proto.StatusDone})
	return s, f, sent, r
}

func TestCheckChannelRunLiveLookupFallback(t *testing.T) {
	for _, tc := range []struct {
		name, baseHistory, liveHistory string
		base                           int
	}{
		{"same generation", "gen1", "gen1", 2},
		{"history changed", "gen1", "gen2", 14},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			lh := &liveLookupHub{
				Hub: newFakeHub().withMachine(), cachedHistory: tc.baseHistory, liveHistory: tc.liveHistory,
				cachedItems: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "earlier"}},
				liveItems: []proto.Item{
					{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "check status", ClientMsgID: "examplechat-m1"},
					{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "live completed answer"},
				},
			}
			s, _, sent, r := newLiveLookupService(t, lh, &now)
			r.Base, r.BaseHistory = tc.base, tc.baseHistory
			s.channels().Start(r, nil)
			s.checkChannelRun(r.ID)
			s.checkChannelRun(r.ID)
			if len(*sent) != 1 || (*sent)[0]["text"] != "live completed answer" || lh.liveCalls == 0 || len(s.channels().Runs("examplechat")) != 0 {
				t.Fatalf("sent=%v liveCalls=%d runs=%+v", *sent, lh.liveCalls, s.channels().Runs("examplechat"))
			}
		})
	}
}

func TestCheckChannelReceiptLiveLookupFallback(t *testing.T) {
	needsLarkLayer(t)
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	s, f, r, posts := newCardHub(t)
	r.MsgIDs, r.Probe, r.Base, r.BaseHistory = []string{channel.ClientMsgID(channel.Feishu, r.ReplyTo)}, "check status", 2, "gen1"
	r.Started, r.Seen, r.ReceiptPending = now.Add(-channel.RunMost-time.Second), true, true
	lh := &liveLookupHub{
		Hub: f, cachedHistory: "gen1", liveHistory: "gen2",
		cachedItems: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "old"}},
		liveItems: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check status", ClientMsgID: r.MsgIDs[0]},
			{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "live receipt answer"},
			{ID: "d3", Seq: 3, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "u1", DurationMS: 120}},
		},
	}
	s.hub = &hubOver{Hub: f, deviceCall: lh.deviceCall}
	driveChannels(s, func() time.Time { return now })
	f.setSessions("server", proto.Session{MachineID: r.MachineID, SessionID: r.SessionID, Status: proto.StatusDone})
	keepRuns(s, func() time.Time { return now }, r)
	s.checkChannelRun(r.ID)
	s.checkChannelRun(r.ID)
	if len(*posts) != 2 || !strings.Contains((*posts)[0]["card"].(string), "live receipt answer") ||
		(*posts)[1]["message_id"] != r.Ext["card"] || lh.liveCalls == 0 || len(s.channels().Runs(r.Channel)) != 0 {
		t.Fatalf("posts=%v liveCalls=%d runs=%+v", *posts, lh.liveCalls, s.channels().Runs(r.Channel))
	}
}

func TestCheckChannelRunLiveLookupQueuedAndGuards(t *testing.T) {
	t.Run("queued then completed", func(t *testing.T) {
		now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		lh := &liveLookupHub{Hub: newFakeHub().withMachine(), cachedHistory: "gen1", liveHistory: "gen1"}
		s, _, sent, r := newLiveLookupService(t, lh, &now)
		s.channels().Start(r, nil)
		s.checkChannelRun(r.ID)
		if len(*sent) != 0 || len(s.channels().Runs("examplechat")) != 1 {
			t.Fatalf("queued run ended early: %v", *sent)
		}
		now = now.Add(15 * time.Second)
		lh.mu.Lock()
		lh.liveItems = []proto.Item{
			{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "check status", ClientMsgID: "examplechat-m1"},
			{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "queued live reply"},
		}
		lh.mu.Unlock()
		s.checkChannelRun(r.ID)
		if len(*sent) != 1 || (*sent)[0]["text"] != "queued live reply" {
			t.Fatalf("sent=%v", *sent)
		}
	})
	t.Run("exact msgID only", func(t *testing.T) {
		for _, cid := range []string{"examplechat-other", ""} {
			now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			lh := &liveLookupHub{Hub: newFakeHub().withMachine(), liveItems: []proto.Item{
				{ID: "u3", Seq: 3, TS: now, Role: "user", Kind: proto.KindText, Text: "check status", ClientMsgID: cid},
				{ID: "a4", Seq: 4, TS: now, Role: "assistant", Kind: proto.KindText, Text: "wrong reply"},
			}}
			s, _, sent, r := newLiveLookupService(t, lh, &now)
			s.channels().Start(r, nil)
			s.checkChannelRun(r.ID)
			if len(*sent) != 0 || lh.liveCalls == 0 {
				t.Fatalf("cid=%q sent=%v liveCalls=%d", cid, *sent, lh.liveCalls)
			}
		}
	})
	t.Run("offline skips live", func(t *testing.T) {
		now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		lh := &liveLookupHub{Hub: newFakeHub().withMachine(), liveItems: []proto.Item{
			{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "check status", ClientMsgID: "examplechat-m1"},
			{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "live reply"},
		}}
		s, f, sent, r := newLiveLookupService(t, lh, &now)
		r.Started = now.Add(-2 * channel.OfflineGrace)
		f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Status: proto.StatusOffline})
		s.channels().Start(r, nil)
		s.checkChannelRun(r.ID)
		if lh.liveCalls != 0 || len(*sent) != 0 {
			t.Fatalf("offline liveCalls=%d sent=%v", lh.liveCalls, *sent)
		}
	})
	t.Run("transient live error retries", func(t *testing.T) {
		for _, receipt := range []bool{false, true} {
			now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			lh := &liveLookupHub{Hub: newFakeHub().withMachine(), liveErr: fmt.Errorf("temporary rpc error"), liveItems: []proto.Item{
				{ID: "u3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "check status", ClientMsgID: "examplechat-m1"},
				{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "recovered"},
				{ID: "d5", Seq: 5, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "u3", DurationMS: 100}},
			}}
			s, _, sent, r := newLiveLookupService(t, lh, &now)
			r.Started, r.ReceiptPending = now.Add(-channel.RunMost-time.Second), receipt
			s.channels().Start(r, nil)
			s.checkChannelRun(r.ID)
			if len(*sent) != 0 || len(s.channels().Runs("examplechat")) != 1 || s.channels().Runs("examplechat")[0].ReceiptPending != receipt {
				t.Fatalf("receipt=%v premature end: sent=%v runs=%+v", receipt, *sent, s.channels().Runs("examplechat"))
			}
			lh.mu.Lock()
			lh.liveErr = nil
			lh.mu.Unlock()
			now = now.Add(15 * time.Second)
			s.checkChannelRun(r.ID)
			if len(*sent) != 1 || (*sent)[0]["text"] != "recovered" {
				t.Fatalf("receipt=%v after recovery sent=%v", receipt, *sent)
			}
		}
	})
}
