package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	rewoundChat = "main-conv"
	peerChat    = "peer-conv"
	refusedText = "the words the model refused"
)

// rewoundWorld is a supervising conversation and one that sends it messages, over the lives of several managers on one store.
type rewoundWorld struct {
	t   *testing.T
	st  *backlogStore
	hub *backlogHub
}

func newRewoundWorld(t *testing.T, tasks map[string]string) *rewoundWorld {
	st := newBacklogStore(false)
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": rewoundChat, "auto_supervision_mode": "all"})
	at := time.Now().UTC()
	for id, state := range tasks {
		st.todos = append(st.todos, db.TodoRow{ID: id, Title: "Title of " + id, Origin: rewoundChat, CreatedAt: at, UpdatedAt: at})
		st.supervision = append(st.supervision, db.TodoSupervisionRow{TodoID: id, Supervisor: rewoundChat, SupervisorSource: "plan", State: state, UpdatedAt: at})
	}
	return &rewoundWorld{t: t, st: st, hub: &backlogHub{transcript: map[string][]proto.Item{}, sessions: []proto.Session{
		{SessionID: rewoundChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main chat"},
		{SessionID: peerChat, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Peer"},
	}}}
}

// manager starts a manager, which knows the store alone.
func (w *rewoundWorld) manager() *assistant.Service {
	return assistant.New(assistant.Options{Hub: w.hub, Store: func() assistant.Store { return w.st }})
}

// live is the life of a manager: its first look at everything, and the message that comes of it.
func (w *rewoundWorld) live() { w.liveThrough(func(*assistant.Service) {}) }

func (w *rewoundWorld) liveThrough(then func(*assistant.Service)) {
	svc := w.manager()
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); svc.Run(ctx) }()
	w.idle(svc)
	then(svc)
	cancel()
	<-done
	svc.Close()
}

// deliver puts a message into a conversation.
func (w *rewoundWorld) deliver(to, from, tool string, signals ...map[string]any) {
	w.t.Helper()
	raw := ""
	if len(signals) > 0 {
		raw = mustMarshalSignals(w.t, signals)
	}
	svc := w.manager()
	if _, err := svc.QueueWake(w.t.Context(), to, from, "Peer", tool, "", refusedText, time.Now().UTC(), raw); err != nil {
		w.t.Fatal(err)
	}
	w.idle(svc)
	svc.Close()
}

// raise leaves signals as raised and not told yet, which the next manager tells.
func (w *rewoundWorld) raise(signals ...map[string]any) {
	relay := map[string]json.RawMessage{}
	_ = json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay)
	pending := map[string]any{}
	for _, g := range signals {
		id := g["Todo"].(string) + "|" + g["Kind"].(string)
		if g["Kind"] == "report" {
			id += ":" + g["Report"].(string)
		}
		pending[id] = g
	}
	relay["supervise_pending"], _ = json.Marshal(pending)
	w.st.seedSetting(relaySettingKey, relay)
}

func (w *rewoundWorld) idle(svc *assistant.Service) {
	for range 5 {
		svc.SessionsChanged(w.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: w.hub.sessions})
		time.Sleep(5 * time.Second) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
	}
}

// rewind takes everything out of a conversation and leaves what a rewind writes down before it reaches the computer.
func (w *rewoundWorld) rewind(conversation string) {
	w.hub.mu.Lock()
	items := w.hub.transcript[conversation]
	delete(w.hub.transcript, conversation)
	w.hub.mu.Unlock()
	var messages []map[string]any
	for _, it := range items {
		if src := prompts.ItemSource(it); src != nil {
			messages = append(messages, map[string]any{"id": prompts.RelayMessageID(it.Text), "from": src.ConversationID, "at": it.TS})
		}
	}
	w.st.seedSetting("assistant.rewinds", map[string]any{conversation: map[string]any{"machine": "server", "asked": time.Now().UTC().Add(-time.Minute), "messages": messages}})
}

func (w *rewoundWorld) unsettled() string {
	var all map[string]json.RawMessage
	_ = json.Unmarshal(w.st.rawSetting("assistant.rewinds"), &all)
	return string(all[rewoundChat])
}

func (w *rewoundWorld) sentSince(n int) (texts []string) {
	for _, s := range w.hub.snapshotSends()[n:] {
		texts = append(texts, s.Text)
	}
	return texts
}

