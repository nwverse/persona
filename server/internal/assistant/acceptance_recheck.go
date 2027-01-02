package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

func deliveryRecheckKey(at time.Time, delivery *todobook.ReviewDelivery) string {
	var keyDelivery *todobook.ReviewDelivery
	if delivery != nil {
		cp := *delivery
		// Key on the substantive snapshot: metadata bumps (RepoRevision/Stage) and the
		// audit-only OwnerAttestation (its facts are top-level fields) must not drift the key.
		if cp.DeliverySnapshot {
			cp.RepoRevision, cp.Stage, cp.OwnerAttestation = nil, nil, nil
		}
		keyDelivery = &cp
	}
	raw, _ := json.Marshal(struct {
		At       time.Time
		Delivery *todobook.ReviewDelivery
	}{at.UTC(), keyDelivery})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *Service) currentRecheckDelivery(ctx context.Context, t todobook.Todo) (*todobook.ReviewDelivery, error) {
	brief, _ := s.tbriefs.CommittedOfTodo(s, t.ID)
	links, issues, excluded, revision, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL)
	if err != nil {
		return nil, err
	}
	prs := deliveryPRURLs(t, links, excluded, s.settings(ctx).PRValidation)
	return s.deliveryProof(ctx, t, brief.CompletionModeNow, revision, prs, issues)
}

func (s *Service) attestationForAnswer(ctx context.Context, t todobook.Todo, a *acceptance.Ask, label, id string) *assistantwire.TodoOwnerAttestation { // #33743
	if a == nil || a.ByDefault {
		return nil
	}
	i := slices.IndexFunc(a.Options, func(o todobook.DecisionOption) bool { return o.Label == label })
	if i < 0 || !taskapp.AnswerAttests(ctx.Value(ownerDecisionCardKey{}) == true, a.ByDefault, a.WhyOwner, a.Options[i]) {
		return nil
	}
	p, err := s.currentRecheckDelivery(ctx, t)
	if err != nil || p == nil {
		return nil
	}
	at := taskapp.BuildAttestation(id, projection.DecisionAskID(a.AskedAt), decisionText(label), a.WhyOwner, string(p.CompletionMode), p.Gate, p.DeliveryPRs, p.DeliveryIssues, p.PRHeads, p.RepoRevision, time.Now().UTC())
	return &at
}

func (s *Service) liftingAttestation(t todobook.Todo, p *todobook.ReviewDelivery) *assistantwire.TodoOwnerAttestation {
	a, ok := s.accept.Ask(t.ID)
	if !ok || a.Answer == nil || a.Answer.Attestation == nil || p == nil || t.ReopenedAt != nil && a.Answer.Attestation.AttestedAt.Before(*t.ReopenedAt) {
		return nil
	}
	at := a.Answer.Attestation
	if taskapp.AttestationMatches(*at, string(p.CompletionMode), p.Gate, p.DeliveryPRs, p.DeliveryIssues, p.PRHeads, p.RepoRevision) {
		return at
	}
	return nil
}

func (s *Service) finishAcceptanceAttestation(ctx context.Context, id string, askedAt time.Time, a *acceptance.Ask, receipt agentdelivery.DecisionAnswerReceipt) (acceptResult, error) {
	receipt.Delivery = decisionAnswerNone
	if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
		return acceptResult{}, err
	}
	s.signal(supervisequeue.Signal{Todo: id, Kind: supervisequeue.SigCheck, Report: supervisequeue.CheckDecidedReport, Key: "acceptance_attested@" + a.AskedAt.UTC().Format(time.RFC3339Nano), Detail: receipt.Choice, Decision: s.signalDecision(ctx, a)})
	return acceptSucceeded(), nil
}

var (
	errAcceptDeliveryHost  = i18n.Err("assistant-reports.accept_delivery_host")
	errAcceptDeliveryQuery = i18n.Err("assistant-reports.accept_delivery_query")
)

