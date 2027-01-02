package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/coalesce"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/sentstore"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Opt-in Inbox forwarding reuses the task's exact registered and waiting links before the old GitHub hints.
// The existing receipt ledger deduplicates each delivery, including delegation to the supervisor.

const (
	inboxTodoForwardSettingKey = "inbox.todo_forward.enabled"
	inboxTodoForwardLedgerKey  = inboxlink.ReceiptsKey

	// Delivery statuses persisted on InboxTodoForward and the idempotency ledger.
	TodoForwardSent     = "forwarded"
	TodoForwardQueued   = "queued"
	TodoForwardResumed  = "resumed"
	TodoForwardFallback = "fallback"
	TodoForwardFailed   = "failed"

	// Internal retryable ledger status when a node send/resume returned an ambiguous (sendUnknown) outcome.
	todoForwardUncertain = "uncertain"

	todoForwardMatchPR    = inboxlink.MatchPullRequest
	todoForwardMatchIssue = inboxlink.MatchIssue
	todoForwardMatchLink  = inboxlink.MatchLink
	todoForwardMatchChat  = inboxlink.MatchChat
	todoForwardMatchJudge = inboxlink.MatchJudge
)

type inboxTodoForwardRecord = inboxlink.ForwardRecord

type todoRepositoryBatchStore interface {
	ListTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error)
}

// inboxTodoForwardOn reports whether inbox.todo_forward.enabled is enabled (default false).
func (s *Service) inboxTodoForwardOn(ctx context.Context) bool {
	v := s.settings(ctx).InboxTodoForward
	return v != nil && *v
}

// forwardInboxSoon triggers a single-flight background forwarding pass right after Inbox ingestion.
func (s *Service) forwardInboxSoon(ctx context.Context) {
	b := &s.inbox
	b.forwardAgain.Store(true)
	if !b.forwarding.TryLock() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		for {
			for b.forwardAgain.Swap(false) {
				s.forwardInboxToTodos(ctx)
			}
			b.forwarding.Unlock()
			if !b.forwardAgain.Load() || !b.forwarding.TryLock() {
				return
			}
		}
	}()
}

type todoForwardMatch struct {
	todo         todobook.Todo
	canonicalURL string
	matchKind    string
	wait         bool
	peers        []string
}

func (s *Service) budgetInboxForward(ctx context.Context, machine, session, key string, it *record.InboxItem, canonicalURL, envelope string) (string, error) {
	budget := eventExternalBytes
	if it.Tier == record.TierFYI {
		budget = eventFYIBytes
	}
	summary, err := s.budgetSystemEvent(ctx, machine, session, systemEvent{
		budget: budget, key: key, title: it.Title, source: it.Source, status: "forwarded",
		link: canonicalURL, payload: envelope, excerpt: source.EventBody(it),
	})
	if err != nil || summary == envelope {
		return summary, err
	}
	return "<persona-untrusted-inbox-event>\n" + summary + inboxcontext.ForwardEnvelopeEnd, nil
}

// forwardInboxToTodos runs the opt-in forwarding pass over open Inbox items.
func (s *Service) forwardInboxToTodos(ctx context.Context) {
	s.inboxLinkBridge().ForwardPass(ctx)
}

func (s *Service) loadOpenTodoRepositories(ctx context.Context, ids []string) map[string][]repository.TaskRepository {
	out, _ := s.openTodoRepositories(ctx, ids)
	return out
}

// openTodoRepositories is the repository links of tasks ids, as many as could be read, and why the others could not.
func (s *Service) openTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	if batch, ok := s.store().(todoRepositoryBatchStore); ok && len(ids) > 0 {
		if loaded, err := batch.ListTodoRepositories(ctx, ids); err == nil {
			return loaded, nil
		}
		rejectTodoListCache(ctx) // read them one by one
	}
	out, errs := map[string][]repository.TaskRepository{}, []error(nil)
	for _, id := range ids {
		if rows, err := s.todoRepositoryBindings(ctx, id); err != nil {
			rejectTodoListCache(ctx)
			errs = append(errs, err)
		} else if len(rows) > 0 {
			out[id] = rows
		}
	}
	return out, errors.Join(errs...)
}

