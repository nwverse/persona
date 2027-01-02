package relay

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
)

// nested is a signal of kind about todo that points to more, all of which spoil changes.
func nested(todo, kind string) supervisequeue.Signal {
	return supervisequeue.Signal{Todo: todo, Kind: kind, Key: "k", At: time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC),
		PendingPredecessors: []string{"before"}, Evidence: []string{"log"}, Cards: []prompts.SuperviseAsk{{ID: "ix"}},
		Decision: &prompts.SuperviseDecision{Question: "q", Options: []prompts.SuperviseOption{{Label: "a"}}},
		Inbox:    &prompts.SuperviseInbox{Item: "i", PRs: []string{"p"}},
		Outage:   &supervisequeue.Outage{Provider: "x", TurnKeys: []supervisequeue.OutageTurnKey{{Kind: "idle", Key: "t"}}}}
}

func garble(g supervisequeue.Signal) {
	for _, list := range [][]string{g.PendingPredecessors, g.Evidence} {
		for i := range list {
			list[i] = "spoiled"
		}
	}
	for i := range g.Cards {
		g.Cards[i].ID = "spoiled"
	}
	if g.Decision != nil {
		g.Decision.Question, g.Decision.Options[0].Label = "spoiled", "spoiled"
	}
	if g.Inbox != nil {
		g.Inbox.Item, g.Inbox.PRs[0] = "spoiled", "spoiled"
	}
	if g.Outage != nil {
		g.Outage.Provider, g.Outage.TurnKeys[0].Key = "spoiled", "spoiled"
	}
}

