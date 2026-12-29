package assistant

import (
	"context"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// Separate from the bounded receipt ledger: an unresolved send must survive
// a failed receipt write and must never be evicted by unrelated deliveries.
const forwardIntentKey = "inbox.todo_forward.pending"

func (s *Service) saveForwardIntent(ctx context.Context, rec inboxTodoForwardRecord, keep bool) bool {
	b := &s.inbox
	b.forwardStoreMu.Lock()
	defer b.forwardStoreMu.Unlock()
	b.forwardMu.Lock()
	next := maps.Clone(b.forwardPending)
	b.forwardMu.Unlock()
	key := inboxTodoForwardKey(rec.InboxItemID, rec.TodoID)
	if keep {
		if next == nil {
			next = make(map[string]inboxTodoForwardRecord)
		}
		next[key] = rec
	} else {
		delete(next, key)
	}
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, forwardIntentKey, next); err != nil {
			s.logf("inbox: persist pending forward: %v", err)
			return false
		}
	}
	b.forwardMu.Lock()
	b.forwardPending = next
	b.forwardMu.Unlock()
	return true
}

func (s *Service) beginForward(ctx context.Context, t Todo, rec inboxTodoForwardRecord, check func() bool) bool {
	conv := supervisorOf(t)
	if conv == "" {
		conv = t.Origin
	}
	if s.isLeaderRef(conv) {
		_, conv = s.resolveFallbackSupervisorConversation(ctx, t)
	}
	// Leave evidence even if the process exits immediately after the RPC.
	_, err := s.appendFeedOnce(ctx, namedClientID("inbox pending\n"+rec.ClientMsgID), conv, feedRouted, t.ID, map[string]string{
		"text":                "Inbox delivery awaiting confirmation: " + rec.CanonicalURL + " (" + rec.InboxItemID + ")",
		"from":                routedFromAssistant,
		"inbox_item":          rec.InboxItemID,
		"canonical_url":       rec.CanonicalURL,
		"machine_id":          rec.MachineID,
		"session_id":          rec.SessionID,
		"todo_forward_status": todoForwardUncertain,
	})
	if err != nil {
		s.logf("inbox: record pending delivery: %v", err)
		if s.externalInboxDB() != nil {
			return false
		}
	}
	if !s.saveForwardIntent(ctx, rec, true) {
		return false
	}
	if !check() {
		s.saveForwardIntent(ctx, rec, false)
		return false
	}
	return true
}

// Rebuild ownership after blocking operations. A new owner needs a new scan,
// never the envelope that was prepared for the previous one.
func (s *Service) forwardStillCurrent(ctx context.Context, f inboxlink.Forward, m todoForwardMatch, t Todo) bool {
	it := f.Item()
	if !s.inboxTodoForwardOn(ctx) {
		return false
	}
	if allowed, err := s.inboxItemModelAllowed(ctx, it.ID); err != nil || !allowed {
		return false
	}
	if m.matchKind == todoForwardMatchJudge {
		if !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), t.ID, it.ID, "") {
			return false
		}
	} else if taskapp.InboxLinkBlockedByTombstone(ctx, s.store(), t.ID, it.ID) {
		return false
	}
	idx := s.forwardIndex(ctx)
	if idx == nil {
		return false
	}
	live, ok := s.inbox.ItemCopy(it.ID)
	if !ok {
		return false
	}
	current, ok := idx.forwardMatch(inboxlink.SubjectOf(&live))
	if !ok || current.todo.ID != t.ID || current.canonicalURL != m.canonicalURL || current.wait != m.wait || current.matchKind != m.matchKind {
		return false
	}
	now, ok := s.todoNow(t.ID)
	if !ok || !taskOpen(now) || supervisorOf(now) != supervisorOf(t) || now.Origin != t.Origin ||
		(todoParking(now) == nil) != (todoParking(t) == nil) {
		return false
	}
	// A conflict describes a specific head. A newer observation of this PR
	// cannot invalidate a review comment or a different PR's notification.
	if live.Kind == "review_conflict" && live.Connector != nil && live.Connector.HeadOID != "" {
		superseded := func(p TodoPRStatus) bool {
			return normalizePRKey(p.URL) == normalizePRKey(live.Connector.URL) && p.CheckedAt.After(live.UpdatedAt) &&
				p.HeadOID != "" && p.HeadOID != string(live.Connector.HeadOID)
		}
		if now.PRStatus != nil && superseded(*now.PRStatus) || slices.ContainsFunc(now.OtherPRs, superseded) {
			return false
		}
	}
	return slices.EqualFunc(now.Agents, t.Agents, func(a, b TodoAgent) bool {
		return sameOwnerResultAgent(a, b) && a.StartError == b.StartError
	}) && s.inboxLinks().Stands(f, m.wait)
}

// Budgeting and persistence can outlast a connection or a session.
func (s *Service) forwardTargetCurrent(ctx context.Context, t Todo, want proto.Session) bool {
	current := s.resolveLatestBoundAgent(ctx, t)
	stopped := func(c proto.Session) bool { return c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" }
	return current.found && current.session.MachineID == want.MachineID && current.session.SessionID == want.SessionID &&
		stopped(current.session) == stopped(want)
}
