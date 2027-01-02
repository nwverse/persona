package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Outage-scoped hold and cross-kind coalescing for supervision signals (#13158).
//
// During a provider-wide outage where typed provider/account-outage state and recovery metadata are
// available, outage-caused supervisequeue.SigInterrupted and supervisequeue.SigUnjudged signals for the same task are held and
// coalesced into a single supervisequeue.SigOutageRecovery entry per task. Once the recovery point is reached (or
// positive recovery evidence appears earlier), one combined per-task recovery digest is delivered
// containing the task identity, latest task state, and suppressed signal count. Signals requiring an
// explicit owner decision, failures unrelated to the provider outage, and signals without recovery
// metadata retain their existing delivery behavior.

const (
	outageSourceCapacity = "capacity"
	outageSourceGateway  = "gateway"
	outageSourceAIPause  = "ai_pause"
)

type providerOutage struct {
	Provider string
	Source   string
	Recovery time.Time
	GateHeld bool
}

func (s *Service) outageHoldCoversTurn(todo, kind, key string) bool {
	if kind != supervisequeue.SigInterrupted && kind != supervisequeue.SigUnjudged {
		return false
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	held, ok := b.pending[todo+"|"+supervisequeue.SigOutageRecovery]
	return ok && held.Outage != nil && held.Outage.HasTurnKey(kind, key)
}

func outageSignalKey(provider string, since time.Time) string {
	return fmt.Sprintf("outage@%s@%s", cmp.Or(provider, "provider"), since.UTC().Format(time.RFC3339Nano))
}

func sessionOutageCaused(c proto.Session) bool {
	if proto.SilentTurnKind(c.TurnErrorKind) || c.TurnErrorKind == proto.TurnErrorUnrecoverable {
		return false
	}
	if models.SessionTurnErrorCode(c) == proto.TurnErrorUpstreamUnavailable || c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable ||
		models.SessionTurnErrorCode(c) == proto.TurnErrorCapacityUnavailable || c.TurnErrorCode == proto.TurnErrorCapacityUnavailable {
		return true
	}
	if c.TurnErrorKind == proto.TurnErrorUsageLimit {
		return true
	}
	text, _ := models.LatestTurnError(c)
	return models.OutageCausedText(text)
}

func (s *Service) isOutageCausedInterrupted(ctx context.Context, t todobook.Todo, g supervisequeue.Signal) bool {
	if g.Kind != supervisequeue.SigInterrupted {
		return false
	}
	if strings.TrimSpace(g.Detail) != "" {
		return models.OutageCausedText(g.Detail)
	}
	agents := s.taskAgents(ctx, t)
	if g.Session != "" {
		return sessionOutageCaused(supervisequeue.SessionForNotice(agents, g.Machine, g.Session, s.canonical, true))
	}
	for _, c := range todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents)) {
		if sessionOutageCaused(c) {
			return true
		}
	}
	return false
}

func (s *Service) isOutageCausedUnjudged(ctx context.Context, t todobook.Todo, c turns.TaskDoneCheck, err error) bool {
	if err != nil {
		return models.OutageCaused(err)
	}
	if c.Verdict != verdictUnsure {
		return false
	}
	if c.ReasonKey == checkReasonNoReply {
		return true
	}
	agents := s.taskAgents(ctx, t)
	for _, agent := range todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents)) {
		if sessionOutageCaused(agent) {
			return true
		}
	}
	return false
}

func (s *Service) taskOutageTargets(ctx context.Context, t todobook.Todo) (providers []string, pools []models.GatewayQuotaPool) {
	addProvider := func(p string) {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" && !slices.Contains(providers, p) {
			providers = append(providers, p)
		}
	}
	addPool := func(pool models.GatewayQuotaPool) {
		if pool.Valid() && !slices.Contains(pools, pool) {
			pools = append(pools, pool)
		}
	}
	agents := s.taskAgents(ctx, t)
	for _, c := range todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents)) {
		if c.Launcher != "" {
			if pool, ok := s.gatewayPool(ctx, c.Launcher); ok {
				addPool(pool)
				addProvider(pool.Provider)
			}
			if prov := s.models().LauncherProvider(ctx, c.MachineID, c.Launcher); prov != "" {
				addProvider(prov)
			}
		}
		if c.Agent != "" {
			addProvider(c.Agent)
		}
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if a.Agent != "" {
			if prov := s.models().LauncherProvider(ctx, a.MachineID, a.Agent); prov != "" {
				addProvider(prov)
			} else {
				addProvider(a.Agent)
			}
		}
	}
	return providers, pools
}

