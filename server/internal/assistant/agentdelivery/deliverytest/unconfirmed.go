package deliverytest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const acceptanceKey = "assistant.acceptance"

// unconfirmed is an owner's answer its Agent's computer took and nobody has seen arrive.
type unconfirmed struct {
	Handback
	t        *testing.T
	database *db.DB
	sends    atomic.Int32
	key      atomic.Value // the answer's client message id
	text     atomic.Value // the answer as it was sent
	seen     atomic.Bool
}

func (u *unconfirmed) row(status string, queued bool) proto.Session {
	row := proto.Session{MachineID: u.Machine, SessionID: u.Session, Status: status, State: status, UpdatedAt: time.Now()}
	if queued {
		row.Queued = []string{"an earlier message", u.text.Load().(string)}
	}
	return row
}

func (u *unconfirmed) busy() proto.Session   { return u.row(proto.StatusWorking, true) }
func (u *unconfirmed) atRest() proto.Session { return u.row(proto.StatusIdle, false) }

// sweep is one minute's look with the Agent's computer listing row.
func (u *unconfirmed) sweep(row proto.Session) {
	u.List(row)
	u.Replay()
}

// later moves the answers' clocks back by d and starts the manager again.
func (u *unconfirmed) later(d time.Duration) {
	u.t.Helper()
	var asks map[string]map[string]any
	if ok, err := u.database.Setting(u.t.Context(), acceptanceKey, &asks); !ok || err != nil {
		u.t.Fatalf("read the asks: %v", err)
	}
	moved := 0
	shift := func(receipt any) {
		r, _ := receipt.(map[string]any)
		wait, _ := r["wait"].(map[string]any)
		for _, k := range []string{"since", "out_since", "rest_since"} {
			if at, err := time.Parse(time.RFC3339Nano, str(wait[k])); err == nil {
				wait[k], moved = at.Add(-d).Format(time.RFC3339Nano), moved+1
			}
		}
	}
	shift(asks[u.Task]["answer_receipt"])
	left, _ := asks[u.Task]["unsettled_answers"].([]any)
	for _, r := range left {
		shift(r)
	}
	if moved == 0 {
		u.t.Fatalf("no answer keeps the time it was sent: %v", asks[u.Task])
	}
	if err := u.database.PutSetting(u.t.Context(), acceptanceKey, asks); err != nil {
		u.t.Fatal(err)
	}
	u.Restart()
}

func str(v any) string { s, _ := v.(string); return s }

func (u *unconfirmed) handoff(suffix string) (signal, bool) {
	g, ok := readPending(u.t, u.database)[u.Task+"|idle@undelivered|"+u.AskedAt.UTC().Format(time.RFC3339Nano)+suffix]
	return g, ok
}

func (u *unconfirmed) says(key string) {
	u.t.Helper()
	if want := i18n.T(i18n.En, "assistant-reports."+key, i18n.Args{"option": u.Choice}); u.Note() != want {
		u.t.Fatalf("the card says %q, want %q", u.Note(), want)
	}
}

func (u *unconfirmed) waits(why string) {
	u.t.Helper()
	if r := u.Receipt(); r == nil || r.Delivery != "pending" {
		u.t.Fatalf("%s: the answer no longer waits: %+v", why, r)
	}
	if g, ok := u.handoff(""); ok {
		u.t.Fatalf("%s: the supervisor has the answer already: %+v", why, g)
	}
}

func (u *unconfirmed) handed(reason string) {
	u.t.Helper()
	u.handedAs("decision_not_confirmed", reason)
}

func (u *unconfirmed) handedAs(text, reason string) {
	u.t.Helper()
	g, ok := u.handoff("")
	want := i18n.T(i18n.Default, "assistant-reports."+text, i18n.Args{"decision": u.Choice,
		"error": i18n.T(i18n.Default, "assistant-reports."+reason)})
	if !ok || !g.Handoff || g.Detail != want {
		u.t.Fatalf("the supervisor was given %+v (%v), want %q", g, ok, want)
	}
	if n := u.sends.Load(); n > 1 {
		u.t.Fatalf("the answer went %d times", n)
	}
}

// told is how often the supervisor's messages so far say text.
func (u *unconfirmed) told(text string) int {
	n := 0
	for _, send := range u.Sent() {
		n += strings.Count(str(send["text"]), text)
	}
	return n
}