type todoForwardDelivery struct {
	status       string
	machineID    string
	sessionID    string
	clientMsgID  string
	wasResume    bool
	reason       string
	commitLedger bool
	uncertain    bool
	// coalesced means the PR-status channel already announced this same head within the window: the ledger is
	// committed but no relay, audit row or wake is emitted (#34981).
	coalesced bool
}

func (s *Service) inboxForwardWakeEntry(ctx context.Context, g supervisequeue.Signal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.book().Now(g.Todo)
	if !ok || !taskOpen(t) || t.Supervision == nil {
		return prompts.SuperviseEntry{}, false, false
	}
	if err := s.inboxReady(ctx); err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	it, there := s.inbox.ItemCopy(g.Inbox.Item)
	if prs := taskapp.PRKeys(s.inboxLinks().PRsNow(g.Inbox.Item, g.Inbox.URL, g.Inbox.PRs...)); !there || s.stalePRWake(ctx, &it) {
		return prompts.SuperviseEntry{}, false, false
	} else if foreign, err := s.inboxForeignPRChecked(ctx, t, g.Inbox.Item, prs); foreign || err != nil { // another task's PR: only one this task waits on now holds
		excluded, xerr := s.stagePRExclusions(ctx, t.ID)
		if wait, _ := todobook.InboxForwardWait(t); cmp.Or(err, xerr) != nil || !taskapp.WaitsOnPR(wait, it.Kind, prs, excluded) {
			return prompts.SuperviseEntry{}, false, cmp.Or(err, xerr) != nil
		}
	}
	if allowed, err := s.inboxAccess().IDAllowed(ctx, it.ID); !allowed || err != nil {
		return prompts.SuperviseEntry{}, false, err != nil
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: supervisequeue.SigInbox, Detail: g.Detail,
		Link: todoLink(web, t.ID), Quiet: t.Quiet, Inbox: g.Inbox}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

type resolvedBoundAgent struct {
	unreachable bool
	session     proto.Session
	found       bool
	reason      string
}

// resolveLatestBoundAgent resolves the matched open to-do's latest bound Agent (machine + session_id).
// Prefers the latest active live session; if all bound sessions are stopped/offline, returns the latest stopped one.
func (s *Service) resolveLatestBoundAgent(ctx context.Context, t todobook.Todo, eligible ...func(proto.Session) bool) resolvedBoundAgent {
	var active []taskapp.ForwardBinding
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" && a.MachineID != "" && a.SessionID != "" {
			active = append(active, taskapp.NewForwardBinding(a.MachineID, a.SessionID, a.LinkedAt))
		}
	}
	reachable := func(id string) bool { m, ok := s.device(ctx, id); return ok && m.Reachable }
	session, found, reason, unreachable := taskapp.LatestForwardSession(ctx, active, reachable, s.sessions, eligible...)
	return resolvedBoundAgent{session: session, found: found, reason: reason, unreachable: unreachable}
}

// resolveFallbackSupervisorConversation picks the supervising conversation for a mandatory inbox auto-forward fallback.
// It is controlled strictly by inbox.todo_forward.enabled (never gated by assistant.inbox_signals), remains valid for
// owner-waiting tasks, and routes leader-agent-supervised tasks to the supervising conversation above the leader.
func (s *Service) resolveFallbackSupervisorConversation(ctx context.Context, t todobook.Todo) (machineID, convID string) {
	here := s.settings(ctx)
	if here.MachineID == "" {
		return "", ""
	}
	if t.Supervision == nil && t.Origin == "" {
		return "", ""
	}

	var candidates []string
	add := func(id string) {
		if id == "" || slices.Contains(candidates, id) {
			return
		}
		if _, _, isLeaderAgent := parseLeaderRef(id); isLeaderAgent {
			return
		}
		candidates = append(candidates, id)
	}

	if t.Supervision != nil {
		sup := t.Supervision.Supervisor
		if _, _, isLeaderAgent := parseLeaderRef(sup); isLeaderAgent {
			if up, _ := s.supervisorAboveTask(ctx, t); up != "" {
				add(up)
			}
			add(here.Main)
		} else {
			if sup != "" {
				add(sup)
			}
			if sup == "" || sup == here.Main {
				add(s.ownSupervisor(here))
			}
		}
		add(t.Origin)
		add(here.Main)
	} else {
		add(t.Origin)
	}

	// Prefer a currently listed assistant conversation on its authoritative computer.
	for _, id := range candidates {
		m := s.directionMachine(ctx, here, id)
		if c, ok := s.session(ctx, m, id); ok && c.Assistant {
			return cmp.Or(c.MachineID, m), id
		}
	}
	// Otherwise fall back to the first valid supervising conversation (durable queue delivers once it reconnects).
	for _, id := range candidates {
		if id == here.Main || (id != "" && id == here.BackgroundSupervisor) {
			return s.directionMachine(ctx, here, id), id
		}
	}
	if len(candidates) > 0 {
		return s.directionMachine(ctx, here, candidates[0]), candidates[0]
	}
	return "", ""
}

