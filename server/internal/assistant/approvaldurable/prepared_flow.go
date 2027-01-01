// Persona: layer application

package approvaldurable

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Origin reports whether a live conversation is known to the origin machine.
type Origin interface {
	OriginEvidence(ctx context.Context, machine, session string) (listed bool, err error)
}

// Preparation is the card preparation the prepared wait needs from the root.
type Preparation interface {
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	OwnCard(ctx context.Context, ix proto.Interaction) proto.Interaction
	TryAutonomousPreparedCard(ctx context.Context, ix *proto.Interaction, op *approvalops.Operation) (approvalops.Outcome, bool, error)
}

// Publication is the fleet/todo publication side effects of a prepared card.
type Publication interface {
	RestoreFleetCards(ctx context.Context)
	JustMeNow(machine, session string) bool
	BindInteractionTodo(ctx context.Context, ix proto.Interaction) proto.Interaction
	PhysicalAliases(machine string) []string
	CleanTitle(ix proto.Interaction) proto.Interaction
	Record(ix proto.Interaction)
	Announce(ix proto.Interaction)
}

// Burst observes card-burst escalation for a published card.
type Burst interface {
	ObserveBurst(ctx context.Context, ix proto.Interaction) cardburstVerdict
	NoteCardBurstTripped(ix proto.Interaction, v cardburstVerdict)
}

type cardburstVerdict = cardburst.Verdict

// Prepared is one wait or publication value binding. It owns no card table;
// the card book and the root capabilities are injected.
type Prepared struct {
	p       RecoveryPort
	admiss  *cardbook.Admissions
	origin  Origin
	prep    Preparation
	wait    CardWait
	pub     Publication
	burst   Burst
	mirrors Mirrors
}

// NewPrepared assembles the prepared-card value. Construction has no I/O.
func NewPrepared(p RecoveryPort, admissions *cardbook.Admissions, origin Origin, prep Preparation, wait CardWait, pub Publication, burst Burst, mirrors Mirrors) Prepared {
	return Prepared{p: p, admiss: admissions, origin: origin, prep: prep, wait: wait, pub: pub, burst: burst, mirrors: mirrors}
}

// LiveOrigin reports whether the origin conversation is currently reachable.
// An error fails open: the card is kept rather than treated as origin-less.
func (v Prepared) LiveOrigin(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	listed, err := v.origin.OriginEvidence(ctx, machine, session)
	if err != nil {
		return true
	}
	return listed
}

// Wait registers an authoritative prepared approval and waits for its answer.
func (v Prepared) Wait(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	if ReservedCard(ix) || ix.Kind != proto.IxPermission || op.Apply == nil {
		return approvalops.Outcome{}, fmt.Errorf("%w: %w", approvalops.ErrNotApplied, cardbook.ErrCannotAsk)
	}
	if out, planned, err := ownercard.ApplyPlanCard(ctx, ix, op); planned {
		return out, err
	}
	if proto.InternalMaintenanceApproval(ix) {
		NotifyOnRegistered(ctx)
		return WaitOneShotPreparedCard(ctx, ix, op, v.prep.Ask)
	}
	if out, ok, err := v.prep.TryAutonomousPreparedCard(ctx, &ix, &op); ok {
		return out, err
	}
	var registered atomic.Bool
	waitCtx := WithOnRegistered(ctx, func() { registered.Store(true) })
	state := cardbook.NewPrepared(waitCtx, op, !v.LiveOrigin(ctx, ix.MachineID, ix.SessionID))
	_, err := v.wait.WaitInteractionPrepared(waitCtx, v.prep.OwnCard(ctx, ix), state)
	outcome, _, waiting, resultErr := state.Result(v.p.Cards())
	return FinalizeWaitOutcome(outcome, err, resultErr, waiting, registered.Load(), ctx.Err())
}