// Swept waits until the sweep that was just started has ended its look at the answer key names.
func Swept(t testing.TB, wait func(testing.TB, string, func() bool), sends *agentdelivery.SendBook, key string) {
	t.Helper()
	wait(t, "the sweep to end", func() bool { return sends.Begin(key) })
	sends.End(key)
}

// prepare asks the decision with an Agent's computer that takes the answer (sendErr nil: into its queue).
func prepare(t *testing.T, open func(testing.TB) *db.DB, setup func(*testing.T, *db.DB, platform.Store, proto.StopCause) Handback, sendErr error) *unconfirmed {
	t.Helper()
	t.Setenv("PERSONA_RELAY_ROW_WRITES", "0")
	database := open(t)
	u := &unconfirmed{Handback: setup(t, database, database, ""), t: t, database: database}
	for _, method := range []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen} {
		u.OnNode(method, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				ID   string `json:"client_msg_id"`
				Text string `json:"text"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			u.sends.Add(1)
			u.key.Store(p.ID)
			u.text.Store(p.Text)
			return proto.SessionSendReceipt{OK: true, Queued: true}, sendErr
		})
	}
	u.OnNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		if u.seen.Load() {
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		}
		return proto.SessionEchoStatus{State: proto.EchoUnknown}, nil
	})
	return u
}

// CheckUnconfirmed follows an answer nobody can confirm: a busy Agent keeps it queued, an idle one has not taken it,
// it leaves the queue, and a newer round takes its card's place. In each case the supervisor gets it once, it is
// never sent again, and what the card says follows.
func CheckUnconfirmed(t *testing.T, open func(testing.TB) *db.DB,
	setup func(*testing.T, *db.DB, platform.Store, proto.StopCause) Handback) {
	t.Helper()
	start := func(t *testing.T, sendErr error) *unconfirmed { // nil: the Agent's computer queued it
		t.Helper()
		u := prepare(t, open, setup, sendErr)
		if out := u.Accept(); out.Code != http.StatusAccepted {
			t.Fatalf("answer: HTTP %d %s", out.Code, out.Body)
		}
		return u
	}

	t.Run("busy", func(t *testing.T) {
		u := start(t, nil)
		u.says("decision_chosen_queued")
		u.sweep(u.busy())
		u.later(time.Hour + 58*time.Minute)
		u.sweep(u.busy())
		u.waits("within two hours")
		u.says("decision_chosen_queued")
		u.later(3 * time.Minute)
		u.sweep(u.busy())
		u.handed("answer_not_seen")
		u.says("decision_chosen_for_supervisor")
		u.sweep(u.busy())
		u.handed("answer_not_seen")
		// It shows up after all, before the supervisor was told: nothing is left to say.
		u.seen.Store(true)
		u.sweep(u.busy())
		u.says("decision_chosen_noted")
		if g, ok := u.handoff(""); ok || u.Receipt().Delivery != "sent" {
			t.Fatalf("still handed over: %+v %+v", g, u.Receipt())
		}
	})

	t.Run("at_rest", func(t *testing.T) {
		u := start(t, context.DeadlineExceeded)
		u.says("decision_chosen_pending_delivery")
		u.sweep(u.atRest())
		u.later(28 * time.Minute)
		u.sweep(u.atRest())
		u.waits("within half an hour")
		u.says("decision_chosen_pending_delivery")
		u.later(3 * time.Minute)
		u.sweep(u.row(proto.StatusWorking, false)) // it works again: up to two hours
		u.waits("a busy Agent")
		u.sweep(u.atRest())
		u.waits("the first look at an Agent at rest")
		u.later(3 * time.Minute)
		u.sweep(u.atRest())
		u.handed("answer_not_seen")
		u.Wake()
		u.sweep(u.atRest())
		u.Wake()
		if n := u.told(u.Choice); n != 1 {
			t.Fatalf("the supervisor was told %d times", n)
		}
		u.seen.Store(true)
		for range 2 {
			u.sweep(u.atRest())
			u.Wake()
		}
		u.says("decision_chosen_noted")
		arrived := i18n.T(i18n.Default, "assistant-reports.decision_arrived_late", i18n.Args{"decision": u.Choice})
		if n := u.told(arrived); n != 1 || u.told(u.Choice) != 2 {
			t.Fatalf("the supervisor heard %d times that it arrived: %v", n, u.Sent())
		}
	})

	for name, tc := range map[string]struct {
		row          func(*unconfirmed) proto.Session
		text, reason string
	}{
		"taken_out": {func(u *unconfirmed) proto.Session { return u.row(proto.StatusWorking, false) }, "decision_not_confirmed", "answer_left_queue"},
		"withdrawn": {func(u *unconfirmed) proto.Session {
			row := u.row(proto.StatusWorking, false)
			row.Hierarchy = &proto.SessionHierarchy{WithdrawnQueuedIDs: []wireids.ClientMsgID{wireids.ClientMsgID(u.key.Load().(string))}}
			return row
		}, "decision_not_confirmed", "answer_left_queue"},
		"runtime_restart": {func(u *unconfirmed) proto.Session { return u.row(proto.StatusIdle, true) }, "decision_parked", "answer_parked"},
		"held_for_review": {func(u *unconfirmed) proto.Session {
			row := u.busy()
			row.Hierarchy = &proto.SessionHierarchy{QueuedUnconfirmed: []int{1}}
			return row
		}, "decision_held", "answer_held"},
	} {
		t.Run("left_queue/"+name, func(t *testing.T) {
			u := start(t, nil)
			if name != "withdrawn" { // a sweep may find that one gone at its first look
				u.sweep(u.busy())
			}
			u.sweep(tc.row(u))
			u.waits("between the queue and the conversation")
			u.says("decision_chosen_pending_delivery")
			u.later(3 * time.Minute)
			u.sweep(tc.row(u))
			u.handedAs(tc.text, tc.reason)
		})
	}

	for _, arrives := range []bool{false, true} {
		t.Run(map[bool]string{false: "replaced", true: "replaced_then_seen"}[arrives], func(t *testing.T) {
			u := start(t, nil)
			u.sweep(u.busy())
			u.AskAgain()
			if r := u.Receipt(); r != nil {
				t.Fatalf("the newer round has the old answer: %+v", r)
			}
			u.sweep(u.busy())
			if g, ok := u.handoff(""); ok {
				t.Fatalf("handed over while the Agent has it queued: %+v", g)
			}
			u.seen.Store(arrives)
			if arrives {
				u.sweep(u.busy())
				u.seen.Store(false)
			} else {
				u.later(3 * time.Hour)
				u.sweep(u.busy())
				u.handed("answer_not_seen")
				u.seen.Store(true)
				u.sweep(u.busy())
			}
			u.Restart()
			u.sweep(u.atRest())
			if g, ok := u.handoff(""); ok || u.sends.Load() != 1 {
				t.Fatalf("an answer that arrived is still handed over: %+v (%d sends)", g, u.sends.Load())
			}
		})
	}

	t.Run("never_sent_and_replaced", func(t *testing.T) {
		u := prepare(t, open, setup, nil)
		u.OnNode(assistantwire.DeviceSessionSend, func(string, json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: "dialog_open", Message: "a dialog is open"}
		})
		if out := u.Accept(); out.Code != http.StatusLocked || u.Receipt() == nil || u.Receipt().Delivery != "blocked" {
			t.Fatalf("a refused answer: HTTP %d %s %+v", out.Code, out.Body, u.Receipt())
		}
		u.AskAgain()
		u.sweep(u.atRest())
		if g, ok := u.handoff(""); !ok || !strings.Contains(g.Detail, u.Choice) {
			t.Fatalf("a refused answer ended with its round: %+v", g)
		}
	})

	t.Run("ended_by_the_supervisor", func(t *testing.T) {
		u := prepare(t, open, setup, nil)
		u.Relay()
		if r := u.Receipt(); r == nil || r.Delivery != agentdelivery.Verifying || u.sends.Load() != 1 {
			t.Fatalf("the relayed answer is not being confirmed: %+v (%d sends)", r, u.sends.Load())
		}
		u.sweep(u.busy())
		u.End()
		u.later(3 * time.Hour)
		u.sweep(u.atRest())
		if g, ok := u.handoff(""); ok {
			t.Fatalf("the supervisor was handed the round it ended: %+v", g)
		}
		if u.AskAgain(); u.Receipt() != nil {
			t.Fatalf("the ended round holds up the next one: %+v", u.Receipt())
		}
	})
}