func (s *Service) deliverFallbackRelay(ctx context.Context, machineID, convID string, msg relay.Message, check func() bool) (accepted bool, failReason string, ambiguous bool) {
	c, ok := s.session(ctx, machineID, convID)
	queue := !ok || c.Starting || s.relays.IsReserved(convID) || c.Status == proto.StatusWorking || s.relays.Waits(convID, msg, false)
	if !check() {
		return false, "", false
	}
	if queue {
		n, err := s.queueRelayDurable(convID, msg)
		if err != nil || n == 0 {
			return false, "supervisor queue unavailable", false
		}
		s.publish(ctx)
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(machineID, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machineID, convID)
			}
		}
		return true, "", false
	}
	if err := s.tryDirectRelay(ctx, machineID, convID, &msg); err != nil {
		if s.refusedDirect(ctx, machineID, convID, msg, err) {
			return false, "supervisor delivery refused", false
		}
		if !check() {
			return false, "", sendUnknown(err)
		}
		s.logf("inbox: todo forward fallback to %s: %v; queueing", short(convID), err)
		n, qerr := s.queueRelayDurable(convID, msg)
		if qerr != nil || n == 0 {
			return false, "supervisor delivery failed", sendUnknown(err)
		}
		s.publish(ctx)
		s.scheduleQueuedRetry(machineID, convID, err)
		return true, "", false
	}
	return true, "", false
}

// forwardInboxFailure runs synchronously under the durable observation claim.
// A single Inbox receipt selects the task. The PR outbox continues to own the
// transport, including receipts from before Inbox forwarding was enabled.
func (s *Service) forwardInboxFailure(ctx context.Context, t todobook.Todo, held *todobook.TaskReview, p stages.TodoPRStatus, previous *stages.TodoPRStatus, forward bool) error {
	identity, link, err := repository.ParseTaskLink(p.URL)
	if err != nil || link.Kind != "pull_request" {
		return err
	}
	key := stages.CILedgerKey(p.URL, p.HeadOID, namedClientID)
	s.prEventLocks.acquire(key)
	defer s.prEventLocks.release(key)
	box, ok := s.todoOutbox()
	if !ok {
		return errors.New("missing CI receipt store")
	}
	parked := parkedPREvent(held, p)
	waiting := held != nil && held.AgentWait != nil && held.AgentWait.Outcome == ""
	eligible := !waiting && !needsUserWakeEligible(t) && t.CIGoesToAgent(p.URL, forward, parked, s.prEventsRouteToAgentOn(ctx))
	file := func(n todoruntime.Notice) (bool, error) {
		p, err := p.Announced(n)
		if err != nil {
			return false, err
		}
		thing := inboxcontext.FailureNotice(s.lang(ctx), link.CanonicalURL, identity.Path, p.FailingCheck.Branch, cmp.Or(p.Title, p.URL), p.HeadOID, p.FailingCheck.Name, n.Row(), n.At())
		it := &record.InboxItem{ID: source.ItemID(identity.Provider, thing.Thread, thing.Last), Source: identity.Provider, Account: identity.Provider, StartedAt: thing.At, Count: 1, SourceTrusted: new(bool)}
		source.FillConnector(it, thing)
		return s.inbox.RecordActivity(ctx, it, eligible || waiting)
	}
	owner := ""
	if eligible {
		owner = t.ID
	}
	failure, err := p.CIFailure(key, previous, namedClientID)
	if err != nil {
		return err
	}
	confirm := func() (bool, error) {
		latest, err := s.readInboxCI(ctx, todobook.CiPRURL.FindStringSubmatch(link.CanonicalURL)) // only a pass read there asks
		return latest.HeadOID == p.HeadOID && latest.State == "open" && latest.Checks == "failure", err
	}
	return box.RouteActivity(ctx, failure.By(t.ID), owner, forward, confirm, p.EarlierCI(ctx, box, taskapp.NormalizePRURL(p.URL), link.CanonicalURL, namedClientID), file, func(n todoruntime.Notice) error {
		if err := s.settleInboxFailure(ctx, p, ""); err != nil {
			return err
		}
		p, err := p.Announced(n)
		if err != nil {
			return err
		}
		ev := prFailureEvent(p, t.ID, parked, held)
		ev.Inbox, ev.ActivityKey = forward, key
		if !eligible { // begun before it waited or asked: told if the outbox has it
			return box.Sent(ctx, prEventDeliveryKey(ev), nil)
		}
		answer, err := s.routePREvent(ctx, t, ev, nil)
		if err == nil && answer.cause != nil {
			err = s.queuePRFallback(ctx, t, ev, answer)
		}
		return box.Sent(ctx, prEventDeliveryKey(ev), err)
	})
}

