// Persona: layer application

package approvaldurable

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// DetachedReplayPort is the recovered original-hook replay's view of the root.
// It extends the recovery port with the manager recovery limit, the recorded
// occurrence check and the outcome reads. Journal/card restoration uses the
// JournalPort handed to the flow.
type DetachedReplayPort interface {
	RecoveryPort

	RecoveryLimit() time.Duration
	CheckRecordedInteractionOccurrence(ctx context.Context, ix proto.Interaction) error
	ReplayOutcome(id string) (proto.Resolution, bool)
	OriginalOutcomeStatus(ctx context.Context, id string) (string, error)
}

// CardWait is the node-entry wait and no-hand-back facts the detached resume
// needs from the root.
type CardWait interface {
	PermissionNoHandBack(ix proto.Interaction, inAssistant bool) bool
	WaitInteractionPrepared(ctx context.Context, ix proto.Interaction, prepared *cardbook.Prepared) (proto.Resolution, error)
}

// replayStoredOccurrence reads ix.ID's full stored interaction when the store
// records interactions and compares the occurrence with the request.
func replayStoredOccurrence(p DetachedReplayPort, ctx context.Context, ix proto.Interaction) (stored proto.Interaction, same, ok bool, err error) {
	recorder, okStore := p.Store().(interactionRecorder)
	if !okStore {
		return proto.Interaction{}, false, false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, p.HistoryTimeout())
	defer cancel()
	rec, err := recorder.InteractionRecord(readCtx, ix.ID)
	if err != nil {
		return proto.Interaction{}, false, true, err
	}
	if rec == nil {
		return proto.Interaction{}, false, true, nil
	}
	return rec.Interaction, askround.SameOccurrence(ix, rec.Interaction), true, nil
}

// replayJournal finds ix's own entry, falling back to a legacy entry that has
// only the update-time cutoff. The original node can replay with a fresh display
// timestamp, so the exact stored call's creation time decides the match.
func (f *JournalFlow) replayJournal(p DetachedReplayPort, jp JournalPort, ctx context.Context, ix proto.Interaction) (JournalEntry, bool, error) {
	entry, found, err := f.Record(jp, ctx, ix)
	if found || err != nil {
		return entry, found, err
	}
	legacy, found, err := f.find(jp, ctx, func(a JournalEntry) bool {
		return a.ID == ix.ID && a.MachineID == ix.MachineID && a.SessionID == ix.SessionID &&
			a.CreatedAt.IsZero() && a.Fingerprint == ""
	})
	if !found || err != nil {
		return JournalEntry{}, false, err
	}
	rec, same, ok, readErr := replayStoredOccurrence(p, ctx, ix)
	if !ok || readErr != nil || !same {
		return JournalEntry{}, false, readErr
	}
	// This is the legacy fallback: the entry has no explicit occurrence time or
	// fingerprint. Match the stored call by the original update-time cutoff, not
	// by MatchesStored's WaitingUntil/CreatedAt equality, which rejects every
	// normal timestamp for a zero CreatedAt even though the old record is valid.
	return legacy, legacy.Matches(rec), nil
}

