package assistant

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// #18675: a supervised coding task can end a mid-task turn with the runtime's whole-reply "No response requested."
// sentinel (a known stand-in emitted after an interrupted tool call or an OOM cascade) while its done_when criteria
// are still unmet. Without this recovery the deterministic judgment classifies the turn as not-done and the generic
// unsure path raises sigUnjudged, after which the task sits idle until a human sends a follow-up.
//
// The recovery is deliberately narrow and model-free:
//   - the sentinel is classified in taskDoneWithoutModel (done.go) via transcript.ReplyPlaceholder, and only when the
//     feature switch is on (so turning it off restores the legacy model-judged sigUnjudged path);
//   - a durable per-task episode budget (settings KV, no migration) allows at most sentinelRecoveryMaxNudgesDefault
//     automatic resume nudges;
//   - the supervision watch loads the budget document once per tick and only touches tasks that have an episode, so
//     the hot 30s path issues no per-task settings read;
//   - each nudge is sent through the supervised-task native send path (sendToTask, which resumes a stopped agent);
//   - when the budget is exhausted by another sentinel/abnormal stop, the existing user-level sigInterrupted signal
//     tells the owner with a sanitized cause (no new signal kind, so the shared routing/digest contracts are untouched).
//
// All read-modify-write of the shared budget document is serialized by superviseBook.sentinelMu and reloaded inside the
// critical section, so the judgment goroutine and the watch loop cannot lose another task's episode via a blind
// full-document overwrite. The episode is reset when the task reaches review/done/closed or a newer non-sentinel turn
// supersedes the armed one.

const sentinelRecoveryKey = "assistant.sentinel_recovery"

const (
	sentinelRecoveryMaxNudgesDefault = 2
	// sentinelRecoveryGapDefault is the minimum spacing between automatic nudges. Tests override the package var.
	sentinelRecoveryGapDefault = 60 * time.Second
	// sentinelRecoveryPromptMarker tags the hub's automatic resume instruction so logs and tests can identify it.
	sentinelRecoveryPromptMarker = "[sentinel-recovery]"
)

// sentinelRecoveryGap is the mutable spacing used by the planner (overridable in tests).
var sentinelRecoveryGap = sentinelRecoveryGapDefault

// sentinelEpisode is one recovery episode for a task, keyed by task id in the settings document.
type sentinelEpisode struct {
	// EpisodeKey identifies the originating sentinel stretch; a new episode starts after a reset.
	EpisodeKey string `json:"episode_key"`
	// WorkKey is the judged turn's work timestamp (the sig key).
	WorkKey string `json:"work_key,omitempty"`
	// Attempts is the number of resume nudges already sent (0..max).
	Attempts int `json:"attempts"`
	// Pending is set when a sentinel classification awaits the next watch tick to send a nudge.
	Pending bool `json:"pending,omitempty"`
	// Escalated is set once the exhaustion signal has been emitted durably.
	Escalated bool `json:"escalated,omitempty"`
	// LastAt is when the last nudge was sent.
	LastAt time.Time `json:"last_at,omitempty"`
	// LastMsgID is the stable client message id of the last nudge (idempotency/debug).
	LastMsgID string `json:"last_msg_id,omitempty"`
	// ReopenedAt is the task's ReopenedAt generation captured when the episode was armed (RFC3339Nano, "" when
	// nil). If the task is closed and later reopened, ReopenedAt changes and the stale episode is discarded instead
	// of nudging the reopened stretch without a new sentinel (#19627 review round 3 P2).
	ReopenedAt string `json:"reopened_at,omitempty"`
}

type sentinelRecoveryDoc map[string]sentinelEpisode

// sentinelRecoveryMaxNudges is the package-level cap used by tests and the settings accessor.
var sentinelRecoveryMaxNudges = sentinelRecoveryMaxNudgesDefault

// sentinelRecoveryEnabled reports whether the bounded recovery is on. The setting is unset means on (like the
// transient retry switch); an explicit false disables the deterministic classification and the planner, restoring the
// historical model-judged sigUnjudged behavior.
func (s *Service) sentinelRecoveryEnabled(ctx context.Context) bool {
	cfg := s.settings(ctx)
	if cfg.SentinelRecovery != nil && !*cfg.SentinelRecovery {
		return false
	}
	return true
}

func sentinelRecoveryCap(cfg Settings) int {
	if cfg.SentinelRecoveryMaxNudges != nil {
		n := *cfg.SentinelRecoveryMaxNudges
		if n < 1 {
			return 1
		}
		if n > 3 {
			return 3
		}
		return n
	}
	return sentinelRecoveryMaxNudges
}

