package assistant

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type idleMainRotation struct {
	ref     SessionRef
	policy  idleRotationPolicy
	checkAt time.Time
	row     proto.Session
	watch   *conversationRotation
	handoff mainHandoff
}

// mainRotationTurns keeps at most one index result. Idle chats below the turn threshold do not need another index
// read until their transcript changes. Temporarily unavailable indexes get another chance after a short pause.
type mainRotationTurns struct {
	ref     SessionRef
	rev     int64
	updated time.Time
	total   int
	retryAt time.Time
}

func (s *Service) mainAutoRotateLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var turns mainRotationTurns
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if _, err := s.rotateMainIfIdle(ctx, now, &turns); err != nil && ctx.Err() == nil {
				var conflict *rpc.Error
				if !errors.As(err, &conflict) || (conflict.Code != "busy" && conflict.Code != "main_changed") {
					s.logf("assistant: idle main rotation: %v", err)
				}
			}
		}
	}
}

func (s *Service) rotateMainIfIdle(ctx context.Context, now time.Time, turns *mainRotationTurns) (string, error) {
	cfg := s.settings(ctx)
	policy := idleAutoRotateOf(cfg)
	ref := SessionRef{MachineID: cfg.mainRouteMachine(), SessionID: cfg.Main}
	if !policy.enabled || ref.SessionID == "" || ref.MachineID == "" || s.store() == nil || s.hello(ctx).Assistant.Standby {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	watch := s.conversationsOut.watchRotation(ref.SessionID)
	if watch == nil {
		return "", nil
	}
	defer s.conversationsOut.endRotation(watch)
	row, ok := s.idleRotationSession(ctx, ref, now, policy.minutes)
	if !ok {
		return "", nil
	}
	started := row.StartedAt()
	oldEnough := !started.IsZero() && now.Sub(started) >= time.Duration(policy.days)*24*time.Hour
	if !oldEnough && s.mainRotationTurnCount(ctx, turns, ref, row, now) < policy.turns {
		return "", nil
	}
	// Read the handoff while writes can still proceed. A message accepted during either read cancels this attempt.
	handoff, err := s.prepareMainHandoff(ctx, ref.MachineID, ref.SessionID)
	if err != nil {
		return "", err // keep the current chat when its context cannot be read
	}
	if handoff.Partial {
		return "", nil
	}
	prepared := idleMainRotation{ref: ref, policy: policy, checkAt: now, row: row, watch: watch, handoff: handoff}
	old, _, err := s.replaceMain(ctx, true, ref.SessionID, &prepared)
	if err != nil || old == "" {
		return old, err
	}
	s.conversationsOut.endRotation(watch) // delivery can proceed once the durable cutover is complete
	finish, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancelFinish()
	s.renameFormerMain(finish, ref.MachineID, old, prepared.handoff.Until)
	s.settingsChanged(finish)
	s.afterConversationArchived(finish, ref.MachineID, old)
	return old, nil
}

func (s *Service) mainRotationTurnCount(ctx context.Context, cached *mainRotationTurns, ref SessionRef, row proto.Session, now time.Time) int {
	if cached.ref == ref && cached.rev == row.Rev && cached.updated.Equal(row.UpdatedAt) &&
		(cached.retryAt.IsZero() || now.Before(cached.retryAt)) {
		return cached.total
	}
	*cached = mainRotationTurns{ref: ref, rev: row.Rev, updated: row.UpdatedAt}
	var index proto.UserInputIndex
	read, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	if err := s.call(read, ref.MachineID, DeviceSessionItems, map[string]any{
		"session_id": ref.SessionID, "user_inputs": true, "meta_only": true,
	}, &index); err != nil {
		cached.retryAt = now.Add(5 * time.Minute)
		return 0
	}
	cached.total = index.Total
	return index.Total
}

func (s *Service) idleRotationSession(ctx context.Context, ref SessionRef, now time.Time, minutes int) (proto.Session, bool) {
	row, ok := s.readMainSession(ctx, ref.MachineID, ref.SessionID)
	if !ok || row.IsDeleted() || row.LogicalPlaceholder || row.Archived || row.Starting ||
		(row.Status != proto.StatusIdle && row.Status != proto.StatusDone) || compactionRunning(row.Compaction) ||
		row.State == proto.StateWorking || row.State == proto.StateNeedsYou || row.State == proto.StateOffline || row.State == proto.StateUnknown || row.PendingInteractions > 0 ||
		row.BackgroundWorking || backgroundRunning(row) || len(row.Queued) > 0 ||
		(row.Undelivered != nil && len(*row.Undelivered) > 0) {
		return row, false
	}
	last := row.UpdatedAt
	if started := row.StartedAt(); started.After(last) {
		last = started
	}
	b := &s.mainAutoCompact
	b.mu.Lock()
	st := b.bySession[ref]
	compacting := st != nil && st.inFlight
	if st != nil {
		if st.lastInputAt.After(last) {
			last = st.lastInputAt
		}
		if st.lastTurnEndAt.After(last) {
			last = st.lastTurnEndAt
		}
	}
	b.mu.Unlock()
	if compacting || last.IsZero() || now.Sub(last) < time.Duration(minutes)*time.Minute ||
		s.queuedFor(ref.SessionID) > 0 || s.meetingTurnNow(ref.MachineID, ref.SessionID) ||
		s.hasPendingMainInteraction(ref.MachineID, ref.SessionID) {
		return row, false
	}
	return row, true
}

// putAwayIdleMain commits the route, archive and handoff together. A write failure leaves the active chat and any
// previous handoff intact. Called under main.mu with a reservation on the old chat's writes.
func (s *Service) putAwayIdleMain(ctx context.Context, rotation *idleMainRotation) error {
	ref := rotation.ref
	b := &s.archived
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.archivedLocked(ctx) {
		return errors.New("archived conversations could not be read")
	}
	archived := maps.Clone(b.m)
	archived[ref.SessionID] = &convArchived{MachineID: ref.MachineID, At: rotation.handoff.Until, By: titleByUser}
	_, err := s.updateSettingsSave(ctx, func(v *Settings) error {
		*v = s.effective(ctx, *v)
		if !isMainSession(*v, ref.MachineID, ref.SessionID) {
			return &rpc.Error{Code: "main_changed", Message: i18n.T(s.lang(ctx), "assistant-start.main_changed")}
		}
		if idleAutoRotateOf(*v) != rotation.policy || s.hello(ctx).Assistant.Standby {
			return &rpc.Error{Code: "busy", Message: i18n.T(s.lang(ctx), "assistant-start.main_busy")}
		}
		markMainAway(v, ref.MachineID, ref.SessionID, rotation.handoff.Until)
		v.MainRotatedFrom = &ref
		return nil
	}, func(ctx context.Context, st Store, v Settings) error {
		batch, ok := st.(interface {
			PutSettings(context.Context, map[string]any) error
		})
		if !ok {
			return errors.New("main chat rotation needs atomic settings storage")
		}
		return batch.PutSettings(ctx, map[string]any{settingsKey: v, archivedKey: archived, mainHandoffKey: rotation.handoff})
	})
	if err == nil {
		b.m = archived
	}
	return err
}