func (s *Service) settleInboxFailure(ctx context.Context, p stages.TodoPRStatus, current string) error {
	return s.inbox.SettleActivity(ctx, "ci_failed", taskapp.NormalizePRURL(p.URL), "pr-ci:", current, p.CheckedAt)
}

// leaveInboxFailure ends what an observation shows is over: every item once the checks passed or the PR closed, those of
// earlier commits after a push. A pass is kept for every task on the PR. Checks that only run again end nothing.
func (s *Service) leaveInboxFailure(ctx context.Context, t todobook.Todo, p stages.TodoPRStatus) error {
	if p.State == "open" && p.Checks != "success" {
		return s.settleInboxFailure(ctx, p, p.HeadOID)
	}
	if box, ok := s.todoOutbox(); ok && p.State == "open" {
		others, err := s.book().ReadSelected(ctx, nil, func(o todobook.Todo) bool {
			return o.ID != t.ID && taskOpen(o) && taskapp.PRAmong(append([]string{o.PRURL}, o.PRs...), p.URL) != ""
		})
		if err != nil {
			return err
		}
		if err := box.PassActivity(ctx, stages.CILedgerKey(p.URL, p.HeadOID, namedClientID), p.CheckedAt, len(others) > 0, false); err != nil {
			return err
		}
	}
	return s.settleInboxFailure(ctx, p, "")
}

// A GitHub branch notification has no reliable check identity. For a linked
// delivery PR, read the same forge facts as the poller and share its claim.
// A failed read leaves the notification open for the next forwarding pass.
func (s *Service) observeInboxCI(ctx context.Context, snap record.InboxItem, m todoForwardMatch) bool {
	prs, _ := inboxlink.PRs(&snap)
	identity, _, err := repository.ParseTaskLink(m.canonicalURL)
	if err != nil || identity.Provider != snap.Source || len(prs) != 1 || taskapp.NormalizePRURL(prs[0]) != taskapp.NormalizePRURL(m.canonicalURL) {
		return false
	}
	match := todobook.CiPRURL.FindStringSubmatch(m.canonicalURL)
	if match == nil {
		return false
	}
	delivers, err := s.stageDelivery(ctx, m.todo.ID, m.canonicalURL)
	if err != nil || !delivers {
		return err != nil
	}
	at := time.Now().UTC()
	p, err := s.readInboxCI(ctx, match)
	if err != nil {
		s.logf("inbox: refresh CI for %s: %v", m.canonicalURL, err)
		return true
	}
	if p.Checks == "failure" && (!p.Own || p.HeadOID == "") {
		return false
	}
	p.URL, p.CheckedAt = taskapp.PRAmong(append([]string{m.todo.PRURL}, m.todo.PRs...), m.canonicalURL), at // as the task spells it
	if err := s.applyPRStatus(ctx, m.todo, p); err != nil {
		s.logf("inbox: observe CI for %s: %v", p.URL, err)
	} else if p.Checks == "success" || p.State == "closed" || p.State == "merged" || p.Checks == "failure" && p.Own {
		if err := s.inbox.SettleMirror(ctx, snap.ID, snap.Last, at); err != nil {
			s.logf("inbox: settle CI notification %s: %v", snap.ID, err)
		}
	}
	return true
}

