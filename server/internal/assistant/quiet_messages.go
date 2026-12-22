package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
	"maps"
	"net/http"
	"slices"
	"time"
)

const quietMessageBodyMax = 32 << 10 // 32 KiB JSON body limit

func (s *Service) quietMessageRoutes() {
	s.handle(assistantwire.RouteConversationQuietMessages, s.serveQuietMessage)
	s.handle(assistantwire.RouteConversationRelaysDeliver, keptwatch.DeliverHandler(s.deliverKeptRelays))
}

func (s *Service) serveQuietMessage(w http.ResponseWriter, r *http.Request) {
	caller, authErr := keptwatch.AuthorizeQuietMessageHTTP(r)
	if authErr != nil {
		keptwatch.WriteQuietMessageError(w, authErr)
		return
	}
	var in assistantwire.QuietMessageRequest
	if err := decodeBody(w, r, &in, quietMessageBodyMax); err != nil {
		keptwatch.WriteQuietMessageError(w, keptwatch.NewQuietMessageError(http.StatusBadRequest, "invalid_params", err.Error(), 0))
		return
	}
	res, qerr := s.postQuietMessage(r.Context(), r.PathValue("id"), in, caller)
	if qerr != nil {
		keptwatch.WriteQuietMessageError(w, qerr)
		return
	}
	status := http.StatusAccepted
	if res.Deduplicated {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(res)
}

func (s *Service) postQuietMessage(ctx context.Context, rawTargetID string, in assistantwire.QuietMessageRequest, caller keptwatch.QuietCaller) (assistantwire.QuietMessageReceipt, *keptwatch.QuietMessageError) {
	targetID, text, fromTitle, idempotencyKey, fromMachine, fromSession, qerr := keptwatch.ValidateQuietMessageInput(rawTargetID, in, validSessionID, s.canonical)
	if qerr != nil {
		return assistantwire.QuietMessageReceipt{}, qerr
	}
	cfg := s.settings(ctx)
	if targetID == "main" {
		if cfg.Main == "" {
			return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "main conversation not found", 0)
		}
		targetID = cfg.Main
	}
	if d, known, ok := s.directionSnapshot(ctx, targetID); ok && known && d.Outside != nil {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusConflict, "direction_no_conversation", "outside direction has no Persona conversation to receive quiet messages", 0)
	}
	machine, c, ok := s.findQuietTargetSession(ctx, targetID, cfg.mainRouteMachine())
	_, guest, gerr := s.guestOf(ctx, machine, targetID)
	space, spaceKnown := "", true
	if caller.Scoped() {
		space, spaceKnown = s.logicalHistory().ConversationRowSpace(ctx, c)
	}
	qerr = keptwatch.CheckQuietTarget(assistantwire.QuietMessageTarget{
		Found: ok, Machine: machine, Assistant: c.Assistant, Pane: c.PaneID != "", Deleted: c.IsDeleted(),
		Archived: c.Archived || s.isArchived(targetID), Guest: gerr != nil || guest,
		Aside: s.isAside(ctx, targetID), Room: s.isRoom(targetID), Background: s.isBackgroundSession(ctx, targetID),
		PlaceholderInactive: c.LogicalPlaceholder && !s.logicalHistory().IsZeroTurnPlaceholderConversation(ctx, machine, targetID),
		SpaceKnown:          spaceKnown, Space: space, Hidden: caller.IsExtension() && s.extensionHidesConversation(ctx, c),
	}, caller.Scoped())
	if qerr != nil {
		return assistantwire.QuietMessageReceipt{}, qerr
	}
	fromID := caller.DefaultFrom()
	if fromMachine != "" && fromSession != "" {
		fromID = fromMachine + "/" + fromSession
	}
	if fromTitle == "" {
		fromTitle = keptwatch.ResolveFromTitle(ctx, fromMachine, fromSession, caller.DefaultTitle(), caller.Scoped(), caller.IsExtension(),
			s.session, s.logicalHistory().ConversationRowSpace, s.extensionHidesConversation)
	}
	now := s.quietMessages.Clock()
	if idempotencyKey != "" {
		qCount, expAt, dup, stateOK := s.isExternalQuietDuplicate(targetID, idempotencyKey, now)
		if !stateOK {
			return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusServiceUnavailable, "relay_unavailable", "quiet-message state could not be read; try again shortly", 0)
		}
		if dup {
			return keptwatch.QuietReceipt(targetID, qCount, expAt, true), nil
		}
	}
	rateTok, RetryAfter, limited := s.quietMessages.Reserve(caller.RateKey(), targetID, now)
	if limited {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusTooManyRequests, "rate_limited", "too many quiet messages posted recently; try again later", RetryAfter)
	}
	state := ""
	if caller.IsExtension() {
		state = "extension"
	}
	msg := relayMsg{
		OnceID:    idempotencyKey,
		From:      fromID,
		FromTitle: fromTitle,
		Tool:      externalQuietTool,
		State:     state,
		Text:      text,
		At:        now,
	}
	qCount, expAt, dup, err := s.keepRelayLaterWithStatus(targetID, msg, now)
	if err != nil {
		s.quietMessages.Refund(rateTok)
		if errors.Is(err, errRelayLaterQueueFull) {
			return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusTooManyRequests, "rate_limited", "conversation's quiet-message queue is full with internal relays; try again after its next turn", 60)
		}
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusServiceUnavailable, "relay_unavailable", "quiet-message state could not be saved; try again shortly", 0)
	}
	if dup {
		s.quietMessages.Refund(rateTok)
		return keptwatch.QuietReceipt(targetID, qCount, expAt, true), nil
	}
	if s.hub != nil {
		s.publish(ctx)
	}
	return keptwatch.QuietReceipt(targetID, qCount, expAt, false), nil
}

