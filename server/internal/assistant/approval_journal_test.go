//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestApprovalResultRelayMarkerLeavesJournalBodyAndIdentityIntact(t *testing.T) {
	const id = "ix_test"
	const summary = "Example command argument: opaque fixture value"
	const detail = "The owner declined the operation."
	for _, tc := range []struct{ kind, status, body, wantState string }{
		{proto.IxPermission, "denied", cardpolicy.ApprovalResultTextWithSummary(id, "denied", summary, detail), "approval_denied"},
		{proto.IxPermission, "cancelled", cardpolicy.ApprovalResultTextWithSummary(id, "cancelled", summary, detail), "approval_cancelled"},
		{proto.IxPermission, "cancelled", cardpolicy.ApprovalResultTextWithSummary(id, "cancelled", summary, prompts.ApprovalRestartCancelledText), "approval_invalidated"},
		{proto.IxPermission, "expired", cardpolicy.ApprovalResultTextWithSummary(id, "expired", summary, detail), "approval_expired"},
		{proto.IxQuestion, "cancelled", cardpolicy.QuestionInvalidationText(id, summary), "approval_question_invalidated"},
	} {
		t.Run(tc.wantState, func(t *testing.T) {
			entry := approvaldurable.JournalEntry{ID: id, Kind: tc.kind, Status: tc.status, Summary: summary, Result: tc.body}
			old := relay.Message{From: relay.ApprovalResultFrom + id, Tool: relay.AskAnswerTool, Text: entry.Result}
			marked := old
			marked.ApprovalResultMarker = entry.ResultMarker()
			if marked.ApprovalResultMarker == "" || strings.Contains(marked.ApprovalResultMarker, summary) {
				t.Fatalf("invalid display metadata: %q", marked.ApprovalResultMarker)
			}
			if relay.MessageID("s1", marked) != relay.MessageID("s1", old) {
				t.Fatal("markup changed the delivery identity")
			}
			text := relayDeliveryText(marked, quoteWords{})
			in := prompts.ParseInjected(text)
			if in == nil || in.State != tc.wantState || in.Detail != tc.body || prompts.ApprovalResultBody(text) != tc.body {
				t.Fatalf("relayed result %q parsed as %+v", text, in)
			}
		})
	}
}

func TestApprovalRelayMatchesLegacyAndMarkedTranscript(t *testing.T) {
	s, f := newQuietService(t)
	msg := relay.Message{From: relay.ApprovalResultFrom + "ix_test", Tool: relay.AskAnswerTool, Text: cardpolicy.ApprovalResultText("ix_test", "denied", "Nothing ran.")}
	marked := msg
	marked.ApprovalResultMarker = prompts.ApprovalResultMarker("ix_test", "denied", "approval", "")
	for _, pending := range []relay.Message{msg, marked} {
		for _, recorded := range []relay.Message{msg, marked} {
			f.setItems([]proto.Item{{Role: "user", Kind: proto.KindText, Text: relayDeliveryText(recorded, quoteWords{})}}...)
			if arrived, err := s.relayArrived("server", "conv1", pending); !arrived || err != nil {
				t.Fatalf("delivery not detected across marker versions: %v, %v", arrived, err)
			}
		}
	}
}

func storedApprovalJournal(t *testing.T, ft *fleetTest) []approvaldurable.JournalEntry {
	t.Helper()
	var list []approvaldurable.JournalEntry
	if _, err := ft.st.Setting(context.Background(), approvaldurable.JournalSetting, &list); err != nil {
		t.Fatal(err)
	}
	return list
}