func (s *Service) judgePause(ctx context.Context) (*ai.Pause, string) {
	b, err := s.models().ResolveModel(ctx, "inbox.judge")
	if err != nil {
		return nil, ""
	}
	c, err := s.models().ApiConfig(ctx, b)
	if err != nil || !c.Configured() {
		return nil, ""
	}
	return ai.Held(c), b.Provider
}

func (s *Service) judgeGateHeld(ctx context.Context) bool {
	p, _ := s.judgePause(ctx)
	return p != nil
}

// providerOutageFor returns the active typed provider/account-outage state and future recovery point
// for task t and signal g. When typed outage state or recovery metadata is absent, it returns false
// so callers fall back to the existing bounded backoff/dedup path rather than suppressing indefinitely.
func (s *Service) providerOutageFor(ctx context.Context, t todobook.Todo, g supervisequeue.Signal, causeErr error, now time.Time) (providerOutage, bool) {
	providers, pools := s.taskOutageTargets(ctx, t)
	if causeErr != nil {
		var pe *ai.PausedError
		if errors.As(causeErr, &pe) && pe.Until.After(now) {
			prov := ""
			if len(providers) > 0 {
				prov = providers[0]
			}
			if prov == "" {
				if _, jp := s.judgePause(ctx); jp != "" {
					prov = jp
				} else if pe.Reason != "" {
					prov = pe.Reason
				}
			}
			return providerOutage{
				Provider: prov,
				Source:   outageSourceAIPause,
				Recovery: supervisequeue.BoundOutageRecovery(now, pe.Until),
				GateHeld: s.judgeGateHeld(ctx),
			}, true
		}
	}
	if s.devs != nil {
		for _, pool := range pools {
			if recovery := s.devs.GatewayRetryAt(pool.Source, pool.Provider, now); recovery.After(now) {
				return providerOutage{
					Provider: pool.Provider,
					Source:   outageSourceGateway,
					Recovery: supervisequeue.BoundOutageRecovery(now, recovery),
				}, true
			}
		}
	}
	snap := s.models().CapacitySnapshot(ctx)
	if len(providers) > 0 {
		for _, prov := range providers {
			p, ok := snap.Provider(prov)
			if !ok || !p.Saturated() {
				continue
			}
			if p.EarliestRecovery != nil && p.EarliestRecovery.After(now) {
				return providerOutage{
					Provider: prov,
					Source:   outageSourceCapacity,
					Recovery: supervisequeue.BoundOutageRecovery(now, *p.EarliestRecovery),
				}, true
			}
			// Typed provider saturation exists, but recovery metadata is absent: do not hold indefinitely.
			return providerOutage{}, false
		}
	} else if len(snap.Providers) > 0 {
		// Task has no explicit provider recorded: only hold when every fresh configured provider is
		// saturated and has future recovery metadata.
		var earliest time.Time
		var matched []string
		allSaturated := true
		freshCount := 0
		for _, p := range snap.Providers {
			if p.Accounts <= 0 || p.Stale {
				continue
			}
			freshCount++
			if !p.Saturated() || p.EarliestRecovery == nil || !p.EarliestRecovery.After(now) {
				allSaturated = false
				break
			}
			matched = append(matched, p.Provider)
			if earliest.IsZero() || p.EarliestRecovery.Before(earliest) {
				earliest = *p.EarliestRecovery
			}
		}
		if freshCount > 0 && allSaturated && earliest.After(now) {
			prov := matched[0]
			if len(matched) > 1 {
				prov = strings.Join(matched, ",")
			}
			return providerOutage{
				Provider: prov,
				Source:   outageSourceCapacity,
				Recovery: supervisequeue.BoundOutageRecovery(now, earliest),
			}, true
		}
	}
	if g.Kind == supervisequeue.SigUnjudged {
		if pause, prov := s.judgePause(ctx); pause != nil && pause.Until.After(now) {
			if len(providers) > 0 {
				prov = providers[0]
			}
			return providerOutage{
				Provider: prov,
				Source:   outageSourceAIPause,
				Recovery: supervisequeue.BoundOutageRecovery(now, pause.Until),
				GateHeld: true,
			}, true
		}
	}
	return providerOutage{}, false
}