func (s *Service) findQuietTargetSession(ctx context.Context, targetID, preferred string) (string, proto.Session, bool) {
	devices := s.devices(ctx)
	ids := make([]string, 0, len(devices))
	for _, d := range devices {
		ids = append(ids, d.ID)
	}
	return keptwatch.FindTargetSession(ctx, targetID, preferred, ids, s.canonical, s.sessions, s.findSession)
}

// quietMessageNode handles the local node.sock RPC conversation.quiet_send.
func (s *Service) quietMessageNode(ctx context.Context, machine string, in assistantwire.QuietSendRequest) assistantwire.QuietSendReply {
	caller := keptwatch.NodeQuietCaller("cli:"+cmp.Or(s.canonical(machine), "local"), "external:cli")
	res, qerr := s.postQuietMessage(ctx, in.ConversationID.String(), keptwatch.QuietSendToMessageRequest(in), caller)
	return keptwatch.QuietSendNodeReply(res, qerr)
}

func quietSendNodeInvalidReply(message string) assistantwire.QuietSendReply {
	return keptwatch.QuietSendNodeReply(assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusBadRequest, "invalid_params", message, 0))
}

// daemonAlertNode handles conversation.daemon_alert after the node's localOwner check. All policy is in daemonalert;
// this method only supplies one profile/target snapshot and the existing relay adapter.
func (s *Service) daemonAlertNode(ctx context.Context, machine string, in assistantwire.DaemonAlertRequest) assistantwire.DaemonAlertReply {
	return daemonalert.Post(ctx, in, &s.relays.daemonAlerts, daemonAlertHost{s: s, machine: machine, cfg: s.settings(ctx)})
}

// daemonAlertHost adapts the narrow policy port to target reads and the existing relay queue. It holds one settings
// snapshot so authorization and delivery agree on main and the allowlist.
type daemonAlertHost struct {
	s       *Service
	machine string
	cfg     Settings
}

