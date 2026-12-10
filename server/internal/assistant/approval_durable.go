package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// preparedApprovalStore is the durable storage seam for manager-owned prepared approvals (#21461).
type preparedApprovalStore interface {
	SavePreparedApproval(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, family, toolName, machineID, sessionID, idempotencyToken string, envelope []byte) error
	UpdatePreparedApprovalExpiry(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, envelope []byte) error
	GetPreparedApproval(ctx context.Context, interactionID string) (state string, createdAt, expiresAt time.Time, envelope []byte, found bool, err error)
	ClaimPreparedApprovalExecution(ctx context.Context, interactionID string, createdAt, now time.Time) (claimed bool, state string, err error)
	FinishPreparedApproval(ctx context.Context, interactionID string, createdAt time.Time, state string) error
	ScanPreparedApprovalsByState(ctx context.Context, state string, visit func(interactionID string, createdAt, expiresAt time.Time, envelope []byte) error) error
}

// interactionRecords is the store's interaction history (fleet_delegate.go's interactionRecorder): a card's stored row,
// which a durable card's restart checks it against.
type interactionRecords interface {
	InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error)
}

// extDurableExecutor is implemented by extmgr.Manager for extension-owned prepared approval families.
type extDurableExecutor interface {
	ExecuteDurableApproval(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
}

// hubPreparedBridge is implemented by BusHub to apply or discard hub-retained settings across manager restarts.
type hubPreparedBridge interface {
	ApplyPreparedHub(ctx context.Context, interactionID string, r proto.Resolution) (string, error)
	DiscardPreparedHub(ctx context.Context, interactionID, status string)
}

type preparedExecutor func(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
type preparedDiscarder func(ctx context.Context, d approvalops.Durable, status string)

type preparedExecutorEntry struct {
	execute preparedExecutor
	discard preparedDiscarder
}

type preparedExecutorBook struct {
	mu          sync.RWMutex
	initialized bool
	entries     map[string]preparedExecutorEntry
}

func (s *Service) ensurePreparedExecutorsLocked() {
	b := &s.preparedExec
	if b.initialized {
		return
	}
	b.initialized = true
	if b.entries == nil {
		b.entries = map[string]preparedExecutorEntry{}
	}
	b.entries[approvalops.FamilyAssistantSetting] = preparedExecutorEntry{execute: s.executeDurableAssistantSetting}
	b.entries[approvalops.FamilyExternalSources] = preparedExecutorEntry{execute: s.executeDurableExternalSources}
	b.entries[approvalops.FamilyRepositoryAdd] = preparedExecutorEntry{execute: s.executeDurableRepositoryAdd}
	b.entries[approvalops.FamilyMessageSend] = preparedExecutorEntry{
		execute: s.executeDurableMessageSend,
		discard: s.discardDurableMessageSend,
	}
	if _, ok := s.hub.(hubPreparedBridge); ok {
		b.entries[approvalops.FamilyHubSetting] = preparedExecutorEntry{
			execute: s.executeDurableHubSetting,
			discard: s.discardDurableHubSetting,
		}
	}
}

// setExtensionPreparedExecutor takes the extensions' tools (ExtensionTools): the extension families run on them when
// they execute a durable approval themselves (extmgr.Manager), and have no executor otherwise.
func (s *Service) setExtensionPreparedExecutor(e any) {
	b := &s.preparedExec
	b.mu.Lock()
	defer b.mu.Unlock()
	s.ensurePreparedExecutorsLocked()
	extFamilies := []string{
		approvalops.FamilyExtConnector,
		approvalops.FamilyExtSetting,
		approvalops.FamilyExtSubscription,
	}
	if exec, ok := e.(extDurableExecutor); ok {
		entry := preparedExecutorEntry{execute: exec.ExecuteDurableApproval}
		for _, family := range extFamilies {
			b.entries[family] = entry
		}
		return
	}
	for _, family := range extFamilies {
		delete(b.entries, family)
	}
}

func (s *Service) preparedExecutorFor(family string) (preparedExecutorEntry, bool) {
	b := &s.preparedExec
	b.mu.RLock()
	initialized := b.initialized
	var entry preparedExecutorEntry
	var ok bool
	if initialized {
		entry, ok = b.entries[family]
	}
	b.mu.RUnlock()
	if initialized {
		return entry, ok && entry.execute != nil
	}
	b.mu.Lock()
	s.ensurePreparedExecutorsLocked()
	entry, ok = b.entries[family]
	b.mu.Unlock()
	return entry, ok && entry.execute != nil
}

func (s *Service) hasPreparedExecutor(family string) bool {
	_, ok := s.preparedExecutorFor(family)
	return ok
}

func sameDurableOccurrence(d approvalops.Durable, ix proto.Interaction) bool {
	if d.InteractionID() != "" && d.InteractionID() != ix.ID {
		return false
	}
	if d.MachineID() != ix.MachineID || d.SessionID() != ix.SessionID {
		return false
	}
	if !d.CreatedAt().IsZero() && !ix.CreatedAt.IsZero() {
		return d.CreatedAt().Equal(ix.CreatedAt)
	}
	return true
}

func sameTimestampMicro(a, b time.Time) bool {
	return a.UTC().Truncate(time.Microsecond).Equal(b.UTC().Truncate(time.Microsecond))
}

func durableTerminalState(status string) string {
	switch status {
	case "resolved":
		return db.PreparedApprovalCompleted
	case "denied":
		return db.PreparedApprovalDenied
	case "expired":
		return db.PreparedApprovalExpired
	case "failed":
		return db.PreparedApprovalFailed
	default:
		return db.PreparedApprovalCancelled
	}
}

// persistPreparedApproval validates and persists a durable descriptor before the
// pending card is recorded in interactions. On failure or unsupported store, it
// returns (nil, false) so the card falls back to non-resumable in-process mode.
func (s *Service) persistPreparedApproval(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (*approvalops.Durable, bool) {
	if op.Durable == nil {
		return nil, false
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return nil, false
	}
	d := *op.Durable
	if !s.hasPreparedExecutor(d.Family()) {
		return nil, false
	}
	d = d.WithOrigin(cmp.Or(d.MachineID(), ix.MachineID), cmp.Or(d.SessionID(), ix.SessionID)).
		WithPolicy(cmp.Or(d.DecisionClass(), ix.DecisionClass), d.Private() || ix.Private, d.Redacted()).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(
			cmp.Or(d.Replacement(), op.Replacement),
			cmp.Or(d.Denied(), op.Denied),
			cmp.Or(d.Unanswered(), op.Unanswered),
		)
	if d.IdempotencyToken() == "" {
		d = d.WithIdempotencyToken("prep:" + ix.ID + ":" + ix.CreatedAt.UTC().Format(time.RFC3339Nano))
	}
	envelope, err := json.Marshal(d)
	if err != nil {
		s.logf("durable approval %s: marshal refused: %v", ix.ID, err)
		return nil, false
	}
	writeCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	defer cancel()
	if err := st.SavePreparedApproval(writeCtx, ix.ID, ix.CreatedAt, ix.ExpiresAt,
		d.Family(), d.ToolName(), d.MachineID(), d.SessionID(), d.IdempotencyToken(), envelope); err != nil {
		s.logf("durable approval %s: save failed: %v", ix.ID, err)
		return nil, false
	}
	return &d, true
}

// savePreparedApprovalExpiry moves the stored row of card ix's durable descriptor d to deadline, and returns the
// descriptor with that deadline for the card to keep. It returns nil and no error when there is no store to keep it.
func (s *Service) savePreparedApprovalExpiry(ctx context.Context, ix proto.Interaction, d approvalops.Durable, deadline time.Time) (*approvalops.Durable, error) {
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return nil, nil
	}
	updated := d.WithExpiresAt(deadline)
	envelope, err := json.Marshal(updated)
	if err != nil {
		return nil, err
	}
	writeCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	defer cancel()
	if err := st.UpdatePreparedApprovalExpiry(writeCtx, ix.ID, ix.CreatedAt, deadline, envelope); err != nil {
		return nil, err
	}
	return &updated, nil
}

func (s *Service) claimPreparedApprovalExecution(ctx context.Context, ix proto.Interaction, d *approvalops.Durable) error {
	if d == nil {
		return nil
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return nil
	}
	claimCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	defer cancel()
	claimed, state, err := st.ClaimPreparedApprovalExecution(claimCtx, ix.ID, ix.CreatedAt, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("%w: claim durable approval execution: %v", approvalops.ErrNotApplied, err)
	}
	if claimed {
		return nil
	}
	if state == db.PreparedApprovalExecuting || state == db.PreparedApprovalFailed {
		return fmt.Errorf("%w: durable approval state is %s", errApprovalExecutionUncertain, state)
	}
	return fmt.Errorf("%w: durable approval is no longer claimable (%s)", approvalops.ErrNotApplied, cmp.Or(state, "missing"))
}

func (s *Service) finishPreparedApprovalStore(ctx context.Context, ix proto.Interaction, d *approvalops.Durable, state string) {
	if d == nil {
		return
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.durableHistoryTimeout())
	defer cancel()
	if err := st.FinishPreparedApproval(writeCtx, ix.ID, ix.CreatedAt, state); err != nil {
		s.logf("finish prepared approval %s (%s): %v", ix.ID, state, err)
	}
}

func (s *Service) finishExpiredDurableIfPresent(ctx context.Context, ix proto.Interaction) {
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	state, createdAt, expiresAt, envelope, found, err := st.GetPreparedApproval(readCtx, ix.ID)
	cancel()
	if err != nil || !found || state != db.PreparedApprovalPending {
		return
	}
	var d approvalops.Durable
	if json.Unmarshal(envelope, &d) == nil {
		if !ix.CreatedAt.IsZero() && !d.CreatedAt().IsZero() && !d.CreatedAt().Equal(ix.CreatedAt) {
			return
		}
	} else if !ix.CreatedAt.IsZero() && !sameTimestampMicro(createdAt, ix.CreatedAt) {
		return
	}
	targetState := db.PreparedApprovalCancelled
	if !expiresAt.After(time.Now()) {
		targetState = db.PreparedApprovalExpired
	}
	writeCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	_ = st.FinishPreparedApproval(writeCtx, ix.ID, createdAt, targetState)
	cancel()
}

// reconcileInterruptedPreparedApprovals scans prepared_approvals rows left in
// 'executing' by a previous manager crash. It NEVER re-executes them: it marks
// each row and its interaction 'failed' (uncertain outcome), withdraws the card
// from apps, and queues a durable notice to the originating conversation.
func (s *Service) reconcileInterruptedPreparedApprovals(ctx context.Context) {
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return
	}
	type interruptedRow struct {
		id        string
		createdAt time.Time
		envelope  []byte
	}
	var rows []interruptedRow
	readCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	err := st.ScanPreparedApprovalsByState(readCtx, db.PreparedApprovalExecuting, func(id string, createdAt, _ time.Time, envelope []byte) error {
		rows = append(rows, interruptedRow{id: id, createdAt: createdAt, envelope: append([]byte(nil), envelope...)})
		return nil
	})
	cancel()
	if err != nil {
		s.logf("scan interrupted prepared approvals: %v", err)
		return
	}
	for _, row := range rows {
		var d approvalops.Durable
		hasDurable := json.Unmarshal(row.envelope, &d) == nil

		// Never touch an execution actively owned by this live manager process.
		liveCreatedAt, live := s.livePreparedCreatedAt(row.id)
		ownedByLive := live &&
			(sameTimestampMicro(liveCreatedAt, row.createdAt) || (hasDurable && liveCreatedAt.Equal(d.CreatedAt())))
		if ownedByLive {
			continue
		}

		writeCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
		finErr := st.FinishPreparedApproval(writeCtx, row.id, row.createdAt, db.PreparedApprovalFailed)
		cancel()
		if finErr != nil {
			s.logf("mark interrupted prepared approval %s failed: %v", row.id, finErr)
			continue
		}

		ix := proto.Interaction{
			ID:        row.id,
			Kind:      proto.IxPermission,
			CreatedAt: row.createdAt,
		}
		if hasDurable {
			ix.MachineID = d.MachineID()
			ix.SessionID = d.SessionID()
			ix.ToolName = d.ToolName()
			ix.DecisionClass = d.DecisionClass()
			ix.Private = d.Private()
			if !d.CreatedAt().IsZero() {
				ix.CreatedAt = d.CreatedAt()
			}
		}
		if recStore, ok := s.store().(interactionRecords); ok {
			rcCtx, rcCancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
			rec, rcErr := recStore.InteractionRecord(rcCtx, row.id)
			rcCancel()
			if rcErr == nil && rec != nil && sameTimestampMicro(rec.Interaction.CreatedAt, row.createdAt) {
				ix = rec.Interaction
			}
		}
		r := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
		histErr := s.recordEndOccurrenceStrictBy(ix, "failed", db.EndedByCleared, &r)
		s.tellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
		if ix.MachineID != "" && ix.SessionID != "" {
			s.finishDurableJournal(ctx, ix, "failed",
				"The assistant restarted while the approved operation was executing. Its execution outcome is uncertain: check current state before retrying; do not assume it applied or that nothing changed.",
				histErr == nil)
		}
	}
}

// retainStoredDurable says whether the journal's waiting durable card id, created at createdAt, is still to be kept
// after a restart: the live manager owns it (owns), or its prepared_approvals row and its interaction both still wait,
// unexpired, for an answer that a known executor can carry out.
func (s *Service) retainStoredDurable(ctx context.Context, id string, createdAt time.Time, owns func() bool) (bool, error) {
	if owns() {
		return true, nil
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return false, nil
	}
	recorder, ok := s.store().(interactionRecords)
	if !ok {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	defer cancel()
	state, storedAt, expiresAt, envelope, found, err := st.GetPreparedApproval(readCtx, id)
	if err != nil {
		return false, err
	}
	if !found || state != db.PreparedApprovalPending {
		return false, nil
	}
	var d approvalops.Durable
	if err := json.Unmarshal(envelope, &d); err != nil {
		return false, nil
	}
	if !createdAt.IsZero() && !d.CreatedAt().Equal(createdAt) && !sameTimestampMicro(storedAt, createdAt) {
		return false, nil
	}
	if !s.hasPreparedExecutor(d.Family()) {
		return false, nil
	}
	now := time.Now()
	if !expiresAt.After(now) {
		return false, nil
	}
	rec, err := recorder.InteractionRecord(readCtx, id)
	if err != nil {
		return false, err
	}
	if rec != nil && rec.Status == "pending" && rec.Interaction.Resumable && rec.Interaction.ExpiresAt.After(now) &&
		sameDurableOccurrence(d, rec.Interaction) {
		return true, nil
	}
	return owns(), nil
}

type durableRestoreSnapshot struct {
	found        bool
	state        string
	createdAt    time.Time
	expiresAt    time.Time
	durable      approvalops.Durable
	validDurable bool
	hasJournal   bool
}

// Found says whether the card has a prepared_approvals row.
func (snap durableRestoreSnapshot) Found() bool { return snap.found }

// HasJournal says whether the card has an approval journal entry, which it gets once the call that asked stopped
// waiting for the answer.
func (snap durableRestoreSnapshot) HasJournal() bool { return snap.hasJournal }

func (s *Service) readDurableApprovalForRestore(ctx context.Context, store Store, ix proto.Interaction) (durableRestoreSnapshot, error) {
	if ix.Detachable || ix.Kind != proto.IxPermission || !ix.Resumable || s.durableRestoresItself(ix) {
		return durableRestoreSnapshot{}, nil
	}
	st, ok := store.(preparedApprovalStore)
	if !ok {
		return durableRestoreSnapshot{}, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	state, createdAt, expiresAt, envelope, found, err := st.GetPreparedApproval(readCtx, ix.ID)
	cancel()
	if err != nil {
		return durableRestoreSnapshot{}, err
	}
	if !found {
		return durableRestoreSnapshot{}, nil
	}
	snap := durableRestoreSnapshot{
		found:     true,
		state:     state,
		createdAt: createdAt,
		expiresAt: expiresAt,
	}
	if err := json.Unmarshal(envelope, &snap.durable); err == nil {
		snap.validDurable = true
	}
	jCtx, jCancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
	hasJournal, jErr := s.hasApprovalJournal(jCtx, ix)
	jCancel()
	if jErr != nil {
		return durableRestoreSnapshot{}, jErr
	}
	snap.hasJournal = hasJournal
	return snap, nil
}

// restoreDurableLocked decides how a pending durable prepared card comes back, under s.fleet.mu: kept as it was
// (no row of its own), rehydrated, or not restored (cleanupState says how its row ends). To rehydrate it, it hands arm
// the operation that executes the owner's answer and the card's deadline. It returns (keep,
// promotePreDetachDeadline, needsCleanup).
func (s *Service) restoreDurableLocked(stored proto.Interaction, snap durableRestoreSnapshot, arm func(op approvalops.Operation, deadline time.Time)) (keep bool, promoteDeadline time.Time, cleanupState string) {
	if !snap.found {
		return true, time.Time{}, ""
	}
	// If the durable row belongs to an older occurrence under a reused ID, ignore it.
	if snap.validDurable && !snap.durable.CreatedAt().IsZero() && !snap.durable.CreatedAt().Equal(stored.CreatedAt) {
		return true, time.Time{}, ""
	}
	if !snap.validDurable && !sameTimestampMicro(snap.createdAt, stored.CreatedAt) {
		return true, time.Time{}, ""
	}
	if snap.state != db.PreparedApprovalPending {
		// Interrupted 'executing' or already-terminal row: never restore as pending.
		return false, time.Time{}, snap.state
	}
	now := time.Now()
	if !snap.validDurable || !sameDurableOccurrence(snap.durable, stored) {
		return false, time.Time{}, db.PreparedApprovalCancelled
	}
	execEntry, hasExec := s.preparedExecutorFor(snap.durable.Family())
	if !hasExec {
		return false, time.Time{}, db.PreparedApprovalCancelled
	}
	if !snap.expiresAt.After(now) || !stored.ExpiresAt.After(now) {
		return false, time.Time{}, db.PreparedApprovalExpired
	}

	effectiveDeadline := stored.ExpiresAt.UTC()
	durableExpires := snap.expiresAt.UTC()
	if !snap.durable.ExpiresAt().IsZero() && sameTimestampMicro(snap.durable.ExpiresAt(), snap.expiresAt) {
		durableExpires = snap.durable.ExpiresAt().UTC()
	}
	if durableExpires.Before(effectiveDeadline) {
		effectiveDeadline = durableExpires
	}
	// If the manager restarted during the initial 75s wait (before detach wrote a
	// journal entry), promote to the remaining 24h window from original creation
	// so the card still lasts 24h total without resetting after subsequent restarts.
	if waitingWindow := s.durableWaitingWindow(); !snap.hasJournal && waitingWindow > 0 && !stored.CreatedAt.IsZero() {
		target := stored.CreatedAt.Add(waitingWindow).UTC()
		if target.After(effectiveDeadline) && target.After(now) {
			effectiveDeadline = target
			promoteDeadline = target
		}
	}

	durableCopy := snap.durable.WithExpiresAt(effectiveDeadline)
	op := approvalops.Operation{
		Replacement: durableCopy.Replacement(),
		Denied:      durableCopy.Denied(),
		Unanswered:  durableCopy.Unanswered(),
		Durable:     &durableCopy,
		Apply: func(applyCtx context.Context, r proto.Resolution) (string, error) {
			return execEntry.execute(applyCtx, durableCopy, r)
		},
	}
	if execEntry.discard != nil {
		op.Discard = func(discardCtx context.Context, status string) {
			execEntry.discard(discardCtx, durableCopy, status)
		}
	}
	arm(op, effectiveDeadline)
	return true, promoteDeadline, ""
}

// finalizeUnrestoredDurable reconciles a durable card that could not be restored
// (expired while down, unsupported version, or already terminal in prepared_approvals).
func (s *Service) finalizeUnrestoredDurable(ctx context.Context, ix proto.Interaction, snap durableRestoreSnapshot, state string) {
	if state == db.PreparedApprovalExecuting {
		s.reconcileInterruptedPreparedApprovals(ctx)
		return
	}
	if st, ok := s.store().(preparedApprovalStore); ok && snap.state == db.PreparedApprovalPending {
		writeCtx, cancel := context.WithTimeout(ctx, s.durableHistoryTimeout())
		_ = st.FinishPreparedApproval(writeCtx, ix.ID, snap.createdAt, state)
		cancel()
	}
	historyStatus := "cancelled"
	journalStatus := "cancelled"
	res := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
	notice := approvalRestartCancelledText
	switch state {
	case db.PreparedApprovalExpired:
		historyStatus = "expired"
		journalStatus = "expired"
		res = proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
		notice = "The approval window ended before the owner answered; nothing was executed."
	case db.PreparedApprovalFailed:
		historyStatus = "failed"
		journalStatus = "failed"
		notice = "The assistant restarted while the approved operation was executing. Its execution outcome is uncertain: check current state before retrying; do not assume it applied or that nothing changed."
	case db.PreparedApprovalCompleted:
		historyStatus = "resolved"
		journalStatus = "resolved"
		allow := true
		res = proto.Resolution{Allow: &allow}
	case db.PreparedApprovalDenied:
		historyStatus = "resolved"
		journalStatus = "denied"
		allow := false
		res = proto.Resolution{Allow: &allow}
	}
	histErr := s.recordEndOccurrenceStrict(ix, historyStatus, &res)
	s.tellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
	if snap.hasJournal && ix.MachineID != "" && ix.SessionID != "" &&
		(state == db.PreparedApprovalExpired || state == db.PreparedApprovalCancelled || state == db.PreparedApprovalFailed) {
		s.finishDurableJournal(ctx, ix, journalStatus, notice, histErr == nil)
	}
}

// ---- Assistant durable builders and deterministic executors ----

type assistantSettingDurableArgs struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value,omitempty"`
}

type assistantSettingDurableMeta struct {
	Lang                string `json:"lang"`
	Proposal            string `json:"proposal"`
	ExpectedDigest      string `json:"expected_digest"`
	ApplyChecksProposal bool   `json:"apply_checks_proposal,omitempty"`
}

// assistantSettingDurable is the durable descriptor of a persona_settings card that changes one of the assistant's own
// settings, or applies a batch of them (action settings.BatchAction); nil for a sensitive change, which a restart
// never resumes.
func assistantSettingDurable(
	call ToolCall,
	toolName, action, key string,
	value json.RawMessage,
	lang i18n.Lang,
	proposal, expectedDigest string,
	sensitive, applyChecksProposal bool,
	card proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	if sensitive {
		return nil
	}
	rawArgs, err := json.Marshal(assistantSettingDurableArgs{Action: action, Key: key, Value: value})
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyAssistantSetting, toolName, rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(assistantSettingDurableMeta{
		Lang:                string(lang),
		Proposal:            proposal,
		ExpectedDigest:      expectedDigest,
		ApplyChecksProposal: applyChecksProposal,
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(call.MachineID, call.SessionID).
		WithPolicy(card.DecisionClass, card.Private, false).
		WithOccurrence(card.ID, card.CreatedAt, card.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) executeDurableAssistantSetting(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var a assistantSettingDurableArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &a); err != nil {
		return "", fmt.Errorf("%w: invalid durable setting arguments: %v", approvalops.ErrNotApplied, err)
	}
	var meta assistantSettingDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.Proposal == "" {
		return "", fmt.Errorf("%w: invalid durable setting metadata", approvalops.ErrNotApplied)
	}
	call := ToolCall{MachineID: d.MachineID(), SessionID: d.SessionID(), Name: d.ToolName()}
	if a.Action == settings.BatchAction && len(a.Value) > 0 {
		req, err := settings.ParseBatchDurable(a.Value)
		if err != nil {
			return "", fmt.Errorf("%w: invalid durable batch setting arguments", approvalops.ErrNotApplied)
		}
		l := i18n.Lang(meta.Lang)
		if l == "" {
			l = s.lang(ctx)
		}
		return settings.ApplyBatch(ctx, req, l, s.batchSettingsHooks(call), nil, meta.Proposal, meta.ExpectedDigest)
	}
	return s.applyDurableOwnSetting(ctx, call, a.Action, a.Key, a.Value, meta.Lang, meta.Proposal, meta.ExpectedDigest)
}

func buildHubSettingDurable(ix proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
	d, err := approvalops.NewDurable(approvalops.FamilyHubSetting, cmp.Or(ix.ToolName, "persona_settings"), json.RawMessage(`{}`))
	if err != nil {
		return nil
	}
	d = d.WithOrigin(ix.MachineID, ix.SessionID).
		WithPolicy(ix.DecisionClass, ix.Private, ix.Secret).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) executeDurableHubSetting(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	bridge, ok := s.hub.(hubPreparedBridge)
	if !ok {
		return "", fmt.Errorf("%w: hub prepared approval bridge is unavailable", approvalops.ErrNotApplied)
	}
	return bridge.ApplyPreparedHub(ctx, d.InteractionID(), r)
}

func (s *Service) discardDurableHubSetting(ctx context.Context, d approvalops.Durable, status string) {
	bridge, ok := s.hub.(hubPreparedBridge)
	if !ok {
		return
	}
	bridge.DiscardPreparedHub(ctx, d.InteractionID(), status)
}