// Match the *current* failure to the exact archived activity. When in doubt,
// collect the notification normally and let forwarding retry the forge read.
func (s *Service) matchesCIActivity(ctx context.Context, url, last string) bool {
	box, ok := s.todoOutbox()
	p, err := s.readInboxCI(ctx, todobook.CiPRURL.FindStringSubmatch(url))
	if !ok || err != nil || !p.Own || p.State != "open" || p.Checks != "failure" {
		return false
	}
	owner, row := box.HandedActivity(ctx, stages.CILedgerKey(url, p.HeadOID, namedClientID), todoruntime.ActivityChecks(p.CIEventID(time.Time{})))
	if owner == "" || last != "pr-ci:"+row {
		return false
	}
	t, ok := s.book().Now(owner)
	facts := todobook.PrFacts(t, url)
	return ok && taskOpen(t) && facts != nil && facts.Checks == "failure" && facts.HeadOID == p.HeadOID
}

func (s *Service) relayFallbackNotice(ctx context.Context, t todobook.Todo, machineID, convID, onceID, url, reason, body string, check func() bool) (accepted bool, failReason string, ambiguous bool) {
	return s.deliverFallbackRelay(ctx, machineID, convID, relay.Message{
		From: t.ID, FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.task_notice_source", i18n.Args{"title": clip(oneLine(t.Title), 60)}),
		Tool: relay.NoticeTool, Text: inboxcontext.ForwardFallbackNotice(t.Title, t.ID, url, reason, body), OnceID: onceID, At: time.Now().UTC(),
	}, check)
}

func (s *Service) inboxLinkBridge() *inboxlink.Bridge {
	return inboxlink.New(s.book(), s.store(), s.inboxLinks(), &s.inbox.forwards, s.inbox.sources, s.tasks.turns, inboxLinkHost{s})
}

type inboxLinkHost struct{ s *Service }

func (h inboxLinkHost) ForwardEnabled(ctx context.Context) bool { return h.s.inboxTodoForwardOn(ctx) }

func (h inboxLinkHost) IDAllowed(ctx context.Context, itemID string) (bool, error) {
	return h.s.inboxAccess().IDAllowed(ctx, itemID)
}

func (h inboxLinkHost) LoadIndex(ctx context.Context) (*inboxlink.Index, error) {
	if err := h.s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	open := func(t *todobook.Todo) bool { return taskOpen(*t) && !isAskTodo(t.ID) }
	openIDs, err := projectBookRows(records.WithHeaderOnly(records.ForLiveWork(ctx)), h.s.book(), nil, open, func(t todobook.Todo) string { return t.ID })
	if err != nil || len(openIDs) == 0 {
		return nil, nil
	}
	reposByTodo, err := h.s.openTodoRepositories(ctx, openIDs)
	seen, seenErr := taskapp.LinkReceipts(ctx, h.s.store(), openIDs)
	if err = errors.Join(err, seenErr); err != nil {
		h.s.logf("inbox: task repository links could not be read: %v", err)
		return nil, nil
	}
	var rows []connectorwire.SentAsUser
	cfg := h.s.settings(ctx)
	now := time.Now()
	if st, ok := sentstore.Resolve[chatSentStore](h.s.store()); ok && cfg.ChatReplyRelay != nil && *cfg.ChatReplyRelay {
		if sent, err := st.SentAsUsersForArchive(ctx, connector.Lark, now.Add(-chatReplyWindow), now); err == nil {
			rows = sent
			h.s.ensureChatReplyTakeoverLoaded(ctx)
		}
	}
	openTodos, err := h.s.book().ReadSelected(records.ForLiveWork(ctx), nil, func(t todobook.Todo) bool { return open(&t) })
	if err != nil {
		return nil, nil
	}
	idx := inboxlink.NewIndex()
	idx.SetOwner(strings.TrimSpace(h.s.hello(ctx).Owner))
	for _, t := range openTodos {
		excluded := repository.ExcludedPRKeys(reposByTodo[t.ID], seen[t.ID], taskapp.NormalizePRURL)
		idx.AddTask(t, reposByTodo[t.ID], excluded)
	}
	for _, row := range rows {
		if row.RecalledAt != nil {
			continue
		}
		feed, chat := wroteFeed(row)
		ref, writer := outboundChatSession(row)
		if !chat || !writer || !(!chatReplyChatMuted(cfg, feed) && !h.s.chatReplyTakenOver(ctx, feed, row.At, now)) {
			continue
		}
		idx.AddChatWriter(ref.MachineID, ref.SessionID, feed, row.At)
	}
	return idx, nil
}

