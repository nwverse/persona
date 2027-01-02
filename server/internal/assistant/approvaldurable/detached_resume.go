// Persona: layer application

package approvaldurable

import (
	"context"
	"errors"
	"fmt"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/proto"
)

// Resume runs the detached continuation and original-replay section of a node
// interaction entry. handled is true when the entry has a final answer; the
// caller continues with its ordinary observer/autonomous/Always flow when it
// is false. The no-hand-back flag is set before replay at the same point as
// the original entry.
func (d *Delivery) Resume(ctx context.Context, p DetachedReplayPort, wait CardWait, ix *proto.Interaction, inAssistant bool) (proto.Resolution, bool, error) {
	if ix.ContinueApprovalID != "" {
		if ix.Detachable && ix.ID != "" && ix.ID != string(ix.ContinueApprovalID) {
			if r, found, err := d.Consume(ctx, *ix); found || err != nil {
				return r, true, err
			}
		}
		return proto.Resolution{Dismiss: true}, true, nil
	}
	if ix.Kind == proto.IxPermission {
		ix.NoHandBack = wait.PermissionNoHandBack(*ix, inAssistant)
	}
	if ix.Detachable && ix.Resumable {
		if r, ok, err := d.f.JournaledDetachedReplay(p, d, ctx, *ix); err != nil {
			return proto.Resolution{}, true, err
		} else if ok {
			return r, true, nil
		}
		replay, err := d.f.DetachedOriginalReplay(p, d, ctx, *ix)
		if err != nil {
			return proto.Resolution{}, true, err
		}
		if replay {
			r, err := d.WaitDetached(ctx, p, wait, *ix)
			return r, true, err
		}
	}
	if ix.Detachable {
		if r, ok, err := d.Consume(ctx, *ix); err != nil {
			return r, true, err
		} else if ok {
			return r, true, nil
		}
	}
	return proto.Resolution{}, false, nil
}

// detachedApproval builds the prepared operation for a detached command. The
// Apply closure only mints a continuation grant after the original caller was
// released; it never lets the card execute the call itself.
func (f *JournalFlow) detachedApproval(p RecoveryPort, ix proto.Interaction, prepare func(approvalops.Operation) *cardbook.Prepared) *cardbook.Prepared {
	var state *cardbook.Prepared
	state = prepare(approvalops.Operation{
		Denied:     "The owner denied this command. Nothing was executed. Do not retry it or create another approval for the same call.",
		Unanswered: "The approval ended without an owner Allow. Nothing was executed; do not retry unless the owner asks.",
		Apply: func(applyCtx context.Context, r proto.Resolution) (string, error) {
			cards := p.Cards()
			if !cards.LetGo(state) {
				if r.Remembered {
					return "A newer Always allow covers this exact command through the original hook.", nil
				}
				return "The owner allowed this exact command through the original hook.", nil
			}
			if r.Remembered {
				cards.ReportAs(state, "covered")
				return "A newer Always allow covers this exact call. This older card executed nothing and requests no automatic retry; check whether the call already ran before making a later explicit call.", nil
			}
			if err := f.detached.Put(applyCtx, p.Store(), ix, r); err != nil {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
			}
			cards.ReportAs(state, "approved")
			return cardpolicy.DetachedContinuationText(ix, r), nil
		},
	})
	return state
}

// WaitDetached waits on a detached approval card. An immediate Allow is a
// continuation fact, never an execution permit; the only Allow for a late
// approved call comes from Consume.
func (d *Delivery) WaitDetached(ctx context.Context, p RecoveryPort, wait CardWait, ix proto.Interaction) (proto.Resolution, error) {
	state := d.f.detachedApproval(p, ix, func(op approvalops.Operation) *cardbook.Prepared {
		return cardbook.NewPrepared(ctx, op, false)
	})
	res, err := wait.WaitInteractionPrepared(ctx, ix, state)
	_, _, waiting, resultErr := state.Result(p.Cards())
	if errors.Is(err, ErrApprovalClarifying) {
		if waiting {
			return cardpolicy.WaitingResolution(ix.ID), nil
		}
		text := approvalops.ClarifyingText
		return proto.Resolution{Dismiss: true, Pending: true, ApprovalID: ix.ID, Message: text}, nil
	}
	if err == nil {
		err = resultErr
	}
	if err != nil {
		return proto.Resolution{}, err
	}
	if res.ApprovalID != "" && res.Allow != nil && *res.Allow {
		r := proto.Resolution{Dismiss: true, ApprovalID: res.ApprovalID,
			Message: "The one-time continuation for this approval was already consumed or must be consumed by its exact retry; do not replay the original approval."}
		if !res.Remembered {
			r.Reason = proto.ReasonDetachedApproved
		}
		return r, nil
	}
	return res, nil
}

// RestoreDetached rebuilds the retained prepared card for a stored detached
// command that still has a resumable journal entry, or reports keep=false when
// the entry cannot resume. A different occurrence is kept but yields no card.
func (f *JournalFlow) RestoreDetached(p RecoveryPort, ix, stored proto.Interaction, entry JournalEntry) (*cardbook.Prepared, bool) {
	if !ix.Detachable || entry.ID == "" || !entry.MatchesStored(stored) {
		return nil, true
	}
	if !ix.CreatedAt.Equal(stored.CreatedAt) || !entry.CanResumeDetached(stored) || !entry.WaitingUntil.After(time.Now()) {
		return nil, false
	}
	ix.ExpiresAt = stored.ExpiresAt
	return f.detachedApproval(p, ix, func(op approvalops.Operation) *cardbook.Prepared {
		return cardbook.NewRetained(p.RunCtx(), op, nil, stored.ExpiresAt)
	}), true
}