// signalOutageAware routes outage-caused supervisequeue.SigInterrupted and supervisequeue.SigUnjudged signals into a per-task
// outage hold when typed outage state and recovery metadata are present, and falls back to ordinary
// s.signal delivery otherwise.
func (s *Service) signalOutageAware(ctx context.Context, t todobook.Todo, g supervisequeue.Signal, causeErr error, outageCaused bool) {
	if !outageCaused || t.Supervision == nil || (g.Kind != supervisequeue.SigInterrupted && g.Kind != supervisequeue.SigUnjudged) || strings.HasPrefix(g.Key, "start-unknown@") {
		s.signal(g)
		return
	}
	now := time.Now()
	outage, ok := s.providerOutageFor(ctx, t, g, causeErr, now)
	if !ok {
		s.signal(g)
		return
	}
	if s.reporterStopped(ctx, t.Origin) {
		return
	}
	if g.At.IsZero() {
		g.At = now
	}
	s.restoreSupervisePending(ctx)
	if g.TurnSignalKind() {
		if told, held := s.tasks.turns.RegisterSignal(g.Todo, g.To, turnNotice(g)); told {
			b := &s.supervise
			b.mu.Lock()
			b.init()
			b.sent[g.ID()] = g.Key
			b.mu.Unlock()
			return
		} else if held {
			return // still owed: told once the ledger has it
		}
	}
	meta := &supervisequeue.Outage{
		Provider:     outage.Provider,
		Source:       outage.Source,
		Since:        now.UTC(),
		Recovery:     outage.Recovery.UTC(),
		Suppressed:   1,
		LatestKind:   g.Kind,
		LatestAt:     now.UTC(),
		LatestDetail: clip(oneLine(strings.TrimSpace(g.Detail)), 240),
		GateHeld:     outage.GateHeld,
	}
	if g.Kind == supervisequeue.SigInterrupted {
		meta.Interrupted = 1
	} else if g.Kind == supervisequeue.SigUnjudged {
		meta.Unjudged = 1
	}
	meta.AddTurnKey(g.Kind, g.Key)
	held := supervisequeue.Signal{
		Todo:      g.Todo,
		Kind:      supervisequeue.SigOutageRecovery,
		Machine:   g.Machine,
		Session:   g.Session,
		Detail:    g.Detail,
		At:        now,
		NotBefore: outage.Recovery,
		Outage:    meta,
	}
	s.queueSignal(held)
}

// absorbPendingOutageSiblingLocked folds an already-pending undelivered outage-caused interrupted
// or unjudged signal for the same task into held so no duplicate intermediate signal escapes.
// b.mu is held.
func absorbPendingOutageSiblingLocked(b *superviseBook, held supervisequeue.Signal) (supervisequeue.Signal, []string) {
	if held.Kind != supervisequeue.SigOutageRecovery || held.Outage == nil {
		return held, nil
	}
	var removed []string
	for id, sibling := range b.pending {
		if sibling.Todo != held.Todo || (sibling.Kind != supervisequeue.SigInterrupted && sibling.Kind != supervisequeue.SigUnjudged) || strings.HasPrefix(sibling.Key, "start-unknown@") {
			continue
		}
		if !models.OutageCausedText(sibling.Detail) {
			continue
		}
		kind := sibling.Kind
		meta := &supervisequeue.Outage{
			Suppressed:   1,
			LatestKind:   kind,
			LatestAt:     sibling.At.UTC(),
			LatestDetail: clip(oneLine(strings.TrimSpace(sibling.Detail)), 240),
		}
		if kind == supervisequeue.SigInterrupted {
			meta.Interrupted = 1
		} else {
			meta.Unjudged = 1
		}
		meta.AddTurnKey(kind, sibling.Key)
		// Preserve held as the newer observation when sibling is older.
		siblingAsOutage := supervisequeue.Signal{
			Todo:    sibling.Todo,
			Kind:    supervisequeue.SigOutageRecovery,
			Machine: sibling.Machine,
			Session: sibling.Session,
			Detail:  sibling.Detail,
			At:      sibling.At,
			Outage:  meta,
		}
		held = supervisequeue.JoinOutageRecovery(held, siblingAsOutage)
		delete(b.pending, id)
		removed = append(removed, id)
	}
	return held, removed
}

