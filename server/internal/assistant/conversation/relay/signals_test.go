package relay

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLedgerSignalRevision(t *testing.T) {
	sig := func(todo, key string) supervisequeue.Signal {
		return supervisequeue.Signal{Todo: todo, Kind: supervisequeue.SigReview, Key: key, At: time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC)}
	}
	digest := func(signals ...supervisequeue.Signal) Message {
		return Message{Tool: SuperviseTool, Text: "digest", At: time.Now().UTC(), Signals: supervisequeue.EncodeSignals(signals)}
	}
	pending := func(signals ...supervisequeue.Signal) map[string]supervisequeue.Signal {
		out := map[string]supervisequeue.Signal{}
		for _, g := range signals {
			out[g.ID()] = g
		}
		return out
	}
	refuse := func(state) (bool, error) { return false, errWrite }

	t.Run("a told signal is off, a newer one stays", func(t *testing.T) {
		h := &ledgerHost{}
		told, newer := sig("one", "old"), sig("two", "new")
		b := ledgerOf(t, h, state{SupervisePending: pending(told, newer)})
		h.onWrite(refuse)
		if saved, err := b.SettleSignals(t.Context(), []supervisequeue.Signal{told}); err == nil || saved != nil || len(b.st.SupervisePending) != 2 {
			t.Fatalf("a refused save settled: %+v, %v", saved, err)
		}
		h.onWrite(nil)
		saved, err := b.SettleSignals(t.Context(), []supervisequeue.Signal{told, sig("two", "old")})
		failIf(t, err != nil || len(saved) != 1 || saved[newer.ID()].Key != "new" || len(h.saved(t).SupervisePending) != 1, "left %+v, %v", saved, err)
		delete(saved, newer.ID())
		failIf(t, len(b.st.SupervisePending) != 1, "a reader changed the signals")
	})
	t.Run("a refused change stays out", func(t *testing.T) {
		h := &ledgerHost{}
		one := sig("one", "k")
		b := ledgerOf(t, h, state{SupervisePending: pending(one)})
		h.onWrite(refuse)
		if _, stale, saved := b.QueueSignal(t.Context(), sig("two", "k"), &one, nil, nil, ""); stale || saved || len(b.st.SupervisePending) != 1 || b.st.SupervisePending[one.ID()].Key != "k" {
			t.Fatalf("queued stale %v, saved %v: %+v", stale, saved, b.st.SupervisePending)
		}
		h.onWrite(nil)
		queued, _, saved := b.QueueSignal(t.Context(), sig("one", "k2"), nil, nil, nil, "")
		failIf(t, !saved || len(queued.PendingPredecessors) != 1 || h.saved(t).SupervisePending[one.ID()].Key != "k2", "queued %+v", queued)
		failIf(t, !b.ReplaceSignal(t.Context(), one, sig("two", "k")) || len(b.st.SupervisePending) != 1, "another stretch was replaced: %+v", b.st.SupervisePending)
		failIf(t, !b.ReplaceSignal(t.Context(), queued, sig("two", "k")) || b.st.SupervisePending[sig("two", "").ID()].Key != "k", "not replaced: %+v", b.st.SupervisePending)
		h.onWrite(refuse)
		b.DropSignalIDs(t.Context(), nil, "two|")
		failIf(t, len(b.st.SupervisePending) != 0, "a signal taken back is said, since a save failed")
		h.onWrite(nil)
		h.writes = 0
		b.DropSignalIDs(t.Context(), []string{"none"}, "")
		failIf(t, h.writes != 0, "nothing was dropped, and it was saved %d time(s)", h.writes)
	})
	t.Run("a report", func(t *testing.T) {
		report := supervisequeue.Signal{Todo: "one", Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportDone, Key: "k"}
		b := ledgerOf(t, &ledgerHost{}, state{SupervisePending: pending(report, sig("one", "k"))})
		until := time.Now().Add(time.Hour)
		b.HoldReports(t.Context(), []string{report.ID(), "none"}, until)
		b.HoldReports(t.Context(), []string{report.ID()}, until.Add(-time.Minute))
		failIf(t, len(b.st.SupervisePending) != 2 || !b.st.SupervisePending[report.ID()].NotBefore.Equal(until), "held %+v", b.st.SupervisePending)
		b.QueueSignal(t.Context(), sig("two", "k"), nil, []string{report.ID()}, nil, "")
		failIf(t, !b.st.SupervisePending[report.ID()].NotBefore.IsZero(), "a released report still waits")
		b.DropDoneReport(t.Context(), "one")
		failIf(t, len(b.st.SupervisePending) != 2, "left %+v", b.st.SupervisePending)
		b.RemoveTodoSignals(t.Context(), map[string]bool{"one": true}, []supervisequeue.Signal{sig("three", "k")})
		failIf(t, len(b.st.SupervisePending) != 2 || b.st.SupervisePending[sig("three", "").ID()].Key != "k", "left %+v", b.st.SupervisePending)
	})
	t.Run("the older one never wins", func(t *testing.T) {
		older, newer := sig("one", "old"), sig("one", "new")
		newer.At = older.At.Add(time.Minute)
		b := ledgerOf(t, &ledgerHost{}, state{SupervisePending: pending(newer)})
		b.RegatherLost(t.Context(), []supervisequeue.Signal{older})
		failIf(t, b.st.SupervisePending[newer.ID()].Key != "new", "an older one took the place of a newer one")
		changed := b.RegatherDropped(t.Context(), []supervisequeue.Signal{older, sig("two", "k")}, nil)
		failIf(t, len(changed) != 2 || changed[newer.ID()].Key != "new" || len(b.st.SupervisePending) != 2, "changed %+v", changed)
		changed = b.RegatherDropped(t.Context(), []supervisequeue.Signal{older}, pending(sig("one", "live")))
		failIf(t, changed[older.ID()].Key != "live" || b.st.SupervisePending[older.ID()].Key != "live", "what is in memory is not what is saved: %+v", changed)
		b.ReplaceCurrent(t.Context(), pending(older))
		failIf(t, b.st.SupervisePending[older.ID()].Key != "live", "another stretch was replaced")
	})
	t.Run("revise", func(t *testing.T) {
		one, two := sig("one", "k"), sig("two", "k")
		head := digest(one, two)
		left := head
		left.Signals = supervisequeue.EncodeSignals([]supervisequeue.Signal{two})
		change := DigestChange{Original: head, Next: &left, Deferred: []supervisequeue.Signal{one}}
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{Queue: linesOf(map[string][]Message{"main": {head}})})
		h.onWrite(refuse)
		if _, ok := b.ReviseDigest(t.Context(), "main", true, change); ok || b.st.Queue.of("main")[0] != head || len(b.st.SupervisePending) != 0 {
			t.Fatal("half of a refused revision stays")
		}
		h.onWrite(nil)
		revised, ok := b.ReviseDigest(t.Context(), "main", true, change)
		st := h.saved(t)
		failIf(t, !ok || len(revised.Deferred) != 1 || st.Queue.Of("main")[0].Signals != left.Signals || st.SupervisePending[one.ID()].Key != "k", "a stop here would lose a signal: %+v", st)
		if _, ok := b.ReviseDigest(t.Context(), "main", true, change); ok {
			t.Fatal("a digest that is another one by now was rewritten")
		}
		change = DigestChange{Original: left, Rewords: true}
		revised, ok = b.ReviseDigest(t.Context(), "main", true, change)
		failIf(t, ok || !revised.Frozen || b.QueueCount("main") != 1, "what its receiver may have was changed")
		b.NoteDoubt("main", left, time.Now())
		_, ok = b.ReviseDigest(t.Context(), "main", true, DigestChange{Original: left, Deferred: []supervisequeue.Signal{two}})
		failIf(t, ok || len(b.st.SupervisePending) != 1, "a digest in doubt is said again")
	})
	t.Run("move", func(t *testing.T) {
		tried := digest(sig("one", "k"))
		tried.TriedAt = time.Now().UTC()
		b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {tried, digest(sig("two", "k")), sendFrom("a", "other")}})})
		moved, err := b.MoveDigests(t.Context(), "side", "main")
		failIf(t, !moved || err != nil || b.QueueCount("side") != 2 || b.QueueCount("main") != 1, "moved %v, %v: %d stay, %d there", moved, err, b.QueueCount("side"), b.QueueCount("main"))
		v, _ := b.ReadSignals(t.Context())
		failIf(t, !v.Told("main", sig("two", "k"), nil) || v.Told("main", sig("two", "newer"), nil), "whether a signal waits is judged without its key")
	})
	// The queue of a conversation is gone once it had its last message. What it was told is known all the same, to the look
	// before a digest is split and to the save after it.
	t.Run("a target with nothing waiting", func(t *testing.T) {
		one, two := sig("one", "k"), sig("two", "k")
		head := digest(one, two)
		b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"main": {head}, "side": {digest(one)}})})
		pick(t, b, "side")
		told, _, _ := b.PickedHead("side")
		settled, _, ok := b.SettlePicked(Sent{Row: ListedSession{Session: proto.Session{SessionID: "side"}}, Machine: "server", Msg: told, Outcome: Tried(told, told).Accepted().Leaves(), Accepted: true, Leaves: true})
		b.EndPicked()
		failIf(t, !ok || !settled.Left(), "the digest did not leave: %+v", settled)
		v, _ := b.ReadSignals(t.Context())
		failIf(t, len(v.Queues["side"]) != 0 || !v.Told("side", one, nil) || v.Told("side", two, nil), "told %v and %v", v.Told("side", one, nil), v.Told("side", two, nil))
		both := DigestChange{Original: head, Moved: map[string]Message{"side": digest(one, two)}, Signals: map[string][]supervisequeue.Signal{"side": {one, two}}}
		if _, ok := b.ReviseDigest(t.Context(), "main", true, both); ok || b.QueueCount("main") != 1 {
			t.Fatal("a text that repeats what the target has went there")
		}
		rest := DigestChange{Original: head, Moved: map[string]Message{"side": digest(two)}, Signals: map[string][]supervisequeue.Signal{"side": {two}}}
		revised, ok := b.ReviseDigest(t.Context(), "main", true, rest)
		failIf(t, !ok || len(revised.Moved) != 1 || b.QueueCount("main") != 0 || b.QueueCount("side") != 1, "moved %+v, %v", revised, ok)
	})
	// What this hub stores is read by every other version: the names are as they always were.
	stored := `{"queue":{"main":[{"signals":"[{\"todo\":\"one\",\"kind\":\"review\",\"key\":\"k\",\"at\":\"2026-12-30T01:02:03Z\"}]","from":"","from_title":"","tool":"supervise","text":"digest","hop":0,"at":"2026-12-30T01:02:03Z"}]},"supervise_pending":{"one|review":` +
		`{"Todo":"one","Kind":"review","Key":"k","Handoff":false,"PendingPredecessors":null,"PRURL":"","Unreachable":false,"At":"2026-12-30T01:02:03Z","Machine":"","Session":"","Launcher":"","Recipient":"","NotBefore":"0001-01-01T00:00:00Z","Remedying":false,"Detail":"","Ask":"","Minutes":0,"DeliveryAssociationPR":"","SourcePermission":{"at":"0001-01-01T00:00:00Z","session":"","generation":"","class":"","digest":""},"Report":"","Evidence":null,"Step":0,"Steps":0,"Calls":0,"Waits":0,"Orphan":"","To":"","Cards":null,"Decision":null,"Told":false,"Inbox":null,"Thread":null}` +
		`},"legacy_background":{"bg|one":true}}`
	h := &ledgerHost{stored: []byte(stored)}
	b := newLedger(h)
	v, ok := b.ReadSignals(t.Context())
	failIf(t, !ok || v.Pending["one|review"].Key != "k" || !b.LegacyEvidence(t.Context(), "bg", "one"), "read %+v", v)
	b.mu.Lock()
	err := b.save()
	b.mu.Unlock()
	failIf(t, err != nil || string(h.stored) != stored, "written as\n%s\nwant\n%s", h.stored, stored)

	// What a hub only remembers of a signal is not among it.
	known := v.Pending["one|review"]
	remembered := known
	remembered.FailedClaim, remembered.AgentSendTracked, remembered.BatchTo, remembered.BatchUntil, remembered.StalledShell = "c", true, "main", time.Now(), "s"
	remembered.DeliveredID, remembered.LeaderAttempt, remembered.LeaderReceipt, remembered.RetryEpoch = "d", "a", true, time.Now()
	remembered.ReservedFrom, remembered.RetryBound, remembered.RetrySave = &supervisequeue.Owner{}, true, time.Now()
	remembered.AskOnly, remembered.QueuedCopy, remembered.DigestUrgency = true, true, "routine"
	remembered = remembered.Clone()
	failIf(t, remembered.BatchTo != "main" || remembered.ReservedFrom == nil || !remembered.QueuedCopy || remembered.RetrySave.IsZero(), "a copy forgets what this hub remembers: %+v", remembered)
	got, want := supervisequeue.EncodeSignals([]supervisequeue.Signal{remembered}), supervisequeue.EncodeSignals([]supervisequeue.Signal{known})
	failIf(t, got != want, "stored of what is only remembered:\n%s\nwant\n%s", got, want)
}