// loadSentinelRecovery reads the budget document. A missing/unreadable document is an empty map (recovery is best
// effort; a read failure must not block supervision).
func (s *Service) loadSentinelRecovery(ctx context.Context) sentinelRecoveryDoc {
	doc := sentinelRecoveryDoc{}
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, sentinelRecoveryKey, &doc); err != nil {
			s.logf("sentinel recovery: load budget: %v", err)
		}
	}
	if doc == nil {
		doc = sentinelRecoveryDoc{}
	}
	return doc
}

// saveSentinelRecovery writes the whole document. Callers that need read-modify-write atomicity use
// mutateSentinelDoc instead.
func (s *Service) saveSentinelRecovery(ctx context.Context, doc sentinelRecoveryDoc) {
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := st.PutSetting(cctx, sentinelRecoveryKey, doc); err != nil {
			s.logf("sentinel recovery: save budget: %v", err)
		}
	}
}

// mutateSentinelDoc serializes a read-modify-write of the shared budget document across the judgment goroutine and the
// supervision watch loop. The mutator receives a freshly loaded document and returns whether it changed; the write is
// the blind PutSetting fallback (the process-local mutex makes in-process RMW atomic, matching the
// supervision_stalls_handled precedent).
func (s *Service) mutateSentinelDoc(ctx context.Context, mutate func(doc sentinelRecoveryDoc) bool) {
	b := &s.supervise
	b.sentinelMu.Lock()
	defer b.sentinelMu.Unlock()
	doc := s.loadSentinelRecovery(ctx)
	if !mutate(doc) {
		return
	}
	s.saveSentinelRecovery(ctx, doc)
}

// noteSentinelTurn is called from superviseJudged when the gated deterministic classifier flagged a sentinel final
// reply. It records/advances the episode budget but performs no RPC under the judgment lock: the watch planner sends
// nudges. Returns true when the caller should suppress the generic stop signal (the recovery owns this turn).
func (s *Service) noteSentinelTurn(ctx context.Context, t Todo, work time.Time) bool {
	if !s.sentinelRecoveryEnabled(ctx) || t.DoneAt != nil || t.Supervision == nil {
		return false
	}
	state := t.Supervision.state(t)
	if state == reviewPending || state == reviewNeedsUser || state == reviewParked || state == reviewUserCheck || state == reviewTimedOut {
		return false
	}
	workKey := work.UTC().Format(time.RFC3339Nano)
	reopenedGen := ""
	if t.ReopenedAt != nil {
		reopenedGen = t.ReopenedAt.UTC().Format(time.RFC3339Nano)
	}
	owned := false
	s.mutateSentinelDoc(ctx, func(doc sentinelRecoveryDoc) bool {
		id := t.ID
		ep := doc[id]
		// A sentinel on a new stretch after the previous episode was escalated starts a fresh episode.
		if ep.Escalated && ep.EpisodeKey != workKey {
			ep = sentinelEpisode{}
		}
		if ep.EpisodeKey == "" {
			ep.EpisodeKey = workKey
		}
		ep.WorkKey = workKey
		ep.ReopenedAt = reopenedGen
		ep.Pending = true
		doc[id] = ep
		owned = true
		return true
	})
	return owned
}

// clearSentinelRecovery drops the episode for a task once it reaches a terminal/review state or closes.
func (s *Service) clearSentinelRecovery(ctx context.Context, todoID string) {
	s.mutateSentinelDoc(ctx, func(doc sentinelRecoveryDoc) bool {
		if _, ok := doc[todoID]; !ok {
			return false
		}
		delete(doc, todoID)
		return true
	})
}

// pruneSentinelRecovery removes episodes for tasks that are no longer open (completed, cancelled or deleted). The
// supervision watch skips finished tasks before the per-task planner runs, so without this sweep-level prune the
// shared settings document would accumulate one object per task that ever hit the sentinel for the hub's lifetime
// (#19627 review round 4 P2). It follows the same openIDs convention as pruneHandledStalls.
func (s *Service) pruneSentinelRecovery(ctx context.Context, openIDs map[string]bool) {
	if openIDs == nil {
		return
	}
	s.mutateSentinelDoc(ctx, func(doc sentinelRecoveryDoc) bool {
		changed := false
		for id := range doc {
			if !openIDs[id] {
				delete(doc, id)
				changed = true
			}
		}
		return changed
	})
}

// maybeSentinelRecovery is the test/direct entry: it loads the document itself and delegates to the doc-driven planner.
// The production watch loads the document once per tick and calls maybeSentinelRecoveryDoc.
func (s *Service) maybeSentinelRecovery(ctx context.Context, t Todo, agents []proto.Session, lists machineSessions, now time.Time) {
	s.maybeSentinelRecoveryDoc(ctx, t, agents, lists, now, s.loadSentinelRecovery(ctx))
}