// Nobody who gave the ledger a signal, was asked about one or got one back can change what it has, whether the save went
// through or not.
func TestLedgerSignalsAreCopies(t *testing.T) {
	const reply = supervisequeue.SigAgentSendReplies
	kept := nested("kept", supervisequeue.SigReview)
	wait := nested("task", reply)
	wait.To = "main"
	told := nested("told", supervisequeue.SigReview)
	message := Message{Tool: SuperviseTool, Text: "digest", At: time.Now().UTC(), Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{told, nested("else", supervisequeue.SigReview)})}
	each := func(lists ...[]supervisequeue.Signal) {
		for _, list := range lists {
			for _, g := range list {
				garble(g)
			}
		}
	}
	all := func(tables ...map[string]supervisequeue.Signal) {
		for _, table := range tables {
			for _, g := range table {
				garble(g)
			}
		}
	}
	in := func(todo string) (supervisequeue.Signal, func()) {
		g := nested(todo, supervisequeue.SigReview)
		return g, func() { garble(g) }
	}
	for name, do := range map[string]func(t *testing.T, b *Ledger){
		"read": func(t *testing.T, b *Ledger) { v, _ := b.ReadSignals(t.Context()); all(v.Pending) },
		"queue": func(t *testing.T, b *Ledger) {
			g, garbleIn := in("kept")
			queued, _, _ := b.QueueSignal(t.Context(), g, nil, nil, nil, "")
			garbleIn()
			garble(queued)
		},
		"checkpoint": func(t *testing.T, b *Ledger) {
			g, garbleIn := in("kept")
			out, _ := b.CheckpointSignal(t.Context(), g, time.Now())
			garbleIn()
			garble(out)
		},
		"replace": func(t *testing.T, b *Ledger) {
			g, garbleIn := in("kept")
			b.ReplaceSignal(t.Context(), kept, g)
			b.ReplaceCurrent(t.Context(), map[string]supervisequeue.Signal{g.ID(): g})
			garbleIn()
		},
		"regather": func(t *testing.T, b *Ledger) {
			g, garbleIn := in("kept")
			g.At = g.At.Add(time.Minute)
			b.RegatherLost(t.Context(), []supervisequeue.Signal{g})
			all(b.RegatherDropped(t.Context(), []supervisequeue.Signal{g}, map[string]supervisequeue.Signal{g.ID(): g}))
			b.RemoveTodoSignals(t.Context(), nil, []supervisequeue.Signal{g})
			garbleIn()
		},
		"settle": func(t *testing.T, b *Ledger) {
			saved, _ := b.SettleSignals(t.Context(), []supervisequeue.Signal{nested("none", supervisequeue.SigReview)})
			all(saved)
		},
		"narrow": func(t *testing.T, b *Ledger) {
			replies, _ := b.ReadPendingReplies(t.Context(), "main")
			all(replies)
			next := wait.Clone()
			applied, _, _ := b.ApplyReplyUpdates(t.Context(), "main", []ReplyUpdate{{ID: wait.ID(), ExpectedKey: wait.Key, Next: next}})
			garble(next)
			each(applied)
		},
		"valid": func(t *testing.T, b *Ledger) {
			cur, waits, ok := b.ReadSignal(t.Context(), wait.ID())
			failIf(t, !ok || !waits, "expected waiting signal")
			garble(cur)
		},
		"restore": func(t *testing.T, b *Ledger) {
			r, _ := b.RestoreSignals(t.Context(), nil, func(agentwait.ReplyNotice, agentwait.ReplyNotice) {})
			all(r.Pending)
			each(r.Queued)
		},
		"reassign": func(t *testing.T, b *Ledger) {
			fresh, live := nested("kept", supervisequeue.SigReview), nested("kept", supervisequeue.SigReview)
			r, _ := b.ReassignSignals(t.Context(), []supervisequeue.Signal{fresh}, map[string]supervisequeue.Signal{live.ID(): live}, nil,
				func(g supervisequeue.Signal) (supervisequeue.Signal, bool) {
					out := g.Clone()
					garble(g)
					return out, true
				},
				func(string, supervisequeue.Signal, supervisequeue.Signal) bool { return false }, func(string, Message) bool { return false })
			all(r.Pending)
			garble(fresh)
			garble(live)
			each(r.Moved, r.Queued, r.Changed)
		},
	} {
		for _, refused := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", not saved"}[refused], func(t *testing.T) {
				h := &ledgerHost{}
				b := ledgerOf(t, h, state{SupervisePending: map[string]supervisequeue.Signal{kept.ID(): kept, wait.ID(): wait}, Queue: linesOf(map[string][]Message{"main": {message}})})
				if refused {
					h.onWrite(func(state) (bool, error) { return false, errWrite })
				}
				do(t, b)
				for _, want := range []supervisequeue.Signal{kept, wait} {
					got := b.st.SupervisePending[want.ID()]
					got.At, got.PendingPredecessors, want.PendingPredecessors = want.At, nil, nil
					if !reflect.DeepEqual(got, want) {
						t.Errorf("the ledger has\n%+v\nwant\n%+v", got, want)
					}
				}
				for _, g := range b.st.SupervisePending {
					failIf(t, len(g.PendingPredecessors) > 0 && g.PendingPredecessors[0] == "spoiled", "%+v", g)
				}
			})
		}
	}
	// These put what they return among the signals as well.
	for _, refused := range []bool{false, true} {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{Queue: linesOf(map[string][]Message{"main": {message}, "side": {message}})})
		if refused {
			h.onWrite(func(state) (bool, error) { return false, errWrite })
		}
		_, _, replay := b.RetractSignal(t.Context(), told)
		all(replay)
		g := nested("mine", supervisequeue.SigReview)
		moved, changed := b.RehomeSignals(t.Context(), "side", map[string]bool{"mine": true}, nil, nil, []supervisequeue.Signal{g}, nil)
		garble(g)
		each(moved)
		all(changed)
		failIf(t, len(replay) != 1 || len(b.st.SupervisePending) != 2, "replayed %d, %d are to be said", len(replay), len(b.st.SupervisePending))
		for id, got := range b.st.SupervisePending {
			want := nested(got.Todo, got.Kind)
			failIf(t, !reflect.DeepEqual(got, want), "%s: the ledger has\n%+v\nwant\n%+v", id, got, want)
		}
	}
}