// Publish registers and announces an already-frozen detached prepared card
// after background async composition finished.
func (v Prepared) Publish(ctx context.Context, ix proto.Interaction, op approvalops.Operation, fixedCreatedAt time.Time) error {
	if ReservedCard(ix) || ix.Kind != proto.IxPermission || op.Apply == nil {
		return cardbook.ErrCannotAsk
	}
	v.pub.RestoreFleetCards(ctx)
	unlockAdmission := v.admiss.Lock(ix.ID)
	admissionHeld := true
	releaseAdmission := func() {
		if admissionHeld {
			admissionHeld = false
			unlockAdmission()
		}
	}
	defer releaseAdmission()
	ix = v.pub.CleanTitle(v.prep.OwnCard(ctx, ix))
	ix.CanClarify, ix.NoHandBack = true, true
	ix.Private = ix.Private || v.pub.JustMeNow(ix.MachineID, ix.SessionID)
	ix.CreatedAt = fixedCreatedAt
	deadline := time.Now().Add(v.p.WaitingWindow()).UTC()
	ix.ExpiresAt = deadline
	if !ix.MirrorMain {
		if _, ok := v.mirrors.Main(ctx, ix); ok {
			ix.MirrorMain = true
		}
	}
	ix = v.pub.BindInteractionTodo(ctx, ix)
	var durable *approvalops.Durable
	if op.Durable != nil {
		defer v.p.Durable().ClearComposing(ix.ID)
		d, ok, promErr := v.p.Durable().PromoteOrPersist(ctx, ix, op, v.pub.PhysicalAliases)
		if promErr != nil {
			return promErr
		}
		if ok {
			durable = d
			ix.Resumable = true
		}
	}
	if burst := v.burst.ObserveBurst(ctx, ix); burst.Tripped() {
		if res, ok := burst.FailClosedResolution(ix); ok {
			v.p.Durable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
			v.burst.NoteCardBurstTripped(ix, burst)
			return errors.New(res.Message) //nolint:err113 // fixed product message
		}
	} else if note := burst.CoalesceNote(); note != "" {
		ix.Reason = strings.TrimSpace(ix.Reason + " " + note)
	}
	var waitingUntil time.Time
	if ix.Resumable && durable != nil {
		waitingUntil = deadline
	}
	steps, jp := v.p.Journal()
	if err := steps.Start(jp, ctx, ix, waitingUntil); err != nil {
		v.p.Durable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
		return err
	}
	draft := cardbook.NewDraft(ix, time.Time{}).Prepared(cardbook.NewRetained(v.p.RunCtx(), op, durable, deadline)).Kept(v.p.Windows(), false)
	placed := v.p.Cards().Register(draft, nil)
	if old := placed.Replaced(); old != nil {
		(ResolveFlow{}).Publish(v.p, old, "cancelled")
	}
	v.pub.Record(ix)
	releaseAdmission()
	if card, ok := v.p.Cards().View(ix.ID); ok && v.p.Cards().IsCurrent(placed.Card()) && card.StillPending() {
		v.pub.Announce(ix)
		v.p.ArmPendingReminder(ix)
	}
	return nil
}

// DisplayLanguage resolves the language for a displayed card.
type DisplayLanguage interface {
	Lang(ctx context.Context) i18n.Lang
}

// NoticeSource provides the durable card notice for message-send cards.
type NoticeSource interface {
	Durable() *Component
}

// Display applies the staleness/coordination presentation rules to a card. It
// reads the language and durable notice only after the structural filter.
func Display(ctx context.Context, ix proto.Interaction, language DisplayLanguage, notices NoticeSource) proto.Interaction {
	if ix.Kind != proto.IxPermission || !ix.CanClarify || ix.CreatedAt.IsZero() || ix.Secret {
		return ix
	}
	lang := i18n.Default
	if language != nil {
		lang = language.Lang(ctx)
	}
	if notices != nil && ix.ToolName == "message_send" {
		if notice := notices.Durable().CardNotice(ix.ID, ix.CreatedAt); notice != "" {
			ix = cardpolicy.ApplyCoordinationNotice(ix, lang, notice)
		}
	}
	return ApplyStalenessNotice(ix, lang, time.Now())
}