func putApprovalJournal(t *testing.T, ft *fleetTest, entry approvaldurable.JournalEntry) {
	t.Helper()
	if err := ft.st.PutSetting(context.Background(), approvaldurable.JournalSetting, []approvaldurable.JournalEntry{entry}); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalResultJournalRemovesHandedOffEntries(t *testing.T) {
	t.Run("delivered", func(t *testing.T) {
		ft := newFleetTest(t)
		preparedTestConversation(ft)
		done := startPreparedTest(t, ft, "ix_journal_delivered", "", nil)
		if err := (approvaldurable.ClarifyFlow{}).ClarifyAt(resolvePortFor(ft.s), context.Background(), "ix_journal_delivered", "Question", "owner-journal-delivered", nil, nil); err != nil {
			t.Fatal(err)
		}
		awaitPreparedTest(t, done)
		deny := false
		if err := ft.s.resolve("ix_journal_delivered", proto.Resolution{Allow: &deny}); err != nil {
			t.Fatal(err)
		}
		waitApprovalResult(t, ft, "ix_journal_delivered")
		waitFor(t, "delivered approval journal cleanup", func() bool {
			return len(storedApprovalJournal(t, ft)) == 0
		})
		ft.s.approvals.DeliverResults(journalPort(ft.s))
		waitApprovalResult(t, ft, "ix_journal_delivered") // still exactly one, never redelivered
	})

	t.Run("accepted by an older version", func(t *testing.T) {
		ft := newFleetTest(t)
		putApprovalJournal(t, ft, approvaldurable.JournalEntry{ID: "ix_journal_legacy", MachineID: "mac", SessionID: "gone",
			Result: "Approval ix_journal_legacy is denied and is no longer pending.", Accepted: true, UpdatedAt: time.Now().UTC()})
		ft.s.approvals.DeliverResults(journalPort(ft.s))
		if got := storedApprovalJournal(t, ft); len(got) != 0 {
			t.Fatalf("legacy handed-off entries survived cleanup: %+v", got)
		}
		ft.f.mu.Lock()
		sends := len(ft.f.sends)
		ft.f.mu.Unlock()
		if sends != 0 {
			t.Fatalf("cleanup redelivered a legacy result %d times", sends)
		}
	})
}

func TestApprovalResultJournalStopsRetryingDeletedConversation(t *testing.T) {
	ft := newFleetTest(t)
	other := proto.Session{MachineID: "mac", SessionID: "other", Assistant: true, Agent: "claude", Status: proto.StatusIdle}
	ft.f.setSessions("mac", other)
	ft.d.setSessions("mac", []proto.Session{other})
	entry := approvaldurable.JournalEntry{ID: "ix_journal_deleted", MachineID: "mac", SessionID: "deleted",
		Result: "Approval ix_journal_deleted is denied and is no longer pending.", UpdatedAt: time.Now().UTC()}
	row := deletedConversation{Machine: "mac", ID: "deleted", At: time.Now().UTC()}
	if err := ft.st.PutSetting(context.Background(), deletedConversationsKey, map[string]deletedConversation{archiveread.RuntimeListID("mac", "deleted"): row}); err != nil {
		t.Fatal(err)
	}
	putApprovalJournal(t, ft, entry)
	if err := journalPort(ft.s).DeliverResult(t.Context(), entry); !errors.Is(err, approvaldurable.ErrConversationGone) {
		t.Fatalf("missing originating conversation error = %v", err)
	}
	ft.s.approvals.DeliverResults(journalPort(ft.s))
	if got := storedApprovalJournal(t, ft); len(got) != 0 {
		t.Fatalf("permanently undeliverable result was retained: %+v", got)
	}
	ft.s.approvals.DeliverResults(journalPort(ft.s))
	ft.f.mu.Lock()
	sends := len(ft.f.sends)
	ft.f.mu.Unlock()
	if sends != 0 {
		t.Fatalf("a result for a deleted conversation was delivered %d times", sends)
	}
}

func TestApprovalResultJournalStopsRetryingNotFoundConversation(t *testing.T) {
	ft := newFleetTest(t)
	conv := proto.Session{MachineID: "mac", SessionID: "unreadable", Assistant: true, Agent: "antigravity", Status: proto.StatusIdle}
	ft.f.setSessions("mac", conv)
	ft.d.setSessions("mac", []proto.Session{conv})
	ft.f.mu.Lock()
	ft.f.failAssistant = &rpc.Error{Code: "not_found", Message: "session unreadable"}
	ft.f.mu.Unlock()

	entry := approvaldurable.JournalEntry{ID: "ix_journal_not_found", MachineID: "mac", SessionID: "unreadable",
		Result: "Approval ix_journal_not_found is approved.", UpdatedAt: time.Now().UTC()}
	putApprovalJournal(t, ft, entry)

	ft.s.approvals.DeliverResults(journalPort(ft.s))
	if got := storedApprovalJournal(t, ft); len(got) != 0 {
		t.Fatalf("permanently undeliverable not_found result was retained: %+v", got)
	}
	waitFor(t, "the not_found result to leave the queue", func() bool { return ft.s.relays.QueueCount("unreadable") == 0 })
}

func TestApprovalResultJournalRetainsUncertainOutcomeForDeletedConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTest(t)
		counting := &grantSettingCountingStore{fleetOver: &fleetOver{fleetMem: ft.st}}
		ft.s.setStore(func() Store { return counting })
		entry := approvaldurable.JournalEntry{ID: "ix_journal_deleted_uncertain", MachineID: "mac", SessionID: "deleted", Status: "failed",
			Result: "Approval ix_journal_deleted_uncertain left with an uncertain execution outcome and is no longer pending.", UpdatedAt: time.Now().UTC()}
		row := deletedConversation{Machine: "mac", ID: "deleted", At: time.Now().UTC()}
		if err := ft.st.PutSetting(context.Background(), deletedConversationsKey, map[string]deletedConversation{archiveread.RuntimeListID("mac", "deleted"): row}); err != nil {
			t.Fatal(err)
		}
		putApprovalJournal(t, ft, entry)
		ft.s.approvals.DeliverResults(journalPort(ft.s))
		if got := storedApprovalJournal(t, ft); len(got) != 1 || got[0].Status != "failed" || got[0].Result == "" {
			t.Fatalf("a deleted destination silently discarded the uncertain execution outcome: %+v", got)
		}

		// A gone destination must not arm a result retry. Revocation re-reads the
		// grant book on every pass, so another read after the window proves a retry ran.
		counting.reads.Store(0)
		elapse(time.Minute)
		if got := counting.reads.Load(); got != 0 {
			t.Fatalf("deleted destination scheduled an uncertain-result retry (%d grant reads after the window)", got)
		}
		if got := storedApprovalJournal(t, ft); len(got) != 1 || got[0].Status != "failed" {
			t.Fatalf("deleted destination lost the uncertain outcome: %+v", got)
		}
		ft.f.mu.Lock()
		sends := len(ft.f.sends)
		ft.f.mu.Unlock()
		if sends != 0 {
			t.Fatalf("a deleted destination delivered %d results after the retry window", sends)
		}
	})
}

