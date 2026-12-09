//go:build !assistant_shard || (assistant_channels_ext && assistant_conversation)

package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFeishuAnswerRechecksUnmatchedHistoryAtTheRuntime(t *testing.T) {
	needsLarkLayer(t)
	const (
		machine = "server"
		session = "c1"
		history = "source-history"
		rev     = 100
		probe   = "send the summary"
		reply   = "Here is the correct report."
	)
	requestID := channel.ClientMsgID(channel.Feishu, "om_m1")
	other := []proto.Item{
		{ID: "other-input", Seq: 3, Role: "user", Kind: proto.KindText, Text: probe, ClientMsgID: channel.ClientMsgID(channel.Feishu, "om_other")},
		{ID: "other-answer", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Another request's private answer."},
	}
	ours := []proto.Item{
		{ID: "our-input", Seq: 5, Role: "user", Kind: proto.KindText, Text: probe, ClientMsgID: requestID},
		{ID: "our-answer", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: reply},
	}
	untagged := []proto.Item{
		{ID: "untagged-input", Seq: 7, Role: "user", Kind: proto.KindText, Text: probe},
		{ID: "untagged-answer", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "An uncorrelated answer."},
	}
	for _, scenario := range []struct {
		name           string
		ready          bool
		fresh          bool
		queued         bool
		offline        bool
		liveFails      bool
		historyChanged bool
		wantReads      int
		wantCursors    []int
	}{
		{name: "complete turn missing from history", ready: true, wantReads: 1, wantCursors: []int{2}},
		{name: "complete turn already in history", ready: true, fresh: true},
		{name: "queued turn completes later", ready: true, queued: true, wantReads: 2, wantCursors: []int{2, 2}},
		{name: "no matching request in live history despite the same words", wantReads: 1, wantCursors: []int{2}},
		{name: "offline run keeps durable answer", ready: true, fresh: true, offline: true},
		{name: "temporary live read failure", ready: true, liveFails: true, wantReads: 2, wantCursors: []int{2}},
		{name: "live history replaced the cached generation", ready: true, historyChanged: true, wantReads: 2, wantCursors: []int{12, 0}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			now := time.Unix(1200, 0)
			fake, posts := feishuHub("ou_a", time.Unix(100, 0))
			fake.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
			fake.answerApp(AppFeishu, FeishuUnreact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
			status := proto.StatusDone
			if scenario.offline {
				status = proto.StatusOffline
			}
			fake.setSessions(machine, proto.Session{MachineID: machine, SessionID: session, Assistant: true, Rev: rev,
				Status: status, State: proto.StateIdle})
			live := &historyRuntime{history: history, offline: scenario.offline || scenario.liveFails, items: slices.Clone(other)}
			if scenario.ready && !scenario.queued {
				live.items = append(live.items, ours...)
				if scenario.offline {
					live.items = append(live.items, proto.Item{ID: "our-duration", Seq: 7, Role: "assistant",
						Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: ours[0].ID}})
				}
			}
			if !scenario.fresh && !scenario.queued {
				live.items = append(live.items, untagged...)
			}
			fake.answerNode(DeviceSessionItems, func(device string, raw json.RawMessage) (any, error) {
				var params historyParams
				if err := json.Unmarshal(raw, &params); err != nil {
					return nil, err
				}
				if device != machine || params.SessionID != session {
					t.Fatalf("read history of %s/%s, want %s/%s", device, params.SessionID, machine, session)
				}
				return live.page(device, raw)
			})

			base := 2
			cached := other
			if scenario.fresh {
				cached = live.items
			}
			if scenario.historyChanged {
				base = 12
				cached = slices.Clone(other)
				cached[0].Seq, cached[1].Seq = 13, 14
				live.history = "replacement-history"
			}
			store := newMemHistoryStore()
			if err := store.PutConversationPage(t.Context(), db.ConversationPage{MachineID: machine, SessionID: session,
				History: history, Revision: rev, ThroughSeq: cached[len(cached)-1].Seq, Tail: true, Items: cached}); err != nil {
				t.Fatal(err)
			}
			service := withSettings(t, fake, New(Options{Hub: fake, Store: func() Store { return store }, Logf: testLogf(t)}))
			run, _ := cotRun(service)
			run.Base, run.BaseHistory, run.Started = base, history, now.Add(-time.Minute-time.Second)
			if !scenario.ready {
				run.Started = now.Add(-channel.QueuedMost - time.Second)
			}
			run.MsgIDs, run.Probe = []string{requestID}, probe
			service.chans.now = func() time.Time { return now }
			feishuSink{service}.progress(t.Context(), run, time.Second, nil, "")
			if len(*posts) != 1 || (*posts)[0]["reply_to"] != run.ReplyTo {
				t.Fatalf("progress card did not reply to the original request: %v", *posts)
			}

			service.checkChannelRun(run.ID)
			if scenario.queued || scenario.liveFails {
				if len(*posts) != 1 {
					t.Fatalf("updated the card before reading the answer: %v", *posts)
				}
				if scenario.queued {
					live.items = append(live.items, ours...)
				}
				live.offline = false
				reads := live.reads
				now = now.Add(9 * time.Second)
				service.checkChannelRun(run.ID)
				if live.reads != reads || len(*posts) != 1 {
					t.Fatal("rechecked the live history before the existing poll interval")
				}
				now = now.Add(time.Second)
				service.checkChannelRun(run.ID)
			}
			service.SessionItems(t.Context(), SessionItems{MachineID: machine, SessionID: session, Items: live.items})
			service.checkChannelRun(run.ID)
			if len(*posts) != 2 {
				t.Fatalf("want one progress post and one final update, got %v", *posts)
			}
			card := lastCard(t, run, *posts)
			if strings.Contains(card, other[1].Text) || strings.Contains(card, untagged[1].Text) {
				t.Fatalf("card used a different request's answer: %s", card)
			}
			want := i18n.T(i18n.ZhHans, "assistant-channels_runs.not_delivered")
			if scenario.ready {
				want = reply
			}
			if !strings.Contains(card, want) {
				t.Fatalf("want %q on the card, got %s", want, card)
			}
			if left, _ := service.channelRunByID(run.ID); left != nil {
				t.Fatal("completed run can still claim another update")
			}
			if live.reads != scenario.wantReads || !slices.Equal(live.after, scenario.wantCursors) {
				t.Fatalf("got %d live history reads at %v, want %d at %v",
					live.reads, live.after, scenario.wantReads, scenario.wantCursors)
			}
		})
	}
}