func signalOf(todo, kind, report string) map[string]any {
	now := time.Now().UTC()
	return map[string]any{"Todo": todo, "Kind": kind, "Key": now.Format(time.RFC3339Nano), "At": now, "Report": report,
		"Detail": refusedText, "Ask": refusedText, "Evidence": []string{refusedText}}
}

// What a rewound supervision message told is told once more while it stands, by the manager that starts afterwards: the title, the signal
// and the link, and never its words. What was dealt with since is left out, and nothing comes a third time, until that message is
// rewound as well.
func TestARewoundSupervisionMessageIsToldOnceMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_question": "", "todo_blocked": "", "todo_owner": "needs_user", "todo_notice": "",
			"todo_closed": "", "todo_answered": "", "todo_reviewed": "pending_review", "todo_handoff": "", "todo_stopped": "", "todo_result": "pending_review",
			"todo_covered": "", "todo_target": ""})
		started := time.Now().UTC()
		w.st.todos[slices.IndexFunc(w.st.todos, func(r db.TodoRow) bool { return r.ID == "todo_target" })].DoneAt = &started
		covered := signalOf("todo_covered", "covered_by_done", "")
		covered["covered_by_done"] = map[string]any{"target_id": "todo_target"}
		// One that is compared by its key alone, and two whose turn is on the ledger as told, one of them with a result that was delivered.
		handoff, stopped, result := signalOf("todo_handoff", "idle", ""), signalOf("todo_stopped", "idle", ""), signalOf("todo_result", "review", "")
		reviewed := signalOf("todo_reviewed", "review", "")
		reviewed["Key"] = taskapp.OrdinaryReviewKey(w.st.supervision[0].UpdatedAt) // as the watch raises it
		result["Key"] = reviewed["Key"]
		handoff["Handoff"] = true
		at := time.Now().UTC()
		turn := func(kind string, g map[string]any, deferred map[string]any) map[string]any {
			return map[string]any{"machine": "server", "session": "worker", "state": "done", "work": g["At"], "at": at,
				"judged": map[string]any{"at": at, "deferred": deferred}, "signal": map[string]any{"kind": kind, "key": g["Key"]}}
		}
		w.st.seedSetting("assistant.task_turns", map[string]any{"since": at, "turns": map[string]any{"todo_stopped": turn("idle", stopped, nil),
			"todo_result": turn("review", result, map[string]any{"result_id": "r1", "released": true, "outcome": "delivered", "parent": rewoundChat})}})
		question := signalOf("todo_question", "report", "question")
		w.raise(question, signalOf("todo_blocked", "report", "blocked"), signalOf("todo_owner", "undecidable", ""),
			signalOf("todo_notice", "started", ""), signalOf("todo_closed", "report", "question"), signalOf("todo_answered", "report", "question"),
			reviewed, handoff, stopped, result, covered)
		w.live()
		told := w.sentSince(0)
		if len(told) != 1 || !strings.Contains(told[0], refusedText) || !strings.Contains(told[0], "todo_closed") || !strings.Contains(told[0], "todo_reviewed") {
			t.Fatalf("told at first: %q", told)
		}
		if kept := string(w.st.rawSetting("assistant.rewind_told:" + rewoundChat)); !strings.Contains(kept, "todo_question") || strings.Contains(kept, refusedText) {
			t.Fatalf("kept of it: %s", kept)
		}

		now := time.Now().UTC()
		for i := range w.st.todos {
			if w.st.todos[i].ID == "todo_closed" {
				w.st.todos[i].DoneAt = &now
			}
		}
		for i := range w.st.supervision {
			switch w.st.supervision[i].TodoID {
			case "todo_answered":
				w.st.supervision[i].FollowedUpAt = &now
			case "todo_reviewed":
				w.st.supervision[i].State = ""
			}
		}
		w.rewind(rewoundChat)
		w.live()
		again := w.sentSince(1)
		if len(again) != 1 || strings.Contains(again[0], refusedText) {
			t.Fatalf("told again: %q", again)
		}
		for id, want := range map[string]bool{"todo_question": true, "todo_blocked": true, "todo_owner": true, "todo_notice": true,
			"todo_handoff": true, "todo_stopped": true, "todo_result": true, "todo_covered": true, "todo_target": false, "todo_closed": false, "todo_answered": false, "todo_reviewed": false} {
			if strings.Contains(again[0], "Title of "+id) != want {
				t.Errorf("%s told again: %v, want %v\n%s", id, !want, want, again[0])
			}
		}
		if !strings.Contains(again[0], "signal=report") || !strings.Contains(again[0], "report=question") {
			t.Errorf("without the signal: %s", again[0])
		}
		if left := w.unsettled(); left != "" {
			t.Errorf("not settled: %s", left)
		}

		w.live()
		w.raise(question) // and the task's own watch says the same
		w.live()
		if more := w.sentSince(2); len(more) != 0 {
			t.Fatalf("told a third time: %q", more)
		}
		w.rewind(rewoundChat)
		w.live()
		if more := w.sentSince(2); len(more) != 1 || !strings.Contains(more[0], "Title of todo_question") {
			t.Fatalf("after another rewind: %q", more)
		}
	})
}