type grantSettingCountingStore struct {
	*fleetOver
	puts  atomic.Int32
	reads atomic.Int32
}

func (s *grantSettingCountingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == approvaldurable.DetachedGrantSetting {
		s.reads.Add(1)
	}
	return s.fleetOver.Setting(ctx, key, out)
}

func (s *grantSettingCountingStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == approvaldurable.DetachedGrantSetting {
		s.puts.Add(1)
	}
	return s.fleetOver.PutSetting(ctx, key, value)
}

func TestDeletedUncertainResultRetriesFailedGrantRevocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTest(t)
		st, fail := settingWriteFail(ft.st, approvaldurable.DetachedGrantSetting, "synthetic grant revocation write failure")
		counting := &grantSettingCountingStore{fleetOver: st}
		ft.s.setStore(func() Store { return counting })
		entry := approvaldurable.JournalEntry{ID: "ix_deleted_revocation_retry", MachineID: "mac", SessionID: "deleted", Status: "failed",
			Result: "Approval ix_deleted_revocation_retry left with an uncertain execution outcome and is no longer pending.", UpdatedAt: time.Now().UTC()}
		row := deletedConversation{Machine: "mac", ID: "deleted", At: time.Now().UTC()}
		if err := ft.st.PutSetting(context.Background(), deletedConversationsKey, map[string]deletedConversation{archiveread.RuntimeListID("mac", "deleted"): row}); err != nil {
			t.Fatal(err)
		}
		if err := (&approvaldurable.DetachedGrantBook{}).Put(context.Background(), ft.st, detachedTestCard(entry.ID), proto.Resolution{}); err != nil {
			t.Fatal(err)
		}
		counting.puts.Store(0)

		fail.Store(true)
		putApprovalJournal(t, ft, entry)
		ft.s.approvals.DeliverResults(journalPort(ft.s))
		if got := counting.puts.Load(); got != 1 {
			t.Fatalf("failed revocation writes = %d, want 1", got)
		}

		// The one-minute retry must arm and perform another revocation write while the store still fails.
		elapse(time.Minute)
		if got := counting.puts.Load(); got != 2 {
			t.Fatalf("retried revocation writes = %d, want 2", got)
		}

		fail.Store(false)
		elapse(time.Minute)
		if got := counting.puts.Load(); got != 3 {
			t.Fatalf("successful revocation writes = %d, want 3", got)
		}
		var grants map[string]detachedGrantSeed
		if _, err := st.Setting(context.Background(), approvaldurable.DetachedGrantSetting, &grants); err != nil || len(grants) != 0 {
			t.Fatalf("durable grant survived the revocation retry: %+v, %v", grants, err)
		}
		if got := storedApprovalJournal(t, ft); len(got) != 1 || got[0].Status != "failed" {
			t.Fatalf("uncertain deleted-conversation evidence was discarded: %+v", got)
		}

		// Success leaves no retry armed: another retry window must not write the grant key again.
		elapse(time.Minute)
		if got := counting.puts.Load(); got != 3 {
			t.Fatalf("revocation writes after success = %d, want 3", got)
		}
	})
}