// Resolve reads only existing state. It never creates, starts, restarts or unarchives a conversation.
func (h daemonAlertHost) Resolve(ctx context.Context, id string) (assistantwire.DaemonAlertTarget, *assistantwire.DaemonAlertRejection) {
	s := h.s
	machine, c, ok := s.findQuietTargetSession(ctx, id, cmp.Or(h.machine, h.cfg.mainRouteMachine()))
	t := assistantwire.DaemonAlertTarget{ID: wireids.ConversationID(id), Machine: wireids.MachineID(machine), MainID: wireids.ConversationID(h.cfg.Main), Allowed: daemonalert.NormalizeTargets(h.cfg.DaemonAlertTargets)}
	if !ok || machine == "" {
		return t, nil
	}
	var stateErr error
	archives, aerr := s.archiveSnapshot(ctx)
	stateErr = errors.Join(stateErr, aerr)
	_, deleted, derr := s.deletedConversation(ctx, machine, id)
	stateErr = errors.Join(stateErr, derr)
	t.Found, t.Assistant, t.Pane = true, c.Assistant, c.PaneID != ""
	t.Deleted = c.IsDeleted() || deleted
	t.Archived = c.Archived || archives[id] != nil
	if _, guest, gerr := s.guestOf(ctx, machine, id); gerr != nil {
		stateErr = errors.Join(stateErr, gerr)
	} else if guest {
		t.Guest = true
	}
	_, aside, asideKnown, _ := s.asideParent(ctx, machine, id)
	t.Aside = aside
	if !asideKnown {
		stateErr = errors.Join(stateErr, errors.New("conversation origin state could not be read"))
	}
	t.Background, t.Room = s.isBackgroundSession(ctx, id), s.isRoom(id)
	t.PlaceholderInactive = c.LogicalPlaceholder && !s.logicalHistory().IsZeroTurnPlaceholderConversation(ctx, machine, id)
	d, known, loaded := s.directionSnapshot(ctx, id)
	if !loaded {
		stateErr = errors.Join(stateErr, errors.New("direction state could not be read"))
	}
	if known && d.Outside != nil {
		t.Outside = true
	}
	seat, active := s.activeSupervisor(ctx, id)
	if active {
		t.DirectionSupervisor = seat.IsDirection() && seat.Space == ""
		t.Space = seat.IsSpace() || seat.Space != ""
		if len(seat.Outside) > 0 && string(seat.Outside) != "null" {
			t.Outside = true
		}
	}
	space, spaceKnown := s.logicalHistory().ConversationRowSpace(ctx, c)
	t.SpaceKnown = spaceKnown
	t.Space = t.Space || space != ""
	if stateErr != nil {
		return t, daemonalert.Unavailable("target_state_unavailable", stateErr.Error())
	}
	return t, nil
}
func (h daemonAlertHost) Deliver(ctx context.Context, target assistantwire.DaemonAlertTarget, in assistantwire.DaemonAlertMessage) (assistantwire.DaemonAlertDelivery, *assistantwire.DaemonAlertRejection) {
	s := h.s
	targetID, targetMachine := target.ID.String(), target.Machine.String()
	c, ok := s.session(ctx, targetMachine, targetID)
	archives, aerr := s.archiveSnapshot(ctx)
	_, deleted, derr := s.deletedConversation(ctx, targetMachine, targetID)
	if stateErr := errors.Join(aerr, derr); stateErr != nil {
		return assistantwire.DaemonAlertDelivery{}, daemonalert.Unavailable("target_state_unavailable", stateErr.Error())
	}
	if !ok || c.IsDeleted() || deleted || c.Archived || archives[targetID] != nil {
		return assistantwire.DaemonAlertDelivery{}, daemonalert.Failed("target_not_found", "active conversation not found")
	}
	msg := relayMsg{From: in.Source, FromTitle: in.SourceTitle, Tool: assistantwire.DaemonAlertTool, Key: in.Key, Title: in.Title, State: in.Severity, Text: in.Text, At: s.relays.clock().UTC()}
	delivery, err := s.deliverObservedEvent(ctx, targetMachine, targetID, c, msg, observedEventOptions{
		method: assistantwire.MethodConversationDaemonAlert, logFrom: "daemon alert " + in.Source,
		goneCode: assistantwire.CodeConversationNotFound, targeted: true, replace: true,
		queueMost: daemonalert.QueueMost,
	})
	if err != nil {
		return assistantwire.DaemonAlertDelivery{}, daemonalert.DeliveryRejection(err)
	}
	return assistantwire.DaemonAlertDelivery{Status: assistantwire.DaemonAlertStatus(delivery), QueuedCount: s.queuedFor(targetID)}, nil
}