// A signal the task raised itself since is told by that alone, with its own words, whether it waits or was told by then. Only when that
// one is held back, because the message that is gone said the same, the rewound one is told.
func TestASignalRaisedAgainByItsTaskComesOnce(t *testing.T) {
	const next = "its next question"
	for name, words := range map[string]string{"it waits": next, "it was told": next, "it waits and says the same": refusedText} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newRewoundWorld(t, map[string]string{"todo_question": ""})
				w.raise(signalOf("todo_question", "report", "question"))
				w.live()
				newer := signalOf("todo_question", "report", "question")
				newer["Detail"] = words
				if name != "it was told" {
					w.rewind(rewoundChat)
					w.raise(newer)
				} else {
					first := w.hub.transcript[rewoundChat]
					w.hub.transcript[rewoundChat] = nil
					w.raise(newer)
					w.live()
					second := w.hub.transcript[rewoundChat]
					w.hub.transcript[rewoundChat] = first
					w.rewind(rewoundChat)
					w.hub.transcript[rewoundChat] = second
				}
				w.live()
				w.live()
				since := w.sentSince(1)
				if len(since) != 1 || !strings.Contains(since[0], "Title of todo_question") || strings.Contains(since[0], next) != (words == next) ||
					words != next && strings.Contains(since[0], refusedText) {
					t.Fatalf("told since: %q", since)
				}
			})
		})
	}
}

// The manager that told it raises it again as well, though it has it as told, and only once.
func TestARewoundSignalIsToldOnceMoreByTheSameManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, map[string]string{"todo_question": ""})
		w.raise(signalOf("todo_question", "report", "question"))
		w.liveThrough(func(svc *assistant.Service) {
			w.rewind(rewoundChat)
			w.idle(svc)
		})
		if told := w.sentSince(0); len(told) != 2 || strings.Contains(told[1], refusedText) || !strings.Contains(told[1], "Title of todo_question") {
			t.Fatalf("told: %q", told)
		}
	})
}

// The conversation that sent a message sees that it was rewound away with the next message it gets. It is not woken for that, and the
// message is not sent again.
func TestTheSenderOfARewoundMessageSeesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRewoundWorld(t, nil)
		w.deliver(rewoundChat, peerChat, "conversation_send")
		if sent := w.sentSince(0); len(sent) != 1 || !strings.Contains(sent[0], refusedText) {
			t.Fatalf("sent: %q", sent)
		}
		w.rewind(rewoundChat)
		w.live()
		if more := w.sentSince(1); len(more) != 0 {
			t.Fatalf("sent after the rewind: %q", more)
		}
		notices := func() (n int) {
			var relay struct {
				Later map[string][]struct{ Text string }
			}
			if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil {
				t.Fatal(err)
			}
			for _, m := range relay.Later[peerChat] {
				if strings.Contains(m.Text, "was rewound away there") && !strings.Contains(m.Text, refusedText) {
					n++
				}
			}
			return n
		}
		if notices() != 1 || w.unsettled() != "" {
			t.Fatalf("%d notices, not settled %q", notices(), w.unsettled())
		}
		w.live()
		if notices() != 1 {
			t.Fatalf("%d notices after a restart", notices())
		}
		w.deliver(peerChat, "another", "conversation_send")
		sends := w.hub.snapshotSends()
		if i := slices.IndexFunc(sends, func(s recordedSend) bool { return s.SessionID == peerChat }); len(sends) != 2 || i < 0 || !strings.Contains(sends[i].Text, "was rewound away there") {
			t.Fatalf("the sender's next message: %+v", sends)
		}
	})
}