func (s *Service) resolveOwnerPassDelivery(ctx context.Context, t todobook.Todo, saved *todobook.ReviewDelivery) (*todobook.ReviewDelivery, error) {
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return nil, err
	}
	_, tracksLinks := s.store().(todoRepositoryStore)
	legacyIncomplete := saved == nil || saved.Gate == "" || saved.Stage == nil || !saved.DeliverySnapshot || (tracksLinks && saved.RepoRevision == nil)

	if !legacyIncomplete {
		switch todobook.DeliveryChangeReason(saved, current) {
		case "":
			// Substantive delivery is unchanged. Refresh RepoRevision and Stage for the closure
			// transaction guard so non-substantive metadata updates (such as PR title refreshes or
			// reference-link edits) do not block Pass while concurrent writes remain guarded.
			resolved := *current
			resolved.Gate = saved.Gate
			return &resolved, nil
		case "repository":
			return nil, db.ErrTodoRepositoryRevision
		default:
			return nil, db.ErrTodoDeliveryChanged
		}
	}

	// Legacy or schema-upgraded review record (missing VerifiedDelivery, Gate, Stage, DeliverySnapshot, or RepoRevision).
	// If any preserved fields already indicate a substantive or policy change, reject immediately without forge I/O.
	if saved != nil {
		if saved.CompletionMode != current.CompletionMode || (saved.Gate != "" && !taskapp.DeliveryGateCovers(saved.Gate, current.Gate)) {
			return nil, db.ErrTodoDeliveryChanged
		}
		if saved.Stage != nil && current.Stage != nil &&
			(saved.Stage.PR != current.Stage.PR || !slices.Equal(saved.Stage.PRs, current.Stage.PRs)) {
			return nil, db.ErrTodoDeliveryChanged
		}
		if saved.DeliverySnapshot {
			if !slices.Equal(saved.DeliveryPRs, current.DeliveryPRs) || !slices.Equal(saved.DeliveryIssues, current.DeliveryIssues) {
				return nil, db.ErrTodoRepositoryRevision
			}
			if taskapp.PRHeadsChanged(saved.PRHeads, current.PRHeads) {
				return nil, db.ErrTodoDeliveryChanged
			}
		} else if saved.Stage != nil && tracksLinks && saved.RepoRevision != nil && current.RepoRevision != nil && *saved.RepoRevision != *current.RepoRevision {
			if current == nil || len(current.DeliveryIssues) > 0 || !taskapp.LegacyStageCovers(saved.Stage.PR, saved.Stage.PRs, current.DeliveryPRs) {
				return nil, db.ErrTodoRepositoryRevision
			}
		}
	}

	// A pre-snapshot proof whose Gate, Stage, and RepoRevision still match needs no external forge check.
	if saved != nil && saved.Gate != "" && saved.Stage != nil &&
		(!tracksLinks || (saved.RepoRevision != nil && current.RepoRevision != nil && *saved.RepoRevision == *current.RepoRevision)) {
		resolved := *current
		resolved.Gate = saved.Gate
		return &resolved, nil
	}

	// Re-verify legacy tasks lacking proof fields live against the current delivery gate and mode.
	qualified, err := s.qualifyDelivery(ctx, t)
	if err != nil {
		var lookupErr *deliveryLookupError
		if errors.As(err, &lookupErr) {
			return nil, lookupErr.owner
		}
		return nil, db.ErrTodoDeliveryChanged
	}
	return qualified, nil
}

func (s *Service) checkLocalDelivery(ctx context.Context, id string, proof *todobook.ReviewDelivery) error {
	if s.todoDB() != nil {
		return nil
	}
	t, ok := s.book().Now(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	if todobook.DeliveryChangeReason(proof, current) != "" {
		return db.ErrTodoDeliveryChanged
	}
	return nil
}

func (s *Service) requestAcceptanceRecheck(ctx context.Context, id string) error {
	t, ok := s.book().Now(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	review := todobook.OwnerDeliveryReview(t.Supervision)
	if review == nil || t.DoneAt != nil {
		return nil
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	at := review.At
	key := deliveryRecheckKey(at, current)
	proofGuard := reviewDeliveryGuard(current, db.TodoReviewGuard{})
	out, _, err := s.book().RequestAcceptanceRecheck(ctx, id, at, current, key, proofGuard, s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		return err
	}
	s.ledgerCommitEffects(ctx, id, out)
	s.notifyLedgerProgress(out.Progress())
	return s.enqueueAcceptanceRecheck(ctx, id)
}

func (s *Service) enqueueAcceptanceRecheck(ctx context.Context, id string) error {
	t, ok := s.book().Now(id)
	if !ok || t.DoneAt != nil {
		return nil
	}
	pending := todobook.PendingDeliveryRecheck(t.Supervision)
	if pending == nil || t.Supervision.Supervisor == "" {
		return nil
	}
	if !s.signalReplacing(nil, supervisequeue.Signal{Todo: id, Kind: supervisequeue.SigAcceptanceRecheck, Key: pending.Key, At: pending.At, To: t.Supervision.Supervisor}) {
		return nil
	}
	key := pending.Key
	out, _, err := s.book().EnqueueAcceptanceRecheck(ctx, id, key, s.supervisionDB(), s.todoDB() != nil)
	if err != nil {
		return err
	}
	s.ledgerCommitEffects(ctx, id, out)
	s.notifyLedgerProgress(out.Progress())
	return nil
}

// A ledger write can precede its outbox write across a crash or a temporary refusal.
// Reconciliation resumes that request; the existing durable signal fingerprint prevents a second delivery.
func (s *Service) sweepAcceptanceRechecks(ctx context.Context) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	for _, t := range s.book().PendingRechecks(ctx) {
		if err := s.requestAcceptanceRecheck(ctx, t.ID); err != nil {
			s.logf("task %s: retry acceptance recheck: %v", t.ID, err)
		}
	}
}

func (s *Service) acceptanceRecheckDigestEntry(ctx context.Context, g supervisequeue.Signal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.book().Now(g.Todo)
	if !ok || t.DoneAt != nil {
		return prompts.SuperviseEntry{}, false, false
	}
	p := todobook.PendingDeliveryRecheck(t.Supervision)
	if p == nil || p.Key != g.Key {
		return prompts.SuperviseEntry{}, false, false
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: supervisequeue.SigReview, Link: todoLink(web, t.ID), DoneWhen: t.Supervision.DoneWhen,
		Detail: prompts.RenderAcceptanceRecheck(prompts.AcceptanceRecheck{Language: answerLanguage(string(s.botLang(ctx))), TodoID: t.ID, Key: p.Key, Reason: p.Reason})}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

func (s *Service) confirmAcceptanceRecheck(ctx context.Context, t todobook.Todo, key string) error {
	p := todobook.PendingDeliveryRecheck(t.Supervision)
	stale := errors.New(i18n.T(s.lang(ctx), "assistant-reports.acceptance_recheck_stale", nil))
	if p == nil || key == "" || key != p.Key {
		return stale
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	review := todobook.OwnerDeliveryReview(t.Supervision)
	if deliveryRecheckKey(review.At, current) != p.Key {
		if err := s.requestAcceptanceRecheck(ctx, t.ID); err != nil {
			return err
		}
		return stale
	}
	return nil
}
