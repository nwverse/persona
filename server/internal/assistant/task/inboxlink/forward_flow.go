package inboxlink

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/replyflow"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	StatusSent      = "forwarded"
	StatusQueued    = "queued"
	StatusResumed   = "resumed"
	StatusFallback  = "fallback"
	StatusFailed    = "failed"
	statusUncertain = "uncertain"
)

// Index loads the root-owned task and repository facts for matching.
func (b *Bridge) Index(ctx context.Context) (*Index, error) {
	return b.host.LoadIndex(ctx)
}

// ForwardPass runs the deterministic opt-in forwarding pass over open inbox items.
func (b *Bridge) ForwardPass(ctx context.Context) {
	if !b.host.ForwardEnabled(ctx) {
		return
	}
	idx, err := b.host.LoadIndex(ctx)
	if err != nil || idx == nil {
		return
	}
	receipts := b.receipts
	if err := receipts.Load(ctx, b.store); err != nil {
		b.host.Logf("inbox: todo forward ledger check: %v", err)
	}
	owner := idx.Owner()
	ForwardPerTask(b.links, owner, receipts, err == nil, idx.Candidates,
		func(c Candidate) string { return c.todo.ID },
		func(f Forward, c Candidate) bool { return b.StillCurrent(ctx, f, c, c.todo) },
		func(f Forward, c Candidate) { b.ForwardOne(ctx, f, c) })
}

// StillCurrent rebuilds the task match after blocking reads and checks ownership and visibility.
func (b *Bridge) StillCurrent(ctx context.Context, f Forward, c Candidate, t todobook.Todo) bool {
	it := f.Item()
	if !b.host.ForwardEnabled(ctx) {
		return false
	}
	if allowed, err := b.host.IDAllowed(ctx, it.ID); err != nil || !allowed {
		return false
	}
	if c.matchKind == MatchJudge {
		if !taskapp.InboxLinkAllowsAutomation(ctx, b.store, t.ID, it.ID, "") {
			return false
		}
	} else if taskapp.InboxLinkBlockedByTombstone(ctx, b.store, t.ID, it.ID) {
		return false
	}
	idx, err := b.host.LoadIndex(ctx)
	if err != nil || idx == nil {
		return false
	}
	live, ok := b.links.Copy(it.ID)
	if !ok {
		return false
	}
	matches := idx.Candidates(b.links.Subject(&live))
	if !slices.ContainsFunc(matches, func(current Candidate) bool {
		return current.todo.ID == t.ID && (c.peers == nil || b.receipts.StillAssigned(it.ID, t.ID, it.Last, current.peers)) &&
			current.canonicalURL == c.canonicalURL && current.wait == c.wait && current.matchKind == c.matchKind
	}) {
		return false
	}
	now, ok := b.book.Now(t.ID)
	if !ok || !SameOwner(now, t) {
		return false
	}
	if live.Source != source.PostSource || live.Kind != inboxcontext.DeploymentSkipKind {
		if blocked, _ := b.host.StalePR(ctx, live, now, c.canonicalURL, StalePRModeRead()); blocked {
			return false
		}
	}
	return b.links.Stands(f, c.wait)
}

// SameOwner reports whether a task still has the same owner and result agent.
func SameOwner(now, t todobook.Todo) bool {
	if !TaskOpen(now) || todobook.SupervisorOf(now) != todobook.SupervisorOf(t) || now.Origin != t.Origin ||
		(todobook.TodoParking(now) == nil) != (todobook.TodoParking(t) == nil) {
		return false
	}
	return slices.EqualFunc(now.Agents, t.Agents, func(a, x todobook.TodoAgent) bool {
		return todobook.SameOwnerResultAgent(a, x) && a.StartError == x.StartError
	})
}

// TaskOpen reports whether a task is neither done nor cancelled.
func TaskOpen(t todobook.Todo) bool { return t.DoneAt == nil && !t.Cancelled() }

func needsUserWake(t todobook.Todo) bool {
	if !TaskOpen(t) || t.Supervision == nil {
		return false
	}
	return t.Supervision.StateOf(t) == todobook.ReviewNeedsUser && !t.Supervision.OwnerDecisionReturned()
}