// outageHoldStillValid verifies that a held supervisequeue.SigOutageRecovery signal still describes an open,
// non-stale task at recovery or delivery time. Closed, reviewed, parked, owner-waiting, resumed,
// or cleanly recovered tasks return false so no obsolete recovery digest is emitted.
func (s *Service) outageHoldStillValid(ctx context.Context, g supervisequeue.Signal) (todobook.Todo, []proto.Session, bool) {
	t, ok := s.book().Now(g.Todo)
	if !ok || t.DoneAt != nil || t.Supervision == nil {
		return todobook.Todo{}, nil, false
	}
	v := t.Supervision
	st := v.StateOf(t)
	if (st != "" && st != todobook.ReviewRework) || v.Waits != nil || v.HandoffResult() != nil {
		return todobook.Todo{}, nil, false
	}
	var latestAt time.Time
	if g.Outage != nil {
		latestAt = g.Outage.LatestAt
	}
	if !latestAt.IsZero() {
		s.tasks.mu.Lock()
		work, started := s.tasks.working[t.ID]
		s.tasks.mu.Unlock()
		if started && work.After(latestAt) {
			return todobook.Todo{}, nil, false
		}
	}
	agents := s.taskAgents(ctx, t)
	current := todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents))
	for _, c := range current {
		if c.Status == proto.StatusWorking || c.State == proto.StateWorking {
			return todobook.Todo{}, nil, false
		}
		if !latestAt.IsZero() && c.Status == proto.StatusDone && c.TurnError == "" && c.UpdatedAt.After(latestAt) {
			return todobook.Todo{}, nil, false
		}
	}
	return t, agents, true
}

func (s *Service) outageRecoveredEarly(ctx context.Context, g supervisequeue.Signal, now time.Time) bool {
	if g.Kind != supervisequeue.SigOutageRecovery || g.Outage == nil || !g.NotBefore.After(now) {
		return false
	}
	o := g.Outage
	switch o.Source {
	case outageSourceCapacity, outageSourceGateway:
		if o.Provider == "" {
			return false
		}
		snap := s.models().CapacitySnapshot(ctx)
		for _, prov := range strings.Split(o.Provider, ",") {
			prov = strings.TrimSpace(prov)
			if p, ok := snap.Provider(prov); ok && p.Accounts > 0 && !p.Stale && p.Available > 0 {
				return true
			}
		}
	case outageSourceAIPause:
		if o.GateHeld {
			pause, _ := s.judgePause(ctx)
			if pause == nil || !pause.Until.After(now) {
				return true
			}
		}
	}
	return false
}

// recheckOutageHolds drops closed/stale outage holds proactively and releases holds early when
// typed provider/account state positively shows recovery before the estimated recovery timestamp.
func (s *Service) recheckOutageHolds(ctx context.Context, now time.Time) {
	b := &s.supervise
	b.mu.Lock()
	var held []supervisequeue.Signal
	for _, g := range b.pending {
		if g.Kind == supervisequeue.SigOutageRecovery {
			held = append(held, g)
		}
	}
	b.mu.Unlock()
	if len(held) == 0 {
		return
	}
	var drop, release []supervisequeue.Signal
	for _, g := range held {
		if _, _, valid := s.outageHoldStillValid(ctx, g); !valid {
			drop = append(drop, g)
			continue
		}
		if s.outageRecoveredEarly(ctx, g, now) {
			release = append(release, g)
		}
	}
	if len(drop) > 0 {
		b.mu.Lock()
		for _, g := range drop {
			if cur, ok := b.pending[g.ID()]; ok && cur.Key == g.Key {
				delete(b.pending, g.ID())
			}
		}
		b.mu.Unlock()
		s.tasks.turns.SettleReceipts(ctx, turnReceipts(drop), turns.Batch{})
		s.ackSupervisePending(drop)
	}
	if len(release) > 0 {
		updated := map[string]supervisequeue.Signal{}
		b.mu.Lock()
		for _, g := range release {
			cur, ok := b.pending[g.ID()]
			if !ok || cur.Key != g.Key {
				continue
			}
			cur.NotBefore = now
			if cur.Outage != nil {
				meta := cur.Outage.Clone()
				meta.Recovery = now.UTC()
				cur.Outage = meta
			}
			b.pending[g.ID()] = cur
			updated[cur.ID()] = cur
		}
		if len(updated) > 0 {
			s.relays.ReplaceCurrent(context.Background(), updated)
			s.scheduleDigestLocked(now)
		}
		b.mu.Unlock()
	}
}