// JournaledDetachedReplay handles a recovered original before it can reach an
// Always rule or register a fresh executable operation. An active process-local
// prepared approval is not recovered: its reconnecting hook keeps the ordinary
// prepared waiter. The returned resolution is always non-executing, even if an
// older terminal database row contained an Allow.
func (f *JournalFlow) JournaledDetachedReplay(p DetachedReplayPort, jp JournalPort, ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	entry, found, err := f.replayJournal(p, jp, ctx, ix)
	if err != nil || !found {
		return proto.Resolution{}, false, err
	}
	// An original hook may reconnect before either startup pass. It has
	// already released its turn and must never spend the continuation itself.
	if !entry.Live && entry.UnansweredDetached() {
		waiting, err := retainDetachedWaiting(jp, ctx, entry)
		if err == nil && waiting && !ownsDetachedWaiting(jp, entry) {
			// An original hook can arrive before either startup pass. Complete
			// journal finalization before asking fleet restore to expose the card.
			f.mu.Lock()
			ready := f.recoveryDone
			f.mu.Unlock()
			if ready {
				jp.RestoreInteractions(ctx)
			} else {
				f.RecoverManager(jp, p.RecoveryLimit())
			}
			// Restoration may have taken the card past its original deadline or
			// observed a terminal row while finalizing the batch.
			waiting, err = retainDetachedWaiting(jp, ctx, entry)
		}
		if err != nil {
			p.Logf("defer restoring detached approval %s: %v", ix.ID, err)
			f.mu.Lock()
			f.retryRecoveryLocked(jp)
			f.mu.Unlock()
		}
		if err != nil || waiting {
			if ownsDetachedWaiting(jp, entry) {
				return cardpolicy.WaitingResolution(ix.ID), true, nil
			}
			return proto.Resolution{Dismiss: true, Pending: true, ApprovalID: ix.ID,
				Message: "The approval is being restored. The command has not executed. Wait for the owner’s decision."}, true, nil
		}
	}
	if err := p.CheckRecordedInteractionOccurrence(ctx, ix); err != nil {
		return proto.Resolution{}, true, err
	}
	if jp.Cards().LocalPreparedCard(ix.ID) {
		return proto.Resolution{}, false, nil
	}
	f.mu.Lock()
	done := f.recoveryDone
	if !done {
		// Recovery will release delivery after its complete batch is final. Until
		// then, finalizing this replay must not start a drain of its siblings.
		f.recovering = true
	}
	f.mu.Unlock()
	if !done {
		if err := f.FinishRecoveredEntry(p, entry); err != nil {
			return proto.Resolution{}, true, err
		}
	}
	r, ended := p.ReplayOutcome(ix.ID)
	if !ended {
		r = proto.Resolution{Reason: "assistant_restarted"}
	}
	r.Allow, r.Approve, r.Pending = nil, nil, false
	r.Dismiss, r.ApprovalID = true, ix.ID
	if entry.Continuation && entry.Status == "approved" {
		r.Reason = proto.ReasonDetachedApproved
	}
	return r, true, nil
}

// DetachedOriginalReplay identifies the original resumable request whose card
// has a late grant or any recorded terminal outcome. The unused grant is enough
// while the outcome write is still in flight; history then prevents an Always
// rule from replacing the original Allow, Deny, expiry or failed outcome.
func (f *JournalFlow) DetachedOriginalReplay(p DetachedReplayPort, jp JournalPort, ctx context.Context, ix proto.Interaction) (bool, error) {
	if !ix.Resumable {
		return false, nil
	}
	unused, err := f.detached.Has(ctx, p.Store(), ix.ID)
	if err != nil {
		return false, err
	}
	if unused {
		return true, nil
	}
	_, journaled, err := f.Record(jp, ctx, ix)
	if err != nil {
		return false, err
	}
	if journaled {
		return true, nil
	}
	status, err := p.OriginalOutcomeStatus(ctx, ix.ID)
	if err != nil {
		return false, fmt.Errorf("read the original detached approval outcome: %w", err)
	}
	return status != "" && status != "pending", nil
}

// NodeEndAfterRelease reports whether a late release acknowledgement found the
// pending detachable command's durable journal.

// ProtectsLegacyEnd reports whether a legacy ID-only node end is protected by
// an applying/unfinished journal entry. A read error is returned so the caller
// continues with the strict occurrence read.
func (f *JournalFlow) ProtectsLegacyEnd(ctx context.Context, p platform.Base, id string) (bool, error) {
	_, found, err := f.find(p, ctx, func(a JournalEntry) bool {
		legacyCommand := a.CreatedAt.IsZero() && (a.Kind == "" || a.Kind == proto.IxPermission)
		if a.ID != id || a.Finalized || (a.Fingerprint == "" && !legacyCommand) {
			return false
		}
		return a.Status == "applying" || a.Result != "" || !a.WaitingUntil.IsZero()
	})
	return found, err
}

// ReleasedEnd reports whether a late release acknowledgement found the pending
// detachable command's journal. Non-detachable or non-resumable cards are not
// released here.
func (f *JournalFlow) ReleasedEnd(ctx context.Context, p platform.Base, ix proto.Interaction) (bool, error) {
	if !ix.Detachable || !ix.Resumable {
		return false, nil
	}
	entry, found, err := f.Record(p, ctx, ix)
	return NodeEndAfterRelease(ix, entry, found), err
}

func NodeEndAfterRelease(ix proto.Interaction, entry JournalEntry, found bool) bool {
	return found && entry.MatchesStored(ix) &&
		(entry.CanResumeDetached(ix) || entry.Status == "applying" || entry.Result != "")
}