// TargetCurrent rechecks the resolved agent and task ownership after a node lookup.
func (b *Bridge) TargetCurrent(ctx context.Context, t todobook.Todo, want proto.Session, check func() bool) bool {
	found, current, _, _, _ := b.host.BoundAgent(ctx, t, "", "")
	now, ok := b.book.Now(t.ID)
	if !ok || now.PRURL != t.PRURL || !slices.Equal(now.PRs, t.PRs) || !SameOwner(now, t) {
		return false
	}
	stopped := func(c proto.Session) bool { return c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" }
	return found && current.MachineID == want.MachineID && current.SessionID == want.SessionID &&
		stopped(current) == stopped(want) && check()
}

// ForwardOne claims the receipt, revalidates the target and delivers one item.
func (b *Bridge) ForwardOne(ctx context.Context, f Forward, m Candidate) {
	snap := f.Item()
	if !b.links.Stands(f, m.wait) {
		return
	}
	allowed, visErr := b.host.IDAllowed(ctx, snap.ID)
	if visErr != nil || !allowed {
		return
	}
	if !m.wait && snap.Kind == "ci_failed" && b.host.ObserveCI(ctx, snap, m) {
		return
	}
	claimed, pending, err := b.receipts.Claim(ctx, b.store, snap.ID, m.todo.ID, snap.Last, m.peers...)
	if err != nil {
		b.host.Logf("inbox: todo forward ledger check for %s -> %s: %v", snap.ID, m.todo.ID, err)
		return
	}
	if pending != nil {
		m.peers = nil
	}
	if !claimed {
		if pending != nil && b.StillCurrent(ctx, f, m, m.todo) {
			b.NoticeUnconfirmed(ctx, m.todo, &snap, *pending, m.canonicalURL, func() bool { return b.StillCurrent(ctx, f, m, m.todo) })
		}
		return
	}
	release := func() { b.receipts.Release(ForwardKey(snap.ID, m.todo.ID)) }
	curTodo, ok := b.book.Now(m.todo.ID)
	if !ok || !TaskOpen(curTodo) {
		release()
		return
	}
	check := func() bool { return b.StillCurrent(ctx, f, m, curTodo) }
	if !check() {
		release()
		return
	}
	undo, won, err := b.receipts.Reserve(snap.ID, curTodo.ID, snap.Last, func(owner string) (func(context.Context) error, bool, error) {
		return b.sources.ReserveLegacyExternalInbox(ctx, snap, owner)
	})
	if !won || err != nil {
		if err != nil {
			b.host.Logf("inbox: check external receipt before legacy forwarding: %v", err)
		}
		release()
		return
	}
	b.host.Logf("inbox: legacy external receipt claimed todo=%s item=%s cursor=%s", curTodo.ID, snap.ID, snap.Last)

	envelope := FormatEnvelope(&snap, curTodo, m.canonicalURL, m.matchKind)
	prs, _ := PRs(&snap)
	res := b.deliver(ctx, &snap, curTodo, m.canonicalURL, envelope, pending, m.wait, check)
	withdraw := func() {
		if pending == nil && undo != nil && !res.uncertain {
			if err := undo(ctx); err != nil {
				b.host.Logf("inbox: release unused external claim: %v", err)
			}
		}
	}
	if res.status == "" {
		withdraw()
		release()
		return
	}
	if res.status == StatusFailed && curTodo.Supervision != nil {
		machine, supervisor, reporterStopped := b.host.Supervisor(ctx, curTodo)
		g := supervisequeue.Signal{Todo: curTodo.ID, Kind: supervisequeue.SigInbox, Report: supervisequeue.InboxForwardFailure, Key: snap.ID + "@" + snap.Last,
			Detail: "The Inbox event could not reach the task's Agent. Review the linked event and decide the next step.",
			Inbox: &prompts.SuperviseInbox{Item: snap.ID, URL: m.canonicalURL, PRs: prs,
				Title: textfmt.Clip(textfmt.OneLine(snap.Title), 80), Sender: textfmt.Clip(textfmt.OneLine(snap.Sender), 40), Count: 1}}
		if !reporterStopped && supervisor != "" && check() {
			if enqueued, err := b.host.QueueWake(ctx, WakeSupervisor(), g); err != nil {
				b.host.Logf("inbox: persist failed forward for supervision: %v", err)
			} else if enqueued {
				res.status, res.commitLedger = StatusFallback, true
				res.machineID, res.sessionID = machine, supervisor
			}
		}
	}
	now := time.Now().UTC()
	rec := ForwardRecord{
		InboxItemID: wireids.InboxItemID(snap.ID), TodoID: wireids.TodoID(curTodo.ID), Last: snap.Last, CanonicalURL: m.canonicalURL,
		Status: ForwardStatusOf(res.status), MachineID: wireids.MachineID(res.machineID), SessionID: wireids.SessionID(res.sessionID),
		ClientMsgID: wireids.ClientMsgID(res.clientMsgID), WasResume: res.wasResume, Reason: res.reason, ForwardedAt: now,
	}
	if res.uncertain {
		if pending != nil {
			release()
			return
		}
		_ = b.finish(ctx, rec, true)
		return
	}
	if res.commitLedger {
		if err := b.finish(ctx, rec, true); err != nil {
			b.links.Reached(f, curTodo.ID)
			if res.status != StatusFallback {
				b.emitNeedsUserInfo(ctx, curTodo, snap, m.canonicalURL, prs)
			}
			return
		}
	} else {
		withdraw()
		_ = b.finish(ctx, rec, false)
	}
	w := b.links.Forwarded(f, rec.Mark(curTodo.Title, m.matchKind), res.commitLedger, m.matchKind != MatchJudge, res.status == StatusFailed)
	if w != nil {
		b.links.SaveWrites(ctx, []*ledger.Write{w}, "its deterministic todo forward")
	}
	if res.commitLedger {
		src, title, rawURL, prov := RefOf(&snap).Parts()
		if m.canonicalURL != "" {
			rawURL = m.canonicalURL
		}
		_, _, _, _ = taskapp.PersistGovernedInboxLink(ctx, b.store, curTodo.ID, snap.ID, src, title, rawURL, prov,
			links.SourceKindForward(), links.AuthorityAutomatic(), links.ConfidenceNone(), now)
	}
	if (res.commitLedger || w != nil) && !res.coalesced && res.status != StatusVisible {
		conv := cmp.Or(todobook.SupervisorOf(curTodo), curTodo.Origin)
		if err := b.host.AppendAudit(ctx, AuditRouted(), conv, curTodo.ID, "", rec.Audit(snap.Sender, "assistant"), now); err != nil {
			b.host.Logf("task %s: todo forward audit feed: %v", curTodo.ID, err)
		}
	}
	if res.commitLedger && res.status != StatusFallback {
		b.emitNeedsUserInfo(ctx, curTodo, snap, m.canonicalURL, prs)
	}
}

// finish persists a forward receipt and logs storage errors.
func (b *Bridge) finish(ctx context.Context, rec ForwardRecord, persist bool) error {
	if err := b.receipts.Finish(ctx, b.store, rec, persist); err != nil {
		b.host.Logf("inbox: save todo forward ledger: %v", err)
		return err
	}
	return nil
}

func FormatEnvelope(it *record.InboxItem, todo todobook.Todo, canonicalURL, matchKind string) string {
	return it.ForwardEnvelope(todo.ID, canonicalURL, matchKind, source.EventBody(it))
}

func (b *Bridge) begin(ctx context.Context, rec ForwardRecord, check func() bool) bool {
	ok, err := b.receipts.Begin(ctx, b.store, rec, check)
	if err != nil {
		b.host.Logf("inbox: update pending forward: %v", err)
	}
	return ok
}

func (b *Bridge) emitNeedsUserInfo(ctx context.Context, curTodo todobook.Todo, snap record.InboxItem, canonicalURL string, prs []string) {
	if !needsUserWake(curTodo) {
		return
	}
	signal := supervisequeue.Signal{
		Todo: curTodo.ID, Kind: supervisequeue.SigInbox, Key: "inbox:" + snap.ID + "@" + snap.Last,
		Inbox: &prompts.SuperviseInbox{Item: snap.ID, Title: textfmt.Clip(textfmt.OneLine(snap.Title), 80), Sender: textfmt.Clip(textfmt.OneLine(snap.Sender), 40),
			Preview: textfmt.Clip(textfmt.OneLine(snap.Preview), 140), Count: max(snap.Count, 1), URL: canonicalURL, PRs: prs},
	}
	_, _ = b.host.QueueWake(ctx, WakeNeedsUser(), signal)
}

func (b *Bridge) NoticeUnconfirmed(ctx context.Context, t todobook.Todo, it *record.InboxItem, pending ForwardRecord, url string, check func() bool) {
	_, conv, _ := b.host.Supervisor(ctx, t)
	if conv == "" || !check() {
		return
	}
	id := replyflow.NamedClientID("inbox verify\n" + it.ID + "\n" + pending.Last + "\n" + conv)
	_, _, sourceURL, _ := RefOf(it).Parts()
	err := b.host.AppendAudit(ctx, AuditVerifyDelivery(), conv, t.ID, id, map[string]string{
		"source_url": sourceURL, "url": url, "canonical_url": pending.CanonicalURL,
	}, time.Now().UTC())
	if err != nil {
		b.host.Logf("inbox: append verification notice: %v", err)
	}
}

// Deliver sends, queues or resumes the bound agent, falling back to the supervisor.
func (b *Bridge) Deliver(ctx context.Context, it *record.InboxItem, t todobook.Todo, canonicalURL, envelope string, pending *ForwardRecord, wait bool, checks ...func() bool) Delivery {
	return b.deliver(ctx, it, t, canonicalURL, envelope, pending, wait, func() bool {
		return len(checks) == 0 || checks[0]()
	})
}

func (b *Bridge) deliver(ctx context.Context, it *record.InboxItem, t todobook.Todo, canonicalURL, envelope string, pending *ForwardRecord, wait bool, check func() bool) Delivery {
	ctx = devicelist.Live(models.WithoutRequestDeviceMemo(ctx))
	clientMsgID := ClientID(it.ID, t.ID, it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		clientMsgID = pending.ClientMsgID.String()
	}
	if it.Source == source.PostSource && it.Kind == inboxcontext.DeploymentSkipKind {
		mode := StalePRModeRead()
		if pending == nil && it.NowKey() != record.NowDoneMuted {
			mode = StalePRModeDeployment()
		}
		if blocked, d := b.host.StalePR(ctx, *it, t, canonicalURL, mode); d != nil {
			return *d
		} else if blocked {
			return Delivery{}
		}
	}
	if pending != nil && pending.Status == StatusFallback {
		return b.fallback(ctx, it, t, canonicalURL, envelope, pending.Reason, check, pending, RelayPhaseDirect())
	}
	if pending != nil && pending.MachineID != "" && pending.SessionID != "" {
		return b.retryUncertain(ctx, it, t, canonicalURL, envelope, *pending, clientMsgID, check)
	}
	if it.NowKey() == record.NowDoneMuted || t.Supervision != nil && t.Supervision.Parking() != nil {
		if !ForwardWakesSupervisor(it.Kind, canonicalURL, needsUserWake(t), wait, PRStatusUrgent(todobook.PrFacts(t, canonicalURL))) {
			return Delivery{status: StatusVisible, commitLedger: true, reason: "read-only PR activity stays in the Inbox while parked"}
		}
		if _, _, _, announced := b.host.RelayNotice(ctx, RelayPhasePeek(), t, "", "", "", canonicalURL, "", "", check); announced {
			return coalescedDelivery()
		}
		return b.fallback(ctx, it, t, canonicalURL, envelope, todobook.ReviewParked, check, nil, RelayPhaseAnnounce())
	}
	found, c, _, reason, _ := b.host.BoundAgent(ctx, t, "", "")
	if !found {
		return b.fallbackOrKeepVisible(ctx, it, t, canonicalURL, envelope, reason, wait, check, nil)
	}
	if c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" {
		return b.fallbackOrKeepVisible(ctx, it, t, canonicalURL, envelope, "the bound Agent is stopped", wait, check, nil)
	}
	working := c.Status == proto.StatusWorking || c.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	text, err := b.host.BudgetForward(sctx, c.MachineID, c.SessionID, clientMsgID, *it, canonicalURL, envelope)
	if err != nil {
		return Delivery{status: StatusFailed, reason: err.Error()}
	}
	intent := ForwardRecord{
		InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(t.ID), Last: it.Last, CanonicalURL: canonicalURL,
		Status: statusUncertain, MachineID: wireids.MachineID(c.MachineID), SessionID: wireids.SessionID(c.SessionID), ClientMsgID: wireids.ClientMsgID(clientMsgID), ForwardedAt: time.Now().UTC(),
	}
	if !b.begin(ctx, intent, func() bool { return check() && b.TargetCurrent(ctx, t, c, check) }) {
		return Delivery{}
	}
	unknown, err := b.host.SendAgent(sctx, c.MachineID, c.SessionID, text, clientMsgID)
	if err != nil {
		if unknown {
			return Delivery{status: statusUncertain, machineID: c.MachineID, sessionID: c.SessionID, clientMsgID: clientMsgID, reason: textfmt.Clip(textfmt.OneLine(err.Error()), 240), uncertain: true}
		}
		if b.receipts.Intent(ctx, b.store, intent, false) != nil {
			return Delivery{}
		}
		return b.fallbackOrKeepVisible(ctx, it, t, canonicalURL, envelope, textfmt.Clip(textfmt.OneLine(err.Error()), 240), wait, check, nil)
	}
	status := StatusSent
	if working {
		status = StatusQueued
	}
	return Delivery{status: status, machineID: c.MachineID, sessionID: c.SessionID, clientMsgID: clientMsgID, commitLedger: true}
}