// External judgment runs outside the ledger's lock so concurrent readers still get through, while a concurrent key update
// blocks a stale retraction and a refused save rolls back.
func TestLedgerSignalLock(t *testing.T) {
	wait := nested("task", supervisequeue.SigAgentSendReplies)
	wait.To = "main"

	t.Run("readable while external judgment pauses, then retracts matching key", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{SupervisePending: map[string]supervisequeue.Signal{wait.ID(): wait}})
		paused, resume, removed := make(chan struct{}), make(chan struct{}), make(chan bool)
		go func() {
			cur, waits, ok := b.ReadSignal(t.Context(), wait.ID())
			if !ok || !waits {
				removed <- false
				return
			}
			close(paused)
			<-resume
			gone, ok := b.RetractSignalIfKey(t.Context(), wait.ID(), cur.Key)
			removed <- ok && gone
		}()
		<-paused
		if _, ok := b.ReadSignalsWithin(t.Context()); !ok {
			t.Fatal("ledger was unreadable while external judgment paused")
		}
		if !b.mu.TryLock() {
			t.Fatal("ledger lock stayed held while external judgment paused")
		}
		b.mu.Unlock()
		close(resume)
		failIf(t, !<-removed, "the stale signal stays")
		r, ok := b.RestoreSignals(t.Context(), nil, func(agentwait.ReplyNotice, agentwait.ReplyNotice) {})
		failIf(t, !ok || len(r.Pending) != 0 || len(h.saved(t).SupervisePending) != 0, "a restore brought back what was taken off before it")
	})

	t.Run("concurrent key update preserves newer signal", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{SupervisePending: map[string]supervisequeue.Signal{wait.ID(): wait}})
		cur, waits, ok := b.ReadSignal(t.Context(), wait.ID())
		failIf(t, !ok || !waits || cur.Key != wait.Key, "read %v %v %q", ok, waits, cur.Key)

		newer := wait.Clone()
		newer.Key = "k-newer"
		failIf(t, !b.ReplaceSignal(t.Context(), wait, newer), "replace failed")

		gone, ok := b.RetractSignalIfKey(t.Context(), wait.ID(), cur.Key)
		failIf(t, !ok || gone, "retracting old key got gone=%v ok=%v", gone, ok)
		failIf(t, b.st.SupervisePending[wait.ID()].Key != "k-newer" || h.saved(t).SupervisePending[wait.ID()].Key != "k-newer", "newer key was lost: %+v", b.st.SupervisePending[wait.ID()])
	})

	t.Run("refused save rolls back retraction", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{SupervisePending: map[string]supervisequeue.Signal{wait.ID(): wait}})
		h.onWrite(func(state) (bool, error) { return false, errWrite })
		gone, ok := b.RetractSignalIfKey(t.Context(), wait.ID(), wait.Key)
		failIf(t, ok || gone, "refused retract got gone=%v ok=%v", gone, ok)
		failIf(t, b.st.SupervisePending[wait.ID()].Key != wait.Key, "refused retract did not roll back")
	})
}