// maybeSentinelRecoveryDoc is the watch-driven planner for one task using the sweep's preloaded budget document. It
// either sends the next bounded resume nudge or, at the cap, emits the one-time interrupted escalation.
func (s *Service) maybeSentinelRecoveryDoc(ctx context.Context, t Todo, agents []proto.Session, lists machineSessions, now time.Time, doc sentinelRecoveryDoc) {
	if ctx.Err() != nil || t.DoneAt != nil || t.Supervision == nil {
		return
	}
	if !s.sentinelRecoveryEnabled(ctx) {
		return
	}
	state := t.Supervision.state(t)
	if state == reviewPending || state == reviewNeedsUser || state == reviewParked || state == reviewUserCheck || state == reviewTimedOut {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	if t.Supervision.State == reviewAccepted || t.Supervision.State == reviewCancelled {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	ep, ok := doc[t.ID]
	if !ok || (!ep.Pending && !ep.Escalated) {
		return
	}
	// Generation guard (#19627 r3 P2): if the task was closed after the episode was armed and then reopened, its
	// ReopenedAt advances; the old episode belongs to the closed stretch and must not nudge the new one.
	currentReopened := ""
	if t.ReopenedAt != nil {
		currentReopened = t.ReopenedAt.UTC().Format(time.RFC3339Nano)
	}
	if ep.ReopenedAt != currentReopened {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	cap := sentinelRecoveryCap(s.settings(ctx))

	// Budget exhausted: emit the user-level interrupted escalation once.
	if ep.Attempts >= cap {
		if ep.Escalated {
			return
		}
		if s.reporterStopped(ctx, t.Origin) {
			return
		}
		detail := sentinelEscalationDetail(ep.Attempts)
		s.signal(superviseSignal{
			Todo:    t.ID,
			Kind:    sigInterrupted,
			Key:     "sentinel-recovery-exhausted@" + ep.EpisodeKey,
			Detail:  detail,
			Machine: firstAgentMachine(agents),
			Session: firstAgentSession(agents),
			At:      now,
		})
		s.mutateSentinelDoc(ctx, func(d sentinelRecoveryDoc) bool {
			cur := d[t.ID]
			cur.Escalated = true
			cur.Pending = false
			d[t.ID] = cur
			return true
		})
		return
	}

	if !ep.Pending {
		return
	}
	// Spacing between nudges (tests set the package gap to 0).
	if !ep.LastAt.IsZero() && now.Sub(ep.LastAt) < sentinelRecoveryGap {
		return
	}
	// Re-validate the originating turn is still the latest stretch: if the armed nudge was delayed and the owner or
	// another mechanism already resumed the agent into newer non-sentinel work, the stale prompt must not be sent.
	if s.sentinelTurnSuperseded(ctx, t.ID, ep.WorkKey) {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	// Require EVERY active agent of the task to be settled (not working / not waiting on the owner / no queued or
	// pending interaction) and reachable. With multiple agents, sending via sendToTask would let pickTaskAgent rank a
	// busy needs_you/working session above an idle one and inject the automatic nudge into an active turn, spending the
	// budget on the wrong session (#19627 review round 2). When all are settled we target the originating/idle session
	// explicitly below.
	target, ready := sentinelReadyTarget(t, agents, lists)
	if !ready {
		return
	}
	if s.reporterStopped(ctx, t.Origin) {
		return
	}

	prompt := prompts.RenderSentinelRecovery(prompts.SentinelRecovery{
		Marker:  sentinelRecoveryPromptMarker,
		Attempt: ep.Attempts + 1,
		Cap:     cap,
	})
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 120*time.Second)
	defer cancel()
	msgID := sentinelRecoveryMsgID(t.ID, ep.EpisodeKey, ep.Attempts+1)
	// The sentinel often follows an OOM/self-exit/restart that leaves the terminal agent in the read-only stopped
	// state (agent_stopped refuses a plain session.send). Route such a target through the guarded supervisor resume
	// path (resumeAllowed + session.start + send), the same path a rework uses; if supervisor resume is not allowed the
	// error is returned and the episode stays armed for the cap/escalation path rather than spinning on a dead send.
	if stoppedAgent(target) {
		if _, err := s.resumeStoppedTaskAgent(sendCtx, t, target, prompt); err != nil {
			s.logf("sentinel recovery: task %s resume nudge %d refused/failed: %v", t.ID, ep.Attempts+1, err)
			// A refused resume is a failed recovery attempt: count it against the budget AND keep the episode armed
			// (Pending stays true). Clearing Pending here would park the episode in the Pending=false/Escalated=false
			// state that the sweep entry guard drops before the cap branch, making the one-time escalation unreachable
			// and stranding the task with its ordinary stop signal already suppressed (#19627 self-review r5;
			// reproduced by a two-sweep probe). LastAt applies the spacing to the retry; at the cap the next fresh-doc
			// sweep emits the escalation before the spacing gate.
			s.mutateSentinelDoc(ctx, func(d sentinelRecoveryDoc) bool {
				cur := d[t.ID]
				cur.Attempts++
				cur.Pending = true
				cur.LastAt = time.Now().UTC()
				d[t.ID] = cur
				return true
			})
			return
		}
	} else {
		// Send directly to the settled target session (machine+sid) with a stable id, rather than sendToTask's
		// pickTaskAgent ranking, so the nudge never lands on a busy sibling. This is the same DeviceSessionSend path
		// the supervised recovery uses elsewhere (sendWorkText / recoveryDelivery.send).
		params := map[string]any{
			"session_id":    target.SessionID,
			"text":          prompt,
			"client_msg_id": msgID,
		}
		if err := s.call(sendCtx, target.MachineID, DeviceSessionSend, params, nil); err != nil {
			s.logf("sentinel recovery: task %s nudge %d failed: %v", t.ID, ep.Attempts+1, err)
			// Leave Pending true so the next sweep retries; do not count an unsent nudge.
			return
		}
	}
	now = time.Now().UTC()
	s.mutateSentinelDoc(ctx, func(d sentinelRecoveryDoc) bool {
		cur := d[t.ID]
		cur.Attempts++
		cur.Pending = false
		cur.LastAt = now
		cur.LastMsgID = msgID
		d[t.ID] = cur
		return true
	})
	s.logf("sentinel recovery: task %s sent resume nudge %d/%d to %s/%s", t.ID, ep.Attempts+1, cap, target.MachineID, target.SessionID)
}

// sentinelTurnSuperseded reports whether the episode's originating work turn is no longer the task's latest judged
// turn and that newer turn produced a non-sentinel outcome. The turn ledger is absent in storeless unit harnesses, in
// which case there is no evidence of supersession and the nudge proceeds.
func (s *Service) sentinelTurnSuperseded(ctx context.Context, todoID, workKey string) bool {
	if workKey == "" {
		return false
	}
	turn, ok := s.turnOf(ctx, todoID)
	if !ok || turn.Work.IsZero() {
		return false
	}
	if turn.Work.UTC().Format(time.RFC3339Nano) == workKey {
		return false
	}
	// A newer turn exists. If it was judged and its check is not the sentinel classification, the armed nudge is stale.
	if turn.Judged != nil && !turn.Judged.Check.sentinelTurn {
		return true
	}
	// A newer turn that is still running or unjudged is not yet a completed replacement; keep the nudge armed.
	return false
}

// sentinelReadyTarget returns the session the resume nudge should target and whether every active agent of the task
// is settled and reachable. The target is the most recently updated settled agent (the one that produced the sentinel
// turn in the single-agent case); with multiple agents, if ANY session is working / needs-you / has queued or pending
// work, the planner waits rather than injecting into an active turn or letting pickTaskAgent rank the busy session.
func sentinelReadyTarget(t Todo, agents []proto.Session, lists machineSessions) (proto.Session, bool) {
	if len(agents) == 0 || !cardlessAgentsReachable(t, lists) {
		return proto.Session{}, false
	}
	var target proto.Session
	var haveTarget bool
	for _, c := range agents {
		if c.State == proto.StateWorking || strings.EqualFold(strings.TrimSpace(c.Status), proto.StatusWorking) ||
			c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || len(c.Queued) > 0 || c.Starting {
			return proto.Session{}, false
		}
		if !haveTarget || c.UpdatedAt.After(target.UpdatedAt) {
			target, haveTarget = c, true
		}
	}
	if !haveTarget {
		return proto.Session{}, false
	}
	return target, true
}

func firstAgentMachine(agents []proto.Session) string {
	for _, c := range agents {
		if c.MachineID != "" {
			return c.MachineID
		}
	}
	return ""
}

func firstAgentSession(agents []proto.Session) string {
	for _, c := range agents {
		if c.SessionID != "" {
			return c.SessionID
		}
	}
	return ""
}

func sentinelRecoveryMsgID(todoID, episodeKey string, attempt int) string {
	return "sentinel-recovery:" + todoID + ":" + episodeKey + ":" + strconv.Itoa(attempt)
}

// sentinelEscalationDetail is the sanitized owner-facing cause. It contains only the fixed sentinel name and the
// attempt count — never transcript tails, paths or errors. Repository-facing supervision detail is English (the
// existing Chinese verdict words are legacy prompt data); this string is rendered through the supervision signal line.
func sentinelEscalationDetail(attempts int) string {
	return "The agent's turn ended with the runtime sentinel \"No response requested.\" (often after an interrupted tool " +
		"call or a node OOM cascade); " + strconv.Itoa(attempts) + " automatic resume nudge(s) did not produce completed " +
		"work, so the task needs an owner check of the task or node state."
}