func (b *Bridge) fallbackOrKeepVisible(ctx context.Context, it *record.InboxItem, t todobook.Todo, url, envelope, reason string, wait bool, check func() bool, pending *ForwardRecord) Delivery {
	if !ForwardWakesSupervisor(it.Kind, url, needsUserWake(t), wait, PRStatusUrgent(todobook.PrFacts(t, url))) {
		return Delivery{status: StatusVisible, commitLedger: true, reason: "read-only PR activity stays in the Inbox"}
	}
	return b.fallback(ctx, it, t, url, envelope, reason, check, pending, RelayPhaseDirect())
}

func (b *Bridge) retryUncertain(ctx context.Context, it *record.InboxItem, t todobook.Todo, canonicalURL, envelope string, pending ForwardRecord, clientMsgID string, check func() bool) Delivery {
	stay := func(reason string) Delivery {
		return Delivery{status: statusUncertain, machineID: pending.MachineID.String(), sessionID: pending.SessionID.String(), clientMsgID: clientMsgID, wasResume: pending.WasResume, reason: textfmt.Clip(textfmt.OneLine(reason), 240), uncertain: true}
	}
	wait := func(reason string, temporary bool) Delivery {
		if !temporary || time.Since(pending.ForwardedAt) >= 3*time.Minute {
			b.NoticeUnconfirmed(ctx, t, it, pending, canonicalURL, check)
		}
		return stay(reason)
	}
	if !slices.ContainsFunc(t.Agents, func(a todobook.TodoAgent) bool {
		return a.MachineID == pending.MachineID.String() && a.SessionID == pending.SessionID.String() && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == ""
	}) {
		return wait("original binding removed", false)
	}
	if todobook.TodoParking(t) != nil || it.NowKey() == record.NowDoneMuted {
		return wait("waiting for the original task to resume", true)
	}
	found, matched, device, _, unreachable := b.host.BoundAgent(ctx, t, pending.MachineID.String(), pending.SessionID.String())
	if !found || matched.MachineID != pending.MachineID.String() || matched.SessionID != pending.SessionID.String() {
		return wait("waiting for the original Agent binding", unreachable)
	}
	envelope, err := b.host.BudgetForward(ctx, matched.MachineID, matched.SessionID, clientMsgID, *it, canonicalURL, envelope)
	if err != nil {
		return stay(err.Error())
	}
	stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
	if stopped {
		if !pending.WasResume {
			return wait("original session stopped", true)
		}
		if err := b.host.ResumeAgent(ctx, t, device, matched, canonicalURL, envelope, clientMsgID, check); err != nil {
			return stay(err.Error())
		}
		return Delivery{status: StatusResumed, machineID: matched.MachineID, sessionID: matched.SessionID, clientMsgID: clientMsgID, commitLedger: true}
	}
	working := matched.Status == proto.StatusWorking || matched.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	if !check() || !b.TargetCurrent(ctx, t, matched, check) {
		return stay("task changed before retry")
	}
	if _, err := b.host.SendAgent(sctx, matched.MachineID, matched.SessionID, envelope, clientMsgID); err != nil {
		return stay(err.Error())
	}
	status := StatusSent
	if working {
		status = StatusQueued
	}
	return Delivery{status: status, machineID: matched.MachineID, sessionID: matched.SessionID, clientMsgID: clientMsgID, commitLedger: true}
}