func TestLedgerReplySignals(t *testing.T) {
	reply := func(todo, to, key string) supervisequeue.Signal {
		return supervisequeue.Signal{Todo: todo, Kind: supervisequeue.SigAgentSendReplies, To: to, Key: key, At: time.Now().UTC()}
	}
	table := func(signals ...supervisequeue.Signal) map[string]supervisequeue.Signal {
		out := map[string]supervisequeue.Signal{}
		for _, g := range signals {
			out[g.ID()] = g
		}
		return out
	}
	mine, other, theirs := reply("one", "main", "k"), reply("two", "main", "k"), reply("one", "side", "k")
	review := supervisequeue.Signal{Todo: "three", Kind: supervisequeue.SigReview, To: "main", Key: "r", At: time.Now().UTC()}
	h := &ledgerHost{}
	b := ledgerOf(t, h, state{SupervisePending: table(mine, other, theirs, review)})

	h.onWrite(func(state) (bool, error) { return false, errWrite })
	removed, err := b.RetractReplies(t.Context(), "main", "one")
	failIf(t, err == nil || len(removed) != 1 || removed[0].To != "main" || len(b.st.SupervisePending) != 4, "refused: %v, removed %+v, left %d", err, removed, len(b.st.SupervisePending))

	// Refused save on ApplyReplyUpdates rolls back and returns no applied signals.
	applied, conflict, err := b.ApplyReplyUpdates(t.Context(), "main", []ReplyUpdate{{ID: other.ID(), ExpectedKey: other.Key, Drop: true}})
	failIf(t, err == nil || len(applied) != 0 || conflict || b.st.SupervisePending[other.ID()].Key != other.Key, "refused apply: applied=%d conflict=%v err=%v", len(applied), conflict, err)
	h.onWrite(nil)

	// ReadPendingReplies returns only self's agent_send_replies entries.
	gotReplies, ok := b.ReadPendingReplies(t.Context(), "main")
	failIf(t, !ok || len(gotReplies) != 2 || gotReplies[mine.ID()].Key != "k" || gotReplies[other.ID()].Key != "k", "ReadPendingReplies: ok=%v got=%+v", ok, gotReplies)

	// Pure conflict reports conflict, preserves the current signal, and skips saving.
	narrowedMine := mine.Clone()
	narrowedMine.Key = "k~1"
	writes := 0
	h.onWrite(func(state) (bool, error) { writes++; return false, nil })
	applied, conflict, err = b.ApplyReplyUpdates(t.Context(), "main", []ReplyUpdate{
		{ID: mine.ID(), ExpectedKey: "stale", Next: narrowedMine},
	})
	failIf(t, err != nil || !conflict || len(applied) != 0 || writes != 0 || b.st.SupervisePending[mine.ID()].Key != "k", "pure conflict: applied=%+v conflict=%v err=%v writes=%d", applied, conflict, err, writes)
	h.onWrite(nil)

	// Partial conflict applies matching entries while leaving conflicting ones untouched.
	applied, conflict, err = b.ApplyReplyUpdates(t.Context(), "main", []ReplyUpdate{
		{ID: mine.ID(), ExpectedKey: "stale", Next: narrowedMine},
		{ID: other.ID(), ExpectedKey: other.Key, Drop: true},
	})
	failIf(t, err != nil || !conflict || len(applied) != 1 || applied[0].ID() != other.ID(), "partial conflict: applied=%+v conflict=%v err=%v", applied, conflict, err)
	failIf(t, b.st.SupervisePending[mine.ID()].Key != "k" || b.st.SupervisePending[other.ID()].Key != "", "state after conflict: %+v", b.st.SupervisePending)

	// Matching ExpectedKey updates mine and preserves unrelated entries.
	applied, conflict, err = b.ApplyReplyUpdates(t.Context(), "main", []ReplyUpdate{{ID: mine.ID(), ExpectedKey: "k", Next: narrowedMine}})
	failIf(t, err != nil || conflict || len(applied) != 1 || b.st.SupervisePending[mine.ID()].Key != "k~1" || h.saved(t).SupervisePending[mine.ID()].Key != "k~1", "apply update: applied=%+v conflict=%v err=%v", applied, conflict, err)

	removed, err = b.RetractReplies(t.Context(), "", "one")
	failIf(t, err != nil || len(removed) != 2 || len(h.saved(t).SupervisePending) != 1 || h.saved(t).SupervisePending[review.ID()].Key != "r", "removed %+v, %v, left %+v", removed, err, h.saved(t).SupervisePending)
}