func outageLang(language string) i18n.Lang {
	switch language {
	case "English":
		return i18n.En
	// i18n-ignore: language identifier returned by answerLanguage
	case "Japanese", "日本語":
		return i18n.Ja
	default:
		return i18n.ZhHans
	}
}

func (s *Service) outageLatestState(t todobook.Todo, agents []proto.Session, o *supervisequeue.Outage, language string) string {
	l := outageLang(language)
	var parts []string
	if t.Supervision != nil && t.Supervision.StateOf(t) == todobook.ReviewRework && t.Supervision.Round > 0 {
		parts = append(parts, i18n.T(l, "assistant-supervise_outage.rework_round", i18n.Args{"round": t.Supervision.Round}))
	}
	var latest proto.Session
	for _, c := range todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents)) {
		if latest.SessionID == "" || c.UpdatedAt.After(latest.UpdatedAt) {
			latest = c
		}
	}
	if latest.SessionID != "" {
		switch {
		case latest.Status == proto.StatusOffline || latest.State == proto.StateOffline:
			parts = append(parts, outageStateLabel(language, "offline"))
		case latest.Status == proto.StatusInterrupted:
			parts = append(parts, outageStateLabel(language, "interrupted"))
		case latest.TurnError != "":
			parts = append(parts, outageStateLabel(language, "stopped_error"))
		default:
			parts = append(parts, outageStateLabel(language, "stopped"))
		}
	} else if o != nil && o.LatestKind == supervisequeue.SigUnjudged {
		parts = append(parts, outageStateLabel(language, "unjudged"))
	} else {
		parts = append(parts, outageStateLabel(language, "interrupted"))
	}
	if o != nil && o.LatestKind != "" {
		switch o.LatestKind {
		case supervisequeue.SigUnjudged:
			parts = append(parts, outageStateLabel(language, "awaiting_judgment"))
		case supervisequeue.SigInterrupted:
			parts = append(parts, outageStateLabel(language, "last_interrupted"))
		}
	}
	return strings.Join(parts, i18n.T(l, "assistant-supervise_outage.sep"))
}

func outageStateLabel(language, key string) string {
	l := outageLang(language)
	switch key {
	case "offline":
		return i18n.T(l, "assistant-supervise_outage.offline")
	case "interrupted":
		return i18n.T(l, "assistant-supervise_outage.interrupted")
	case "stopped_error":
		return i18n.T(l, "assistant-supervise_outage.stopped_error")
	case "stopped":
		return i18n.T(l, "assistant-supervise_outage.stopped")
	case "unjudged":
		return i18n.T(l, "assistant-supervise_outage.unjudged")
	case "awaiting_judgment":
		return i18n.T(l, "assistant-supervise_outage.awaiting_judgment")
	case "last_interrupted":
		return i18n.T(l, "assistant-supervise_outage.last_interrupted")
	}
	return key
}

func (s *Service) renderOutageRecovery(ctx context.Context, t todobook.Todo, agents []proto.Session, o *supervisequeue.Outage) string {
	lang := answerLanguage(string(s.botLang(ctx)))
	suppressed, interrupted, unjudged := 1, 0, 0
	provider, latestDetail := "", ""
	if o != nil {
		suppressed = max(o.Suppressed, 1)
		interrupted = o.Interrupted
		unjudged = o.Unjudged
		provider = o.Provider
		latestDetail = o.LatestDetail
	}
	return prompts.RenderOutageRecovery(prompts.OutageRecovery{
		Language:     lang,
		Provider:     provider,
		Suppressed:   suppressed,
		Interrupted:  interrupted,
		Unjudged:     unjudged,
		LatestState:  s.outageLatestState(t, agents, o, lang),
		LatestDetail: latestDetail,
	})
}