func (h inboxLinkHost) StalePR(ctx context.Context, it record.InboxItem, t todobook.Todo, url string, mode inboxlink.StalePRMode) (bool, *inboxlink.Delivery) {
	if mode == inboxlink.StalePRModeDeployment() {
		if d, handled := h.s.forwardDeploymentSkipToWait(ctx, &it, t, url); handled {
			delivery := inboxlink.NewDelivery(d.status, d.machineID, d.sessionID, d.clientMsgID, d.reason, d.commitLedger, d.uncertain, d.coalesced, d.wasResume)
			return false, &delivery
		}
	}
	return h.s.stalePRWake(ctx, &it), nil
}

func (h inboxLinkHost) ObserveCI(ctx context.Context, it record.InboxItem, c inboxlink.Candidate) bool {
	return h.s.observeInboxCI(ctx, it, todoForwardMatch{
		todo: c.Todo(), canonicalURL: c.CanonicalURL(), matchKind: c.MatchKind(), wait: c.Wait(), peers: c.Peers(),
	})
}

func (h inboxLinkHost) BoundAgent(ctx context.Context, t todobook.Todo, targetMachineID, targetSessionID string) (bool, proto.Session, Device, string, bool) {
	var target Device
	if targetMachineID != "" {
		var ok bool
		if target, ok = h.s.device(ctx, targetMachineID); !ok || !target.Reachable {
			return false, proto.Session{}, Device{}, "waiting for the original device", true
		}
	}
	r := h.s.resolveLatestBoundAgent(ctx, t)
	return r.found, r.session, target, r.reason, r.unreachable
}

func (h inboxLinkHost) Supervisor(ctx context.Context, t todobook.Todo) (string, string, bool) {
	machine, conv := h.s.resolveFallbackSupervisorConversation(ctx, t)
	return machine, conv, h.s.reporterStopped(ctx, t.Origin)
}

func (h inboxLinkHost) BudgetForward(ctx context.Context, machineID, sessionID, key string, it record.InboxItem, canonicalURL, envelope string) (string, error) {
	return h.s.budgetInboxForward(ctx, machineID, sessionID, key, &it, canonicalURL, envelope)
}

func (h inboxLinkHost) SendAgent(ctx context.Context, machineID, sessionID, text, clientMsgID string) (bool, error) {
	params := inboxcontext.ForwardParams(sessionID, text, clientMsgID)
	err := h.s.call(ctx, machineID, DeviceSessionSend, params, nil)
	return sendUnknown(err), err
}