func TestLedgerRestoresSignals(t *testing.T) {
	at := time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC)
	queued := supervisequeue.Signal{Todo: "one", Kind: supervisequeue.SigReview, Key: "k", At: at}
	named := supervisequeue.Signal{Todo: "two", Kind: supervisequeue.SigReview, Key: "k", At: at, Machine: "old"}
	now := supervisequeue.Signal{Todo: "three", Kind: supervisequeue.SigAgentSendReplies, To: "main", Key: "new", At: at}
	legacy := now
	legacy.Key, legacy.AgentSendReplyWake = "old", agentwait.ReplyWakeDeferred
	legacyID := now.ID() + ":deferred"
	h := &ledgerHost{}
	b := ledgerOf(t, h, state{Queue: linesOf(map[string][]Message{"main": {{Tool: SuperviseTool, At: at, Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{queued})}}}),
		SupervisePending: map[string]supervisequeue.Signal{queued.ID(): queued, named.ID(): named, now.ID(): now, legacyID: legacy}})
	merged := 0
	r, ok := b.RestoreSignals(t.Context(), map[string]string{"old": "today"}, func(agentwait.ReplyNotice, agentwait.ReplyNotice) { merged++ })
	failIf(t, !ok || len(r.Queued) != 1 || len(r.Pending) != 2 || merged != 1 || r.Rekeyed["old"] != "old", "%d queued, %d pending, %d merged, keys %v", len(r.Queued), len(r.Pending), merged, r.Rekeyed)
	failIf(t, r.Pending[named.ID()].Machine != "today" || h.saved(t).SupervisePending[named.ID()].Machine != "today", "the computer is still called %q", r.Pending[named.ID()].Machine)
}

// What an older hub stored, with a wait and everything a signal points to, is written back byte for byte.
func TestLedgerKeepsStoredSignals(t *testing.T) {
	const stored = `{"Ask":"","At":"2026-12-30T01:02:03Z","Calls":0,"Cards":[{"ID":"ix","Kind":"","Machine":"","Session":"","Text":"","Raised":false,"Reminded":false}],"Decision":{"WhyOwner":"","Question":"q","Recommend":"","Cost":"","Options":[{"Label":"a","LeadsTo":""}],"NeverDefault":false,"Background":""},"DeliveryAssociationPR":"","Detail":"","Evidence":["log"],"Handoff":false,"Inbox":{"Item":"i","Title":"","Sender":"","Preview":"","Count":0,"URL":"","ToAgent":"","AfterAcceptance":false,"PRs":["p"]},"Key":"k","Kind":"review","Launcher":"","Machine":"","Minutes":0,"NotBefore":"2026-12-30T03:02:03Z","Orphan":"","PRURL":"","PendingPredecessors":[],"Recipient":"","Remedying":false,"Report":"","Session":"","SourcePermission":{"at":"0001-01-01T00:00:00Z","session":"","generation":"","class":"","digest":""},"Step":0,"Steps":0,"Thread":{"channel":"","chat_id":"c","thread_id":"","title":""},"To":"","Todo":"two","Told":false,"Unreachable":false,"Waits":0,"breaker_until":"2026-12-30T03:02:03Z","merged_prs":[],"outage":{"provider":"x","turn_keys":[{"kind":"idle","key":"t"}]},"supervision_background":"bg","supervision_retry_at":"2026-12-30T02:02:03Z"}`
	h := &ledgerHost{stored: []byte(`{"queue":{},"supervise_pending":{"two|review":` + stored + `}}`)}
	b := newLedger(h)
	v, ok := b.ReadSignals(t.Context())
	g := v.Pending["two|review"]
	failIf(t, !ok || !g.RetryHold.Pending(g.At) || len(g.Evidence) != 1 || g.Outage == nil, "read %+v", g)
	garble(g)
	if !b.AckSignals(t.Context(), nil) {
		t.Fatal("not saved")
	}
	var doc struct {
		Pending map[string]json.RawMessage `json:"supervise_pending"`
	}
	if err := json.Unmarshal(h.stored, &doc); err != nil || string(doc.Pending["two|review"]) != stored {
		t.Fatalf("%v: written as\n%s\nwant\n%s", err, doc.Pending["two|review"], stored)
	}
}