func TestApprovalResultJournalKeepsTransientFailureForRetry(t *testing.T) {
	ft := newFleetTest(t)
	entry := approvaldurable.JournalEntry{ID: "ix_journal_transient", MachineID: "offline", SessionID: "s1",
		Result: "Approval ix_journal_transient is denied and is no longer pending.", UpdatedAt: time.Now().UTC()}
	putApprovalJournal(t, ft, entry)
	ft.s.approvals.DeliverResults(journalPort(ft.s))
	if got := storedApprovalJournal(t, ft); len(got) != 1 || got[0].Result == "" {
		t.Fatalf("transient failure discarded the result: %+v", got)
	}
	ft.d.add("offline", "Offline")
	working := proto.Session{MachineID: "offline", SessionID: "s1", Assistant: true,
		Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking}
	ft.f.setSessions("offline", working)
	ft.d.setSessions("offline", []proto.Session{working})
	ft.s.approvals.DeliverResults(journalPort(ft.s))
	if got := storedApprovalJournal(t, ft); len(got) != 0 {
		t.Fatalf("successful durable-queue handoff was not cleaned up: %+v", got)
	}
	rs := relayNow(t, ft.s)
	if !ft.s.relays.EnsureLoaded(context.Background()) || len(rs.Queue["s1"]) != 1 {
		t.Fatalf("transient result was not preserved for delivery: %+v", rs.Queue["s1"])
	}
}

func TestApprovalResultJournalRetriesUntilRestartedSessionListArrives(t *testing.T) {
	ft := newFleetTest(t)
	preparedTestConversation(ft)
	id := "ix_journal_restart_unlisted"
	done := startPreparedTest(t, ft, id, "", nil)
	if err := (approvaldurable.ClarifyFlow{}).ClarifyAt(resolvePortFor(ft.s), context.Background(), id, "Question", "owner-journal-restart-unlisted", nil, nil); err != nil {
		t.Fatal(err)
	}
	awaitPreparedTest(t, done)

	// A restarted manager has the durable journal and configured machine, but the
	// node has not listed its sessions on the new connection yet.
	f2 := newFakeHub()
	d2 := newFleetDevs()
	d2.add("mac", "Mac")
	restarted := New(Options{Hub: f2, Store: func() Store { return ft.st }, Logf: testLogf(t), Devices: d2})
	restarted.approvals.RecoverManager(journalPort(restarted), taskFailTimeout)
	if got := storedApprovalJournal(t, ft); len(got) != 1 || got[0].Result == "" {
		t.Fatalf("recovery before the session list discarded the terminal result: %+v", got)
	}

	sess := proto.Session{MachineID: "mac", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle}
	f2.setSessions("mac", sess)
	d2.setSessions("mac", []proto.Session{sess})
	f2.mu.Lock()
	f2.known["s1"] = true
	f2.mu.Unlock()
	restarted.approvals.DeliverResults(journalPort(restarted))
	waitFakeApprovalResult(t, f2, id)
}