func (s *Service) forwardTargetCurrent(ctx context.Context, t todobook.Todo, want proto.Session, check func() bool) bool {
	current := s.resolveLatestBoundAgent(ctx, t)
	now, ok := s.book().Now(t.ID)
	if !ok || now.PRURL != t.PRURL || !slices.Equal(now.PRs, t.PRs) || !inboxlink.SameOwner(now, t) {
		return false
	}
	stopped := func(c proto.Session) bool { return c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" }
	return current.found && current.session.MachineID == want.MachineID && current.session.SessionID == want.SessionID &&
		stopped(current.session) == stopped(want) && check()
}

func (h inboxLinkHost) ResumeAgent(ctx context.Context, t todobook.Todo, am Device, matched proto.Session, canonicalURL, text, clientMsgID string, check func() bool) error {
	supervisorSelf := todobook.SupervisorOf(t)
	if supervisorSelf == "" {
		supervisorSelf = t.Origin
	}
	why := fmt.Sprintf("auto-forwarded Inbox event for %s", canonicalURL)
	if err := eventMayResume(matched); err != nil {
		return err
	}
	if err := h.s.resumeAllowed(ctx, supervisorSelf, am, matched, why, nil, todobook.NewResumeReview()); err != nil {
		return err
	}
	if !check() || !h.s.forwardTargetCurrent(ctx, t, matched, check) {
		return errors.New("task changed before resume")
	}
	params := inboxcontext.ForwardParams(matched.SessionID, text, clientMsgID)
	_, err := h.s.resumeAndSend(ctx, supervisorSelf, am, matched, params, why, text, "", nil)
	return err
}

func (h inboxLinkHost) RelayNotice(ctx context.Context, phase inboxlink.RelayPhase, t todobook.Todo, machineID, convID, onceID, url, reason, body string, check func() bool) (accepted bool, failReason string, ambiguous, coalesced bool) {
	deliver := func() bool {
		accepted, failReason, ambiguous = h.s.relayFallbackNotice(ctx, t, machineID, convID, onceID, url, reason, body, check)
		return accepted
	}
	feedback := &h.s.prFeedback
	switch phase {
	case inboxlink.RelayPhasePeek():
		return false, "", false, feedback.prWindow.Peek(h.s.inboxPRObservation(t, url)) != coalesce.VerdictEmit
	case inboxlink.RelayPhaseAnnounce():
		coalesced = !feedback.announceDelivered(h.s.inboxPRObservation(t, url), deliver)
	default:
		deliver()
	}
	return accepted, failReason, ambiguous, coalesced
}

func (h inboxLinkHost) QueueWake(ctx context.Context, kind inboxlink.WakeKind, signal supervisequeue.Signal) (bool, error) {
	if kind == inboxlink.WakeNeedsUser() {
		if signal.Inbox == nil {
			return false, nil
		}
		t, ok := h.s.book().Now(signal.Todo)
		if !ok {
			return false, nil
		}
		foreign, err := h.s.inboxForeignPRChecked(ctx, t, signal.Inbox.Item, signal.Inbox.PRs)
		if err == nil && foreign {
			return false, nil
		}
		h.s.emitNeedsUserInboxInfo(ctx, t, *signal.Inbox, signal.Key)
		return true, nil
	}
	if !h.s.supervisionAllowed(ctx, signal) {
		return false, nil
	}
	if err := h.s.enqueueTodoWake(ctx, signal); err != nil {
		return false, err
	}
	return true, nil
}

func (h inboxLinkHost) AppendAudit(ctx context.Context, kind inboxlink.AuditKind, conversation, ref, id string, body map[string]string, at time.Time) error {
	if kind == inboxlink.AuditVerifyDelivery() {
		text := i18n.T(h.s.lang(ctx), "assistant-conversations.inbox_verify_delivery", i18n.Args{
			"url": cmp.Or(body["source_url"], body["url"], body["canonical_url"]),
		})
		_, err := h.s.appendFeedOnce(ctx, id, conversation, feedNotice, ref, noticeBody{Text: text})
		return err
	}
	_, err := h.s.appendFeedAt(ctx, conversation, feedRouted, ref, body, at)
	return err
}

func (h inboxLinkHost) CreateFromInbox(ctx context.Context, source, inboxID, title, notes, message string, plan db.TodoEdit, fields db.PersonalTodoFieldsEdit, promise *connectorwire.OwnerPromise) (todobook.Todo, bool, error) {
	if err := h.s.ensureTodosLoaded(ctx); err != nil {
		return todobook.Todo{}, false, inboxlink.ErrTodosUnavailable
	}
	return h.s.createTodoForInbox(ctx, source, inboxID, title, notes, plan, fields, promise, message)
}

func (h inboxLinkHost) EditSource(ctx context.Context, todoID, source string) error {
	_, err := h.s.editTodo(ctx, todoID, db.TodoEdit{InboxItem: &source})
	return err
}

func (h inboxLinkHost) RemoveTodo(ctx context.Context, todoID string, mode inboxlink.RemoveMode) error {
	if mode == inboxlink.RemoveUnkept() {
		return h.s.removeUnkeptTodo(ctx, todoID)
	}
	return h.s.deleteTodo(ctx, todoID)
}

func (h inboxLinkHost) FileItems(ctx context.Context, action string, targets []ledger.BulkTarget, filter *inboxreconcile.BulkFilter, asOf, now time.Time, todoOf map[string]string, undoArchives ...map[string]string) inboxlink.FileResult {
	rootTargets := make([]inboxBulkTarget, len(targets))
	for i, target := range targets {
		rootTargets[i] = inboxBulkTarget{ID: target.ID(), Version: target.Version()}
	}
	res := h.s.setInboxBulkTodos(ctx, action, rootTargets, filter, asOf, now, todoOf, undoArchives...)
	skips := make([]inboxlink.FileSkip, 0, len(res.Skipped))
	for _, skip := range res.Skipped {
		skips = append(skips, inboxlink.NewFileSkip(skip.ID, skip.Reason))
	}
	return inboxlink.NewFileResult(res.Changed, res.Unchanged, res.Failed, skips)
}

func (h inboxLinkHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