// coalescedDelivery settles an event whose PR change the PR-status route already announced.
func coalescedDelivery() Delivery {
	return Delivery{status: StatusFallback, reason: "coalesced with the PR-status route", commitLedger: true, coalesced: true}
}

func (b *Bridge) fallback(ctx context.Context, it *record.InboxItem, t todobook.Todo, canonicalURL, envelope, reason string, check func() bool, pending *ForwardRecord, phase RelayPhase) Delivery {
	reason = textfmt.Clip(textfmt.OneLine(reason), 240)
	machineID, convID, _ := b.host.Supervisor(ctx, t)
	if pending != nil && (pending.SessionID.String() != convID || pending.MachineID.String() != machineID) {
		b.NoticeUnconfirmed(ctx, t, it, *pending, canonicalURL, check)
		return Delivery{}
	}
	if machineID == "" || convID == "" {
		return Delivery{status: StatusFailed, reason: reason + " (no supervising conversation)", commitLedger: false}
	}
	key := FallbackClientID(it.ID, t.ID, it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		key = pending.ClientMsgID.String()
	}
	envelope, err := b.host.BudgetForward(ctx, machineID, convID, key, *it, canonicalURL, envelope)
	if err != nil {
		if pending != nil {
			return Delivery{uncertain: true}
		}
		return Delivery{status: StatusFailed, reason: err.Error()}
	}
	intent := ForwardRecord{
		InboxItemID: wireids.InboxItemID(it.ID), TodoID: wireids.TodoID(t.ID), Last: it.Last, CanonicalURL: canonicalURL,
		Status: StatusFallback, MachineID: wireids.MachineID(machineID), SessionID: wireids.SessionID(convID), ClientMsgID: wireids.ClientMsgID(key), Reason: reason, ForwardedAt: time.Now().UTC(),
	}
	if pending == nil && !b.begin(ctx, intent, check) {
		return Delivery{}
	}
	accepted, failReason, ambiguous, coalesced := b.host.RelayNotice(ctx, phase, t, machineID, convID, key, canonicalURL, reason, envelope, check)
	if coalesced {
		return coalescedDelivery()
	}
	if !accepted {
		if pending != nil || ambiguous {
			return Delivery{uncertain: true}
		}
		if err := b.receipts.Intent(ctx, b.store, intent, false); err != nil {
			b.host.Logf("inbox: withdraw rejected relay: %v", err)
		}
		if failReason == "" {
			return Delivery{}
		}
		return Delivery{status: StatusFailed, reason: reason + " (" + failReason + ")"}
	}
	return Delivery{status: StatusFallback, machineID: machineID, sessionID: convID, reason: reason, commitLedger: true}
}