func TestApprovalResultJournalRetriesBrieflyUnlistedConversation(t *testing.T) {
	ft := newFleetTest(t)
	preparedTestConversation(ft)
	id := "ix_journal_briefly_unlisted"
	done := startPreparedTest(t, ft, id, "", nil)
	if err := (approvaldurable.ClarifyFlow{}).ClarifyAt(resolvePortFor(ft.s), context.Background(), id, "Question", "owner-journal-briefly-unlisted", nil, nil); err != nil {
		t.Fatal(err)
	}
	awaitPreparedTest(t, done)
	ft.f.setSessions("mac")
	ft.d.setSessions("mac", nil)
	deny := false
	if err := ft.s.resolve(id, proto.Resolution{Allow: &deny}); err != nil {
		t.Fatal(err)
	}
	ft.s.approvals.DeliverResults(journalPort(ft.s))
	if got := storedApprovalJournal(t, ft); len(got) != 1 || got[0].Result == "" {
		t.Fatalf("a temporarily unlisted conversation discarded the terminal result: %+v", got)
	}

	preparedTestConversation(ft)
	ft.f.mu.Lock()
	ft.f.known["s1"] = true
	ft.f.mu.Unlock()
	ft.s.approvals.DeliverResults(journalPort(ft.s))
	waitApprovalResult(t, ft, id)
}

func TestApprovalTwiceDoubtedSkipsTransport(t *testing.T) {
	s, f := newQuietService(t)
	now := time.Now()
	head := relay.Message{
		From:      relay.ApprovalResultFrom + "ix_twice_doubted",
		Tool:      relay.AskAnswerTool,
		Text:      "approval result",
		At:        now,
		DoubtedAt: now,
		TriedAt:   now.Add(time.Minute),
	}
	if !s.relays.EnsureLoaded(t.Context()) {
		t.Fatal("relay ledger did not load")
	}
	if saved, added := s.relays.EnqueueOnce("conv1", head); !saved || !added {
		t.Fatalf("enqueue approval head saved=%v added=%v", saved, added)
	}
	queued := queuedRelays(s, "conv1")
	if len(queued) != 1 {
		t.Fatalf("queued heads = %d, want 1", len(queued))
	}
	head = queued[0]
	want := head
	sendCalls := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, c := range f.calls {
			if c.Method == DeviceSessionSendOnce || c.Method == DeviceAssistantSend {
				n++
			}
		}
		return n
	}
	before := sendCalls()
	got, wait, err := journalPort(s).TryQueued(t.Context(), "server", "conv1", &head)
	t.Logf("approval result transport calls after TryQueued: %d", sendCalls()-before)
	if !errors.Is(err, approvaldurable.ErrResultUnconfirmed) {
		t.Fatalf("want ErrResultUnconfirmed, got %v", err)
	}
	if wait != 0 {
		t.Fatalf("want zero retry wait, got %v", wait)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("returned head changed: %+v want %+v", got, want)
	}
	if !reflect.DeepEqual(head, want) {
		t.Fatalf("queued head was mutated: %+v want %+v", head, want)
	}
	afterHead := queuedRelays(s, "conv1")
	if len(afterHead) != 1 || !reflect.DeepEqual(afterHead[0], want) {
		t.Fatalf("persisted queue head changed: %+v want %+v", afterHead, want)
	}
	if after := sendCalls(); after != before {
		t.Fatalf("doubted result reached transport %d time(s), want 0", after-before)
	}
}