// deliverKeptRelays moves a snapshot as one owner-requested notice, preserving the kept provenance block.
func (s *Service) deliverKeptRelays(ctx context.Context, id string) (int, error) {
	machine, c, ok := s.findQuietTargetSession(ctx, id, s.settings(ctx).mainRouteMachine())
	if !ok || machine == "" || !c.Assistant || c.PaneID != "" || c.IsDeleted() || c.Archived || s.isArchived(id) {
		return 0, &rpc.Error{Code: "not_found", Message: "conversation not found"}
	}
	if _, guest, err := s.guestOf(ctx, machine, id); err != nil || guest {
		return 0, &rpc.Error{Code: "permission_denied", Message: "conversation is not owned here"}
	}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return 0, errors.New("cannot read kept relays")
	}
	now := time.Now().UTC()
	var waits schedule.DelayedWaitDoc
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, schedule.DelayedWaitsKey, &waits); err != nil {
			b.mu.Unlock()
			return 0, err
		}
	}
	if b.draining[id] || b.laterTrack.HasOwnerInFlight(id, now) {
		b.mu.Unlock()
		return 0, &rpc.Error{Code: "conflict", Message: "relay delivery is already in flight; retry after it completes"}
	}
	if ls := s.relayLaterStore(); ls != nil {
		expired, noted := s.pruneRelayLaterConvLocked(id, now)
		if len(expired) > 0 {
			s.deleteRelayLaterBestEffortLocked(ls, expired, nil, noted)
		}
	} else {
		s.pruneRelayLaterLocked(now)
	}
	items := slices.Clone(b.st.Later[id])
	if len(items) == 0 {
		b.mu.Unlock()
		go s.drainConversations(machine, []string{id})
		return 0, nil
	}
	for _, carry := range b.st.LaterSends {
		if slices.ContainsFunc(carry.Items, func(m relayMsg) bool {
			return slices.ContainsFunc(items, func(item relayMsg) bool { return sameKept(m, item) })
		}) {
			b.mu.Unlock()
			return 0, &rpc.Error{Code: "conflict", Message: "kept relays are reserved by another delivery"}
		}
	}
	carry := buildRelayLaterSend(items, s.location(ctx), answerLanguage(s.hello(ctx).Locale))
	msg := relayMsg{Tool: keptwatch.Tool, FromTitle: "Persona", Text: carry.Text, At: now, QueuedAt: now, Owner: true, Depth: len(b.st.Queue[id]) + 1}
	next := cloneRelayState(b.st)
	next.Later, next.LaterSends = maps.Clone(b.st.Later), maps.Clone(b.st.LaterSends)
	if consumed := scheduledrun.CollectConclusionOnceIDs(items, relayMsgTool, relayMsgOnceID); len(consumed) > 0 {
		next.ConsumedConclusions = scheduledrun.RecordConsumedConclusions(next.ConsumedConclusions, consumed, now, now.Add(-relayLaterKeep))
	}
	next.Queue[id] = append(next.Queue[id], msg)
	delete(next.Later, id)
	var err error
	if s.relayLaterStore() == nil {
		_, err = s.commitRelayLocked(ctx, next)
	} else if store, ok := s.store().(keptwatch.PromotionStore); ok {
		ids := make([]int64, 0, len(items))
		for _, m := range items {
			ids = append(ids, m.LaterID)
		}
		persisted := next
		persisted.Later, persisted.LaterSends = nil, nil
		var raw []byte
		raw, err = json.Marshal(persisted)
		if err == nil {
			var saved bool
			var rev int64
			rev, saved, err = store.PromoteRelayLater(ctx, id, ids, b.rev, raw)
			if err == nil && !saved {
				err = &rpc.Error{Code: "conflict", Message: "relay queue changed; retry delivery"}
			}
			if err == nil {
				b.st, b.persisted, b.rev = next, cloneRelayState(persisted), rev
			}
		}
	} else {
		err = errors.New("atomic relay promotion unavailable")
	}
	if err != nil {
		b.loaded = false
		b.mu.Unlock()
		return 0, err
	}
	var senders []string
	for _, m := range items {
		if m.DeferredWake && !slices.Contains(senders, m.From) {
			senders = append(senders, m.From)
		}
		if (m.Tool == externalQuietTool || m.Tool == scheduledrun.CardRoutineDone || m.Tool == cardScheduleFailed) && m.OnceID != "" {
			b.laterTrack.MarkConsumed(id, m.OnceID, now)
		}
	}
	b.mu.Unlock()
	s.markConsumedConclusions(ctx, items)
	s.cancelFanoutWakes(context.WithoutCancel(ctx), id, senders)
	for _, wait := range waits.Waits {
		if wait.Fanout != nil && wait.Fanout.Target == id && slices.Contains(senders, wait.Fanout.Sender) {
			s.sendFanout.stopTimer(wait.ID)
		}
	}
	s.publish(context.WithoutCancel(ctx))
	go s.drainConversations(machine, []string{id})
	return len(items), nil
}
