package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentpick"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/parkconsent"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the assistant's task_review tool ----

func isFormerMain(cfg Settings, id string) bool {
	return id != "" && slices.ContainsFunc(cfg.Former, func(f FormerMain) bool { return f.SessionID == id })
}

// reviewsNow asks canReviewLedger again on the task as it is when called.
func (s *Service) reviewsNow(ctx context.Context, self, id string) func() bool {
	return func() bool { t, ok := s.book().Now(id); return ok && s.canReviewLedger(ctx, self, t, t.Supervision) }
}

// canReviewLedger reports whether conversation self is the single conversation currently allowed to review task t
// under ledger v. Only the task's current supervisor (or a task leader's parent / legacy background) may review it;
// main chat cannot review a task another conversation supervises.
func (s *Service) canReviewLedger(ctx context.Context, self string, t todobook.Todo, v *todobook.Supervision) bool {
	if self == "" || (t.Origin == "" && (v == nil || v.Supervisor == "")) {
		return false
	}
	cfg := s.settings(ctx)
	isMain := s.isMain(ctx, self)
	if s.backgroundSupervises(ctx, self, t) {
		return true
	}
	if s.mayReviewForLeader(ctx, self, t) {
		return true
	}
	if v == nil || v.Supervisor == "" {
		if t.Origin != cfg.Main && (s.supervisionRoleOf(ctx, t.Origin).IsLeader() || s.liveSideSupervisor(ctx, t.Origin)) {
			return self == t.Origin
		}
		return isMain
	}
	sup := v.Supervisor
	if s.supervisionRoleOf(ctx, sup).IsLeader() {
		if d, _, loaded := s.directions().Snapshot(ctx, sup); loaded && d.Outside != nil {
			// Legacy reporting-only assignments have no reviewer conversation; their reminders already go to main.
			return isMain
		}
	}
	// An unassigned non-leader task (such as a main-chat task after main changed) belongs to the current main
	// conversation alone.
	if !v.Assigned() && !s.supervisionRoleOf(ctx, sup).IsLeader() && !s.isLeaderRef(sup) {
		return isMain
	}
	if sup == self {
		return !isFormerMain(cfg, self)
	}
	return isMain && isFormerMain(cfg, sup)
}

type taskReviewOption struct {
	todobook.DecisionOption
	FollowUpMessage *assistantwire.CompositeBotMessage `json:"follow_up_message,omitempty"`
}

type taskReviewArgs struct {
	TodoID                  string                 `json:"todo_id"`
	OwnerCancelDecisionID   string                 `json:"owner_cancel_decision_id"`
	OwnerDeliveryDecisionID string                 `json:"owner_delivery_decision_id"`
	Verdict                 string                 `json:"verdict"`
	ReworkKind              string                 `json:"rework_kind"`
	QualityDefect           bool                   `json:"quality_defect"`
	Checks                  []todobook.ReviewCheck `json:"checks"`
	Note                    string                 `json:"note"`
	// The conclusion card's (conclusion.go): accepted's outcome (done, or cannot be done), its one sentence of why and
	// its deliverable links; needs_user's concise first-screen headline, optional collapsible evidence_detail, and recommended option.
	Outcome        string                     `json:"outcome"`
	Headline       string                     `json:"headline"`
	Reason         string                     `json:"reason"`
	EvidenceDetail string                     `json:"evidence_detail"`
	VisualEvidence *acceptance.VisualEvidence `json:"visual_evidence"`
	Links          []todobook.VisualLink      `json:"links"`
	Link           string                     `json:"link"`
	Recommend      string                     `json:"recommend"`
	PriorDecision  string                     `json:"prior_decision"`
	NewContext     string                     `json:"new_context"`
	// needs_user's deadline and whether its recommendation can be undone (#3127, decision_deadline.go).
	Deadline   string `json:"deadline"`
	Reversible *bool  `json:"reversible"`
	// accepted: the owner is still to look at the result themselves (a UI change someone has to see); without it the
	// supervisor's acceptance passes the task's "Please verify" (#3240).
	UserCheck         bool   `json:"user_check"`
	DeliveryReviewKey string `json:"delivery_review_key"`
	// needs_user's decision (#3804, decision.go): why only the owner can decide, the options (the recommended first,
	// each with what it leads to) and what waiting costs.
	WhyOwner      string             `json:"why_owner"`
	Options       []taskReviewOption `json:"options"`
	Depth         string             `json:"depth"`
	CostOfWaiting string             `json:"cost_of_waiting"`
	QuestionQuote string             `json:"question_quote"`
	// needs_user: the decision can wait for the next daily briefing instead of a push now (#4930, decision_wait.go).
	CanWait bool `json:"can_wait"`
	// accepted: what was done beyond the brief (#3822, task_brief_result.go).
	AlsoDone []string `json:"also_done"`
	// accepted: work from the original brief left for a later decision or to-do.
	DeferredScope  string `json:"deferred_scope"`
	FollowUpTodoID string `json:"follow_up_todo_id"`
	FollowUpMode   string `json:"follow_up_mode"`
	// covered_by_todo_id (#31238, covered_by_task setting): the remaining work is already carried by another open task
	// with an Agent. Applies to accepted follow-up disposition and parked; never raises the internal-delay card.
	CoveredByTodoID string `json:"covered_by_todo_id"`
	// accepted: the supervisor takes back the needs_user it raised and accepts the task itself, quietly: no
	// conclusion card or push, its decision card closed as superseded (never recorded as the owner's choice).
	WithdrawNeedsUser bool `json:"withdraw_needs_user"`
	// parked (parked.go): until when it waits (a duration or a time; reason says for what), and on what kind of thing.
	Until            string                                 `json:"until"`
	WaitingOn        string                                 `json:"waiting_on"`
	Evidence         *todobook.ParkEvidence                 `json:"evidence"`
	RecheckURL       *string                                `json:"recheck_url_if_approval_required,omitempty"`
	Findings         *todobook.FindingReview                `json:"findings_review"`
	AutoReviewWaiver *assistantwire.AutoReviewWaiver        `json:"auto_review_waiver"`
	StageResult      *assistantwire.RolePipelineStageResult `json:"stage"`
}

// taskReviewCall is a task_review call that passed every check which needs no data: the arguments read, the owner's
// decision (needs_user, or a rework that carries one), the park (parked) and the deadline.
type taskReviewCall struct {
	args                   taskReviewArgs
	decision               reviewDecision
	decided                bool
	withdraw               bool
	park                   todobook.Parked
	deadline               time.Time
	recommendedHasFollowUp bool
}

// checkTaskReviewParkAdmission: the stricter supervisor-park gates on read evidence (never nil); a linked card the owner
// has (verifyParkInteraction) is the wait itself. Agent wait_until and old evidence skip it; running turns are refused.
func (s *Service) checkTaskReviewParkAdmission(ctx context.Context, t todobook.Todo, p todobook.Parked, connections taskapp.ParkConnections) error {
	c, held := s.fleet.cards.View(p.Evidence.InteractionID)
	ownerHasCard := p.Evidence.NextActor == "owner" && held && c.Told() && !c.Claimed()
	if err := parkwatch.Admission(p.Evidence.NextActor, p.OwnerDate || parkEvidenceHasExternalObject(p.Evidence), ownerHasCard); err != nil {
		return err
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.SessionID == "" {
			continue
		}
		connections.Observe(a.MachineID, s.tasks.turns.ProofEpoch)
		list, _, complete, listErr := s.sessionsMutedWithCompleteness(ctx, a.MachineID)
		if listErr != nil {
			return fmt.Errorf("parked is refused: cannot confirm that Agent %s is not executing (%v); retry when its computer is reachable", short(a.SessionID), listErr)
		}
		listed, executing := taskapp.ParkPresence(s.deletionRows(ctx, a.MachineID, list, false), a.SessionID, func(c proto.Session) (time.Time, bool) {
			c.MachineID = cmp.Or(c.MachineID, s.canonical(a.MachineID))
			return todobook.TaskReportedDone(t, c)
		})
		if executing || s.relays.QueueCount(a.SessionID) > 0 {
			return fmt.Errorf("parked is refused: Agent %s on %s is still executing a turn or background work; wait for it to stop and submit task_review again", short(a.SessionID), a.MachineID)
		}
		confirmed := a.MachineID != "" && complete && ctx.Err() == nil && s.machineFresh(a.MachineID)
		if confirmed && !listed {
			_, confirmed = taskapp.ProbeSessionStop(ctx, a.MachineID, a.SessionID, s.call, s.machineFresh, s.tasks.turns.ProofEpoch)
		}
		if !confirmed {
			return fmt.Errorf("parked is refused: cannot confirm that Agent %s is stopped; retry when its computer is reachable", short(a.SessionID))
		}
	}
	return nil
}

// readTaskReviewArgs is every check on a task_review call that needs neither the database nor the task: what the hub
// refuses before it looks the task up. The assistant's evaluation (notify_judgment_eval_test.go) reads a call with it,
// so a call the hub would refuse never counts as one that reached the owner.
func readTaskReviewArgs(ctx context.Context, args json.RawMessage, modelLed bool, now time.Time, coverEnabled bool) (taskReviewCall, error) {
	var a taskReviewArgs
	norm, err := reqbody.FoldIDAlias(args, "todo_id", "id")
	if err != nil {
		return taskReviewCall{}, reqbody.FormatTaskArgsError("arguments", err, "todo_id*, verdict*")
	}
	if err := json.Unmarshal(norm, &a); err != nil {
		return taskReviewCall{}, fmt.Errorf("arguments: %v", err)
	}
	if len(a.Links) > 0 {
		// Keep a distinct legacy link via normalizedCardLinks' dedup policy (#33237).
		strictLinks, linkErr := cardreport.StrictWithLegacy(a.Link, a.Links)
		if linkErr != nil {
			return taskReviewCall{}, linkErr
		}
		a.Links = strictLinks
	} else if linkErr := cardreport.ValidateLegacy(a.Link); linkErr != nil {
		return taskReviewCall{}, linkErr
	}
	if a.Link == "" && len(a.Links) > 0 {
		a.Link = a.Links[0].URL
	}
	a.Note = strings.TrimSpace(a.Note)
	a.ReworkKind = strings.TrimSpace(a.ReworkKind)
	if err := codereview.NormalizeAutoReviewWaiver(a.Verdict, a.AutoReviewWaiver); err != nil {
		return taskReviewCall{}, err
	}
	a.DeferredScope = clip(oneLine(a.DeferredScope), 600)
	a.FollowUpTodoID = strings.TrimSpace(a.FollowUpTodoID)
	a.FollowUpMode = taskapp.NormalizeFollowUpMode(a.FollowUpMode)
	a.CoveredByTodoID = strings.TrimSpace(a.CoveredByTodoID)
	withdraw := a.WithdrawNeedsUser
	if err := taskapp.ValidateVerdict(a.Verdict, a.ReworkKind, a.Note, a.Reason, withdraw, a.UserCheck, a.QualityDefect); err != nil {
		return taskReviewCall{}, err
	}
	if err := taskapp.ValidateFollowUpArgs(a.Verdict, a.DeferredScope, a.FollowUpTodoID, a.FollowUpMode, a.Note, a.Reason); err != nil {
		return taskReviewCall{}, err
	}
	a.Outcome = strings.TrimSpace(a.Outcome)
	reworkHasUnmet := slices.ContainsFunc(a.Checks, func(c todobook.ReviewCheck) bool { return !c.Met })
	if err := supervisepure.ValidateReviewPreDecision(a.Verdict, a.Outcome, a.CoveredByTodoID, coverEnabled, a.Note != "" || reworkescalation.RetryKey(a.Verdict, a.DeliveryReviewKey) != "", reworkHasUnmet); err != nil {
		return taskReviewCall{}, err
	}
	// A needs_user is a decision the owner can answer, or it is refused (#3804). A rework past its rounds becomes one
	// too, so it may carry the decision; whether it has to is known once the task is read (below).
	var decision reviewDecision
	decided := false
	if a.Verdict == todobook.ReviewNeedsUser || a.Verdict == todobook.ReviewRework && (a.WhyOwner != "" || len(a.Options) > 0) {
		options := make([]todobook.DecisionOption, len(a.Options))
		followUps := make([]*assistantwire.CompositeBotMessage, len(a.Options))
		for i, opt := range a.Options {
			if opt.DropsFindings != nil && (a.Verdict != todobook.ReviewNeedsUser || len(opt.DropsFindings) == 0 || strings.TrimSpace(opt.Label) == "") {
				return taskReviewCall{}, errors.New("drops_findings requires a labeled needs_user option with non-empty IDs")
			}
			options[i] = opt.DecisionOption
			followUps[i] = opt.FollowUpMessage
		}
		policy := decisionbrief.ForReview(ctx, a.Verdict == todobook.ReviewNeedsUser)
		d, err := readDecisionSpec(decisionSpec{
			WhyOwner:        a.WhyOwner,
			Headline:        a.Headline,
			Reason:          a.Reason,
			EvidenceDetail:  a.EvidenceDetail,
			Recommend:       a.Recommend,
			BriefMissing:    policy.Review(a.PriorDecision, a.NewContext, a.Recommend, a.Headline, a.Reason, options),
			CostOfWaiting:   a.CostOfWaiting,
			Options:         options,
			OptionFollowUps: followUps,
			VisualEvidence:  a.VisualEvidence,
		}, modelLed)
		if err != nil {
			return taskReviewCall{}, policy.Required(err)
		}
		decision, decided = d, true
		decision.Depth = a.Depth
	}
	if err := assistantwire.ValidateDepth(a.Depth); err != nil {
		return taskReviewCall{}, err
	}
	if a.Depth != "" && !decided {
		return taskReviewCall{}, errors.New("depth requires a decision")
	}
	recommendedHasFollowUp := decided && len(decision.OptionFollowUps) > 0 && decision.OptionFollowUps[0] != nil
	hasParkFields := strings.TrimSpace(a.Until) != "" || strings.TrimSpace(a.WaitingOn) != "" || a.Evidence != nil
	if err := supervisepure.ValidateReviewPostDecision(a.Verdict, decided, a.VisualEvidence != nil, a.CanWait, a.RecheckURL != nil, hasParkFields); err != nil {
		return taskReviewCall{}, err
	}
	// A parked task says what it waits for, on what kind of thing, and until when, or it is refused (parked.go).
	// A covered_by park (#31238) waits on another task's terminal state instead of a clock/external object, so it takes
	// the narrow construction below and bypasses the ordinary evidence/consent checks.
	var park todobook.Parked
	if a.Verdict == todobook.ReviewParked {
		if coverEnabled && a.CoveredByTodoID != "" {
			if strings.TrimSpace(a.Reason) == "" {
				return taskReviewCall{}, fmt.Errorf("covered_by_todo_id parked requires a one-sentence reason")
			}
			park = todobook.Parked{Reason: clip(oneLine(a.Reason), 200), WaitingOn: parkCoveredBy}
		} else {
			a.Evidence = prepareInternalDateEvidence(a.Reason, a.WaitingOn, a.Evidence)
			if r := parkMisrouteRefusal(a); r != "" {
				return taskReviewCall{}, errors.New(r)
			}
			p, err := readParkInput(a.Reason, a.Until, a.WaitingOn, a.Evidence, now, true, parkDeploymentAdmission{})
			if err != nil {
				return taskReviewCall{}, err
			}
			park = p
		}
	}
	deadline, err := askround.ParseDeadline(a.Deadline, now)
	if err := supervisepure.ValidateReviewDeadline(deadline, err, decided, a.Reversible, acceptance.NeverDefault(decision.WhyOwner), recommendedHasFollowUp, decided && grantsByPress(decision.Options, decision.Recommend), decision.WhyOwner); err != nil {
		return taskReviewCall{}, err
	}
	return taskReviewCall{args: a, decision: decision, decided: decided, withdraw: withdraw, park: park, deadline: deadline,
		recommendedHasFollowUp: recommendedHasFollowUp}, nil
}

func (s *Service) verifiedOwnerAutoReviewDecision(ctx context.Context, t todobook.Todo, id string, reviewStartedAt time.Time) string {
	if id == "" || reviewStartedAt.IsZero() || !taskapp.ValidOwnerAutoReviewOverrideDecision(ctx, s.todoDB(), id, t.ID, t.CreatedAt, t.ReopenedAt, reviewStartedAt) {
		return ""
	}
	return id
}

func (s *Service) toolTaskReview(ctx context.Context, self string, args json.RawMessage, report ...*todobook.ReviewVisibility) (string, error) {
	modelLed := s.autonomousOrchestration(ctx)
	reworkCap := s.maxReworkRounds(ctx)
	rc, err := readTaskReviewArgs(ctx, args, modelLed, time.Now(), s.settings(ctx).Features.On(featurechannel.FeatureCoveredByTask()))
	if err != nil {
		return "", err
	}
	if rc.decided {
		rc.decision.EvidenceDetail = decisionbrief.WithContext(s.lang(ctx), rc.decision.EvidenceDetail, rc.args.PriorDecision, rc.args.NewContext)
	}
	a, decision, decided, withdraw, park, deadline, recommendedHasFollowUp := rc.args, rc.decision, rc.decided, rc.withdraw, rc.park, rc.deadline, rc.recommendedHasFollowUp
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	a.TodoID = strings.TrimSpace(a.TodoID)
	parkRequested := a.Verdict == todobook.ReviewParked
	if pre, ok := s.book().Now(a.TodoID); a.Verdict == todobook.ReviewAccepted && ok && s.canReviewLedger(ctx, self, pre, pre.Supervision) {
		_, _ = checkStaleAccept(ctx, s, &pre, a.Verdict, true)
	}
	if a.Verdict == todobook.ReviewAccepted || a.Verdict == todobook.ReviewCancelled {
		s.tasks.reviews.acquire(a.TodoID)
		defer s.tasks.reviews.release(a.TodoID)
	}
	t, ok := s.book().Now(a.TodoID)
	if !ok {
		return "", fmt.Errorf("no task %q", a.TodoID)
	}
	verdict := a.Verdict
	if len(report) != 0 {
		defer func() { report[0].Record(t.ID, verdict, a.UserCheck) }()
	}
	// Covered-by registration (#31238): gate + target validation before any review write. The write-boundary guard
	// re-checks the target so a closing race cannot leave an edge to a terminal task.
	coverReg, err := s.resolveCoveredByRegistration(ctx, a.TodoID, a.CoveredByTodoID)
	if err != nil {
		return "", err
	}
	var prAdmissionWarn string
	// Only a brand-new wait gets the draft/closed admission fact check. Reparking an existing round is the
	// supervisor correcting a captured wait; the PR sweep fence owns terminal facts there and must not be refused.
	if parkRequested && park.Evidence != nil && t.Supervision.Parking() == nil {
		warn, admitErr := s.admitPRWait(ctx, park.Evidence, nil)
		if admitErr != nil {
			return "", admitErr
		}
		prAdmissionWarn = warn
	}
	turn := s.accept.BeginTurn(t.ID)
	defer turn.End()
	t, _ = s.book().Now(t.ID)
	terminationAt, terminating := ctx.Value(chatTerminationRoundKey{}).(time.Time)
	if terminating {
		ask, err := s.askRound(ctx, t.ID, terminationAt.Format(timeKeyLayout))
		if err != nil {
			return "", err
		}
		if ask == nil || !terminationRoundCurrent(t, terminationAt) {
			return "", acceptance.ErrRoundOver
		}
	}
	run, err := s.readTodoRun(ctx, t.ID)
	if err != nil {
		return "", err
	}
	// Exactly one conversation can review a task at a time: the task's current supervisor (main, direction lead, or
	// side conversation), a task leader's parent conversation, or the legacy background with durable evidence.
	isMain := s.isMain(ctx, self)
	background := s.backgroundSupervises(ctx, self, t)
	takeoverSup := ""
	if !s.canReviewLedger(ctx, self, t, t.Supervision) {
		var ok bool
		if a.Verdict != reviewFindings {
			return "", taskapp.NotHandedOutError(t.ID)
		}
		if takeoverSup, ok = s.findingsTakeoverSupervisor(ctx, self, t); !ok {
			return "", taskapp.NotHandedOutError(t.ID)
		}
	}
	if retry := reworkescalation.RetryKey(a.Verdict, a.DeliveryReviewKey); retry != "" {
		if t.Supervision == nil {
			return "", reworkescalation.StaleRetry(s.lang(ctx), retry, db.ErrTodoSupervisionChanged)
		}
		return s.sendReviewRework(context.WithValue(ctx, reworkReviewerKey{}, beginResumeReview(self)), turn, t, *t.Supervision, retry, false, "", nil)
	}
	if a.Verdict == taskapp.ReviewStageResult {
		return rolepipeline.SupervisorResult(ctx, s.rolePipelineManagerHost(), t.ID, self, a.StageResult, s.reviewsNow(ctx, self, t.ID), time.Now())
	}
	if len(a.Links) > 0 || strings.TrimSpace(a.Link) != "" {
		st, _ := s.store().(cardreport.Store)
		roots := cardreport.Roots(s.visualEvidenceRoot, s.decisionScratchRoot)
		base := strings.TrimSpace(s.webBase(ctx))
		if base == "" {
			if b, ok := s.hub.(*BusHub); ok {
				base = strings.TrimSpace(b.opts.Hub)
			}
		}
		if err := cardreport.Materialize(ctx, st, base, roots, t.ID, &a.Links, &a.Link); err != nil {
			return "", err
		}
	}
	rechecking := a.Verdict == todobook.ReviewAccepted && a.Outcome != acceptance.OutcomeCannot && todobook.PendingDeliveryRecheck(t.Supervision) != nil
	if rechecking {
		if err := s.confirmAcceptanceRecheck(ctx, t, a.DeliveryReviewKey); err != nil {
			return "", err
		}
		a.UserCheck = true // the supervisor rechecks delivery; the owner still owns Pass.
	}
	a.UserCheck = a.UserCheck || a.Verdict == todobook.ReviewAccepted && a.Outcome != acceptance.OutcomeCannot && autonomy.BoolSetting(s.settings(ctx).Permissions.SavedPolicy(), "tasks.require_owner_acceptance", s.settings(ctx).RequireOwnerAcceptance) // #38708
	if a.OwnerCancelDecisionID != "" {
		if a.Verdict != todobook.ReviewCancelled || a.Note == "" {
			return "", errors.New("owner_cancel_decision_id requires cancelled and a note explaining the owner's choice")
		}
	}
	var doneWhen []string
	if t.Supervision != nil {
		doneWhen = t.Supervision.DoneWhen
	}
	selectorsResolved, err := taskapp.ResolveReviewChecks(doneWhen, a.Checks)
	if err != nil {
		return "", err
	}
	criteriaCurrent := func(cur todobook.Todo) bool {
		return !selectorsResolved || cur.Supervision != nil && slices.Equal(doneWhen, cur.Supervision.DoneWhen)
	}
	criteriaChanged := errors.New("done_when changed during verification; read the current task and review again")
	if a.Verdict == reviewFindings {
		stale := false
		result, err := s.reviewInvestigationFindings(ctx, t, a.Findings, a.Checks, self, func(cur todobook.Todo) bool {
			stale = !criteriaCurrent(cur)
			if stale {
				return false
			}
			return s.canReviewLedger(ctx, self, cur, cur.Supervision) ||
				takeoverSup != "" && s.isMain(ctx, self) && cur.Supervision != nil && cur.Supervision.Supervisor == takeoverSup
		})
		if stale {
			return "", criteriaChanged
		}
		return result, err
	}
	if a.Findings != nil {
		return "", errors.New("record findings_review with verdict findings before changing task state")
	}
	if withdraw {
		if err := withdrawNeedsUserError(t, self, isMain); err != nil {
			return "", err
		}
	}
	if a.Verdict == todobook.ReviewRework && t.DoneAt != nil && !t.FollowUpStartFailed() || (a.Verdict == todobook.ReviewNeedsUser || parkRequested) && t.ClosedForGood() {
		return "", fmt.Errorf("task %s is done already (%s): hand out a new task for what is left", t.ID, cmp.Or(t.DoneReason, "closed"))
	}
	deferredScopeAdvisory := ""
	if a.Verdict == todobook.ReviewAccepted {
		deferredScopeAdvisory = prompts.RenderProposalAcceptance(string(s.botLang(ctx)))
	}
	if a.DeferredScope != "" && a.FollowUpTodoID == "" && !taskapp.FollowUpAllowsNoTodo(a.FollowUpMode) {
		if ask, ok := s.accept.Ask(t.ID); !a.UserCheck && ok && t.Supervision.StateOf(t) == todobook.ReviewNeedsUser && ask.Open(taskFacts(t)) {
			// Closing this to-do would retire its decide card. Keep the original decision answerable.
			return fmt.Sprintf("Task %s remains open with its existing owner decision. No acceptance was recorded.", t.ID), nil
		}
		if !modelLed {
			return "", taskapp.DeferredScopeError("")
		}
		deferredScopeAdvisory += " Note: deferred_scope was recorded without a linked follow_up_todo_id."
	}
	if t.DoneAt != nil && t.DoneBy == db.DoneByReview && a.Verdict == todobook.ReviewAccepted && !a.UserCheck {
		plan, _, _ := s.taskTerminalPlan(ctx, t)
		if plan.CloseTabOnAccept || plan.TerminalCleanup != "" {
			s.sendsAccepted(ctx, t.ID, time.Now())
			return fmt.Sprintf("Task %s is already accepted and closed.", t.ID) + terminalCleanupWords(terminalCleanupStatus(plan)) + s.reworkReceipts(ctx, t, true), nil
		}
	}
	structuredDrop := hasFindingDropOption(decision.Options)
	if structuredDrop {
		if err := validateFindingDropOptions(t, decision.Options, time.Time{}); err != nil {
			return "", err
		}
		if len(decision.OptionFollowUps) > 0 || slices.ContainsFunc(decision.Options, func(o todobook.DecisionOption) bool { return o.GrantsExecute || o.AttestsDelivery }) {
			return "", errors.New("drops_findings requires a separate card without execution, attestation or follow-up actions")
		}
	}
	if decided && slices.ContainsFunc(decision.Options, func(o todobook.DecisionOption) bool { return terminalResumeLabel(o.Label, t.Agents) }) {
		return "", errors.New("Resume on a terminal page is an action only the owner can perform. Put that instruction in the reason and give options the supervisor can carry out, such as starting a replacement or waiting for the owner. A decision button cannot resume an Agent")
	}
	if err := restated(t, a.Verdict, decision); err != nil {
		return "", err
	}
	if a.Verdict == todobook.ReviewRework {
		if err := deliveryverify.AuthMissingReworkError(todoDeliveryVerification(t), func() bool { return s.githubAuthReady(ctx) }, a.Note, a.Checks); err != nil {
			return "", err
		}
	}
	if a.Verdict == todobook.ReviewRework && !decided {
		if blocked, safetyCap, count := t.Supervision.ReworkBlockedWithLimit(a.ReworkKind, modelLed, reworkCap); blocked {
			return "", taskapp.ReworkCapError(t.ID, safetyCap, count, todobook.EffectiveMaxReworkRounds(reworkCap), todobook.MaxReworkRounds)
		}
	}
	returned := t.Supervision != nil && slices.ContainsFunc(t.Supervision.Criteria, func(c db.TodoCriterion) bool { return c.ReturnPending })
	if returned && a.Verdict == todobook.ReviewAccepted && !a.UserCheck {
		return "", fmt.Errorf("owner-returned criteria require owner verification; use user_check")
	}
	var returnedCriteria []db.TodoCriterion
	if returned {
		returnedCriteria = make([]db.TodoCriterion, len(t.Supervision.Criteria))
		for i, prior := range t.Supervision.Criteria {
			returnedCriteria[i] = todobook.CriterionView(t, prior)
		}
	}
	checks, err := taskapp.PrepareReviewChecks(a.Checks, returnedCriteria, func(artifacts []assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error) {
		return cleanCriterionArtifactsForSession(t, toolCallerMachine(ctx), "", artifacts, s.settings(ctx).PRValidation)
	})
	if err != nil {
		return "", err
	}
	note := clip(a.Note, 2000)
	if verdict == todobook.ReviewRework {
		if err := s.preflightRolePipelineRework(ctx, t, note, checks, time.Now().UTC()); err != nil {
			return "", err
		}
	}
	checkSource := decisionbrief.ScheduledCheckOf(ctx)
	// A covered-by park is a wait on another task's terminal state, not the supervisor's own date postponement:
	// #31238 keeps it out of the internal-delay consent card entirely.
	coverPark := parkRequested && coverReg.targetID != ""
	if parkRequested && !coverPark {
		park.OwnerDate, err = gate.Park(ctx, s.todoDB(), t.ID, park.WaitingOn, park.Evidence.Target, time.Now(), park.Until)
		if err != nil {
			return "", err
		}
		if park.OwnerDate {
			park.Evidence.NextActor = todobook.NextActorExternal
		}
	}
	autonomousDelay := parkRequested && !coverPark && !park.OwnerDate && internalParkDelay(park) && s.autonomousParkDelay(ctx, self, t, &park)
	parkDelayConsent := parkRequested && !coverPark && !park.OwnerDate && internalParkDelay(park) && !autonomousDelay
	if parkDelayConsent {
		// An internal date delay is not admitted silently. Turn this same call into a needs_user consent decision;
		// the original park is kept on the review and appended only after the owner explicitly agrees.
		loc := s.location(ctx)
		plan, _ := s.loadPlan(ctx, t.PlanID)
		decision = parkDelayDecisionForLang(s.botLang(ctx), park, committedDue(t, plan, loc), loc)
		decided = true
		verdict = todobook.ReviewNeedsUser
		checkSource = parkDelayCheck
	}
	if a.UserCheck && verdict != todobook.ReviewAccepted {
		return "", fmt.Errorf("user_check applies to accepted only")
	}
	if a.UserCheck && a.Outcome == acceptance.OutcomeCannot {
		return "", errors.New("outcome cannot is terminal and cannot request user_check; report what could not be delivered without asking for Pass")
	}
	closesTask := verdict == todobook.ReviewCancelled || verdict == todobook.ReviewAccepted && !a.UserCheck
	var exempt todobook.TaskCloseExempt
	if closesTask {
		exempt = todobook.NewTaskCloseExempt(SessionRef{},
			!background || verdict == todobook.ReviewAccepted,
			background && verdict == todobook.ReviewAccepted)
		if activityErr := s.taskCloseActivityErrorExcept(ctx, t, time.Now(), exempt); activityErr != nil {
			if verdict == todobook.ReviewCancelled && !background {
				exempt = exempt.WithUntouched(s.untouchedDispatch(ctx, t))
			}
			if exempt.Untouched().SessionID == "" || s.taskCloseSnapshotErrorExcept(t, time.Now(), exempt) != nil {
				return "", s.taskCloseToolError(ctx, activityErr, taskCloseReviewGuidance(verdict))
			}
		}
	}
	var stillStopped func() bool
	reviewFallback := codereview.BudgetLimits(s.reviewConfig(ctx)).MaxDuration
	ownerDecisionID := ""
	var autoTargetReviewID assistantwire.AutoReviewID
	autoTargetReviewRound, autoTargetTaskRound := 0, 0
	var autoTargetReviewStartedAt time.Time
	if t.Supervision != nil {
		autoTargetTaskRound = t.Supervision.Round
		if ar := t.Supervision.AutoReview; ar != nil {
			autoTargetReviewID, autoTargetReviewRound, autoTargetReviewStartedAt = assistantwire.AutoReviewID(ar.ID), ar.Round, ar.StartedAt
		}
	}
	acceptDisposition := func(ownerDecision string) codereview.AcceptDisposition {
		d := codereview.NewAcceptDisposition(a.Outcome, a.FollowUpTodoID, a.DeferredScope, a.CoveredByTodoID, ownerDecision, codereview.WaiverReason(a.AutoReviewWaiver), a.UserCheck).
			WithReviewTarget(autoTargetReviewID, autoTargetReviewRound, autoTargetTaskRound)
		if a.FollowUpTodoID != "" {
			followUp, _ := s.book().Now(a.FollowUpTodoID)
			var criteria []string
			if followUp.Supervision != nil {
				criteria = followUp.Supervision.DoneWhen
			}
			d = d.WithFollowUp(followUp.Title, followUp.Notes, criteria...)
		}
		if coverReg.targetID != "" {
			target, _ := s.book().Now(coverReg.targetID)
			var criteria []string
			if target.Supervision != nil {
				criteria = target.Supervision.DoneWhen
			}
			d = d.WithCoveredBy(target.Title, target.Notes, criteria...)
		}
		return d
	}
	if verdict == todobook.ReviewAccepted && t.Supervision != nil && t.Supervision.AutoReview != nil {
		ownerDecisionID = s.verifiedOwnerAutoReviewDecision(ctx, t, a.OwnerDeliveryDecisionID, autoTargetReviewStartedAt)
		if err := codereview.AcceptQualityRefusal(t.Supervision.AutoReview.ViewInput(t.ID, time.Now().UTC()), t.Supervision.AutoReview.Round, t.Supervision.Round, acceptDisposition(ownerDecisionID), reviewFallback); err != nil {
			return "", err
		}
	}
	if verdict == todobook.ReviewAccepted {
		if err := s.tasks.turns.CloseDeclineError(ctx, t.ID, t.DoneAt != nil); err != nil {
			return "", err
		}
	}
	restartUserCheck := t.Supervision.StateOf(t) == todobook.ReviewUserCheck && !closesTask && verdict != todobook.ReviewAccepted && decisionbrief.ScheduledCheckOf(ctx) == ""
	conclusion := conclusionInput{Outcome: cmp.Or(a.Outcome, acceptance.OutcomeDone), Reason: a.Reason, Link: a.Link, Links: a.Links, Note: note, Checks: checks}
	var ownerDelivery *todobook.OwnerResultDelivery
	var delivery *todobook.ReviewDelivery
	gapDisposition := s.acceptanceGapDisposition(doneWhen, a.DeferredScope, a.FollowUpTodoID)
	var acceptedGaps acceptedGapCheck
	if coverReg.targetID != "" {
		gapDisposition = coveredByGapDisposition(gapDisposition, coverReg.target)
	}
	if verdict == todobook.ReviewAccepted {
		if _, err = s.readonlyReportStage(ctx, t.ID); err != nil {
			return "", err
		}
	}
	if verdict == todobook.ReviewAccepted && a.Outcome != acceptance.OutcomeCannot && !a.UserCheck && (t.DoneAt == nil || t.FollowUpStartFailed()) {
		if ferr := s.investigationAggregateError(ctx, t, t.Supervision, a.Checks); ferr != nil {
			s.recordCloseoutRejection(ctx, t.ID, ferr.Error(), time.Now())
			return "", ferr
		}
		if acceptedGaps, err = s.acceptedGapError(ctx, t, a.Checks, note, a.Reason, gapDisposition); err != nil {
			return "", err
		}
	}
	if verdict == todobook.ReviewAccepted { // delivery_gate: owner wait & criteria first, then PR/issue/deploy gate (supervise_review_delivery.go)
		ctx = withFollowupWatchHints(ctx)
		var staleErr error
		stillStopped, staleErr = checkStaleAccept(ctx, s, &t, verdict, false)
		if staleErr != nil {
			return "", staleErr
		}
		if (t.DoneAt == nil || t.FollowUpStartFailed()) && t.Supervision != nil && t.Supervision.Waits != nil && !withdraw {
			w := *t.Supervision.Waits
			return "", taskapp.OwnerWaitError(t.ID, w.Reason)
		}
		if err := deliveryHoldAcceptError(t, a.Outcome, a.UserCheck, withdraw, false, note, a.Reason); err != nil {
			return "", err
		}
		if a.Outcome != acceptance.OutcomeCannot && t.Supervision != nil {
			var err error
			if modelLed {
				err = taskapp.ModelLedReviewCriteriaError(t.Supervision.DoneWhen, note, a.Checks)
			} else if !a.UserCheck {
				err = completeGapReviewCriteriaError(t.Supervision.DoneWhen, a.Checks, note, a.Reason, gapDisposition)
			} else {
				err = taskapp.CompleteReviewCriteriaError(t.Supervision.DoneWhen, a.Checks)
			}
			if err != nil {
				return "", err
			}
		}
		if err := s.outboundCompletionError(ctx, t.ID); err != nil {
			return "", err
		}
		if (t.DoneAt == nil || t.FollowUpStartFailed()) && !a.UserCheck {
			if ownerDelivery, err = s.checkOwnerResultBeforeAccept(ctx, self, t, conclusion); err != nil {
				if a.Outcome == acceptance.OutcomeCannot && errors.Is(err, errOwnerResultNeedsReview) {
					return "", errors.New("the owner needs this task's result: explain what could not be delivered in the original conversation, or use needs_user if the owner must decide")
				}
				return "", err
			}
		}
		if a.Outcome != acceptance.OutcomeCannot {
			if delivery, err = s.qualifyDelivery(taskapp.WithDeliveryWaiverDecision(ctx, a.OwnerDeliveryDecisionID), t); err != nil {
				return "", err
			}
		}
	}
	if verdict == todobook.ReviewAccepted && a.Outcome != acceptance.OutcomeCannot && !withdraw && !a.UserCheck {
		if err := s.acceptOpenDecisionError(ctx, t); err != nil {
			return "", err
		}
	}
	if err := acceptedGaps.UnreadError(t.ID); err != nil { // the last refusal before the write: every other one is said first
		return "", err
	}
	var pendingGuard *db.TodoReviewGuard
	if a.UserCheck {
		guard := reviewDeliveryGuard(delivery, db.TodoReviewGuard{})
		pendingGuard = &guard
	}
	if a.UserCheck && t.DoneAt != nil {
		if err := s.reopenTodo(ctx, t.ID); err != nil {
			return "", err
		}
		run, err = s.readTodoRun(ctx, t.ID)
		if err != nil {
			return "", err
		}
	}
	// An explicit main acceptance records its verdict even for a legacy task without a ledger: accepted prerequisites
	// use that durable receipt to release their dependents. user_check likewise persists the owner's personal verification.
	// Dispatch-time topology is decided where the task is created, and nonterminal reviews still require an existing
	// supervised task. Cancellation needs no such receipt ledger.
	decisionPiece := verdict == todobook.ReviewNeedsUser && t.Supervision == nil &&
		(s.investigationDecisionPiece(ctx, self, t, decision.Reason) ||
			decision.Headline != "" && decision.Headline != decision.Reason && s.investigationDecisionPiece(ctx, self, t, decision.Headline) ||
			followUpDecisionPiece(s, ctx, self, t))
	ledger := t.Supervision != nil || isMain && verdict == todobook.ReviewAccepted || a.UserCheck || decisionPiece || ownerDelivery != nil
	if err := taskapp.DeferredScopeLedgerError(ledger, a.DeferredScope); err != nil {
		return "", err
	}
	if t.Supervision == nil && (verdict == todobook.ReviewRework || verdict == todobook.ReviewNeedsUser && !decisionPiece || parkRequested) {
		return "", fmt.Errorf("task %s is not supervised: send what is missing to its agent with agent_send, or ask the user in your answer", t.ID)
	}
	if parkRequested && s.agentSupervised(t) {
		// Its supervisor is a task leader's agent, whose supervision messages do not know parked_due (task_leader.go).
		return "", fmt.Errorf("task %s is supervised by a task leader agent: parking applies to tasks a conversation supervises", t.ID)
	}
	var target todobook.ParkTarget
	var parkChecked time.Time
	parkConnections := taskapp.ParkConnections{}
	var mrTimedRecheck bool
	if parkRequested && coverReg.targetID == "" {
		if e := park.Evidence; e != nil && e.PREvent != "" && todobook.GithubParkPRURL(e.URL) == "" {
			host, _ := s.codeHostFor(ctx, e.URL)
			if schedule.BareMergeRequestURL(e.URL) && (host == nil || e.PREvent == prEventTerminalOrReview) {
				e.PREvent, mrTimedRecheck = "", true
			} else if host == nil {
				return "", errors.New("evidence.pr_event: no registered observer reads this external MR; use evidence.kind watch, or omit pr_event and give an explicit until recheck")
			}
		}
		ask := parkWatchAsk{Todo: t, Session: self}
		if err := s.approveParkWatchOrRecheck(ctx, ask, &park, a.RecheckURL, park.Evidence.Target, a.Until); err != nil {
			return "", err
		}
		if park.Evidence != nil && park.Evidence.WakeOn != nil {
			var sentAt time.Time
			if park.Evidence.Contact != nil {
				sentAt = park.Evidence.Contact.SentAt
			}
			if err := s.schedule().PrepareParkWakeOn(ctx, park.Evidence.WakeOn, sentAt, time.Now()); err != nil {
				return "", err
			}
		}
		if err := s.verifyParkInteraction(ctx, t, self, park.Evidence); err != nil {
			return "", err
		}
		target, err = s.resolveParkTarget(ctx, t, park.Evidence)
		if err != nil {
			return "", err
		}
		if park.OwnerDate || !internalParkDelay(park) {
			if err := verifyParkTarget(t, target); err != nil {
				return "", err
			}
			parkChecked = time.Now()
			if err := s.checkTaskReviewParkAdmission(ctx, t, park, parkConnections); err != nil {
				return "", err
			}
		}
	}
	// A covered-by park waits on another task, not on a clock or external object: it never enters the internal-delay
	// consent path and needs no evidence admission.
	if parkRequested && coverReg.targetID != "" {
		park.Evidence = nil
	}
	reworkOverPre, _, _ := t.Supervision.ReworkBlockedWithLimit(a.ReworkKind, modelLed, reworkCap)
	mayRaiseDecision := verdict == todobook.ReviewNeedsUser || verdict == todobook.ReviewRework && decided && reworkOverPre
	var intent decisionbrief.Intent
	if mayRaiseDecision && !parkDelayConsent {
		intent = decisionbrief.ReviewIntent(t.ID, decision.Headline, a.NewContext, decision.Options)
		release, err := s.reserveDecision(ctx, "review_"+randomHex(8), t.ID, &intent)
		if err != nil {
			return "", err
		}
		defer release()
	}
	var priorReply *acceptance.DecisionAgentReply
	findingDrop := acceptance.IsFindingDrop(decision.Reason, decision.Options)
	if mayRaiseDecision && !findingDrop && checkSource == "" {
		priorReply = s.priorDecisionReply(ctx, t, cmp.Or(
			strings.TrimSpace(a.QuestionQuote),
			strings.TrimSpace(a.Reason),
			strings.TrimSpace(a.Headline),
			decision.Reason,
			strings.TrimSuffix(decision.Headline, "…"),
		))
	}
	briefingDeadline, reversible := supervisepure.DecisionDefault(deadline, a.Reversible, parkDelayConsent || findingDrop,
		acceptance.NeverDefault(decision.WhyOwner) || recommendedHasFollowUp || grantsByPress(decision.Options, decision.Recommend), time.Now().Add(decisionDefaultAfter).UTC())
	decisionDeadline, ownerWaits := supervisepure.OwnerWaits(deadline, briefingDeadline, reversible && s.directionDecisionWaits(ctx, decision.WhyOwner))
	// In autonomous orchestration mode, routine reversible decisions without an irreversible, outward-visible,
	// or explicit only-owner-knows or acceptance reason hold for the briefing instead of sending a blocking push.
	autoHoldReversible := modelLed && mayRaiseDecision && !parkDelayConsent && reversible &&
		!acceptance.NeverDefault(decision.WhyOwner) && decision.WhyOwner != whyOnlyOwnerKnow && decision.WhyOwner != whyAcceptance
	held, notHeld := false, ""
	if (a.CanWait || autoHoldReversible) && mayRaiseDecision {
		held, notHeld = s.decisionWaits(ctx, decision.WhyOwner, briefingDeadline, reversible, time.Now()) // as with direction_decisions_wait off
		if !a.CanWait {
			if !held && !directionwake.CannotUndo(briefingDeadline, reversible, acceptance.NeverDefault(decision.WhyOwner)) {
				held = true
			}
			notHeld = ""
		}
	}
	var preparedVisual map[int]preparedVisualShot
	visualPreflightNotice := ""
	if mayRaiseDecision && priorReply == nil && decision.VisualEvidence != nil {
		var preflightErr error
		preparedVisual, visualPreflightNotice, preflightErr = s.preflightTaskVisualEvidence(ctx, t, decision)
		if preflightErr != nil {
			return "", preflightErr
		}
		if visualPreflightNotice != "" {
			s.logf("task %s: %s", t.ID, visualPreflightNotice)
		}
	}
	if priorReply != nil {
		cur, ok := s.book().Now(t.ID)
		if !ok || cur.DoneAt != nil || !cur.UpdatedAt.Equal(t.UpdatedAt) ||
			s.ActiveTodoOf(priorReply.MachineID, priorReply.SessionID) != t.ID {
			return "", fmt.Errorf("the task changed while checking the Agent conversation: review it again")
		}
	}
	over, overSafetyCap, overCount := false, false, 0
	refused, refusedSafetyCap, refusedCount := false, false, 0
	parks := 0
	var waitProgressErr error
	var waiting *todobook.OwnerWait // accepted while the work stopped on the owner's decision: refused, nothing written (#1277)
	judgedDone := false             // it was waiting for review: the judge had found it done
	wasNeedsUser := false           // transitioning out of (or updating) a pending needs_user decision (#13112)
	var supersededReason string
	var criteriaErr error
	unauthorized := false
	var v todobook.Supervision
	var ledgerChanged bool
	var reviewEvidence *assistantwire.DeliveryVerification
	var closing *taskReviewClose
	if closesTask {
		closing = &taskReviewClose{reason: taskapp.ReviewCloseReason(verdict, note), accepted: verdict == todobook.ReviewAccepted, exempt: exempt, ownerDelivery: ownerDelivery, expected: reviewDeliveryGuard(delivery, db.TodoReviewGuard{Run: run, CoveredBy: coverReg.targetID, CoveredByScope: &db.CoveredByScopeGuard{Fingerprint: coverReg.fingerprint, RequireActiveAgent: true}})}
	}
	if a.OwnerCancelDecisionID != "" {
		if err := s.recordFollowUpAbandonment(ctx, self, t, strings.TrimSpace(a.OwnerCancelDecisionID)); err != nil {
			return "", err
		}
	}
	var findingErr, parkTargetErr, autoReviewErr, resumedErr error
	var reviewedAt time.Time
	withdrawGone := false // withdraw_needs_user, but the task stopped waiting for the user meanwhile: nothing is written
	var cancelCheckedAgents []todobook.TodoAgent
	cancelWorkersGone := false
	var staleCheckedAgents []todobook.TodoAgent
	staleWorkersGone := false
	if ledger && verdict == todobook.ReviewCancelled {
		cancelCheckedAgents, cancelWorkersGone = s.checkStaleInvestigationCancelWorkers(ctx, t)
	} else if ledger && verdict == todobook.ReviewAccepted && (t.DoneAt == nil || t.FollowUpStartFailed()) {
		staleCheckedAgents, staleWorkersGone = s.probeConfirmedStaleWorkers(ctx, t)
	}
	if ownerDelivery != nil && ownerDelivery.Notice() != nil {
		// Persist the promotion before closing. A later supervision_finish cannot fold this wake.
		if err := s.promoteSupervision(self); err != nil {
			return "", err
		}
	}
	if verdict == todobook.ReviewAccepted && (t.DoneAt == nil || t.FollowUpStartFailed()) {
		deferredScopeAdvisory += s.reviewNextStepAdvisory(ctx, t, a.Note, a.Reason, a.DeferredScope, a.FollowUpTodoID)
	}
	var pipelineCommit *rolePipelineReviewCommit
	var pipelineWrite *db.TodoRolePipelineWrite
	pipelinePlannedVerdict := verdict
	pipelineSkipped := false
	if ledger && !a.UserCheck && (verdict == todobook.ReviewAccepted || verdict == todobook.ReviewCancelled || verdict == todobook.ReviewRework) {
		var planErr error
		pipelineCommit, planErr = s.planRolePipelineReview(ctx, t, verdict, note, checks, "", time.Now().UTC(), verdict == todobook.ReviewRework)
		if planErr != nil {
			if verdict == todobook.ReviewRework || pipelineCommit == nil {
				return "", planErr
			}
			s.logf("task %s: task_review pipeline plan: %v", t.ID, planErr)
			pipelineCommit = nil
		}
		if pipelineCommit != nil && pipelineCommit.Write != nil {
			pipelineWrite = pipelineCommit.Write
			if closing != nil {
				closing.expected.Pipeline = pipelineWrite
			}
		}
	}
	if ledger {
		var ownerResultChanged bool
		var followUpErr, coverTargetErr error
		hasGuard := restartUserCheck || structuredDrop || selectorsResolved || a.FollowUpTodoID != "" || coverReg.targetID != "" || verdict == todobook.ReviewParked || verdict == todobook.ReviewAccepted || verdict == todobook.ReviewCancelled
		if (delivery != nil || verdict == todobook.ReviewRework) && t.Supervision != nil {
			reviewEvidence = reviewDeliveryEvidence(ctx, s, t, verdict == todobook.ReviewRework)
		}
		reviewEvidence = delivery.WithUncheckedPRs(reviewEvidence, time.Now().UTC())
		if closing == nil {
			s.tasks.completionMu.Lock()
		}
		sg := db.TodoSupervisionGuard{Run: run, Delivery: pendingGuard}
		if closing == nil {
			sg.Pipeline, sg.ClearStartFailureAt = pipelineWrite, taskapp.StartFailureAt(t.FailedStart(), t.DoneAt)
			if coverReg.targetID != "" { // atomic covered_by edge + scope/agent guard
				sg.CoveredByTarget, sg.CoveredByScope = coverReg.targetID, &db.CoveredByScopeGuard{Fingerprint: coverReg.fingerprint, RequireActiveAgent: true}
			}
		}
		preparedImages := make([]db.DecisionImageInput, 0, len(preparedVisual))
		for i, p := range preparedVisual {
			preparedImages = append(preparedImages, db.DecisionImageInput{Position: i, Mime: p.mime, Name: p.name, Data: p.data})
		}
		reviewInput := todobook.NewReviewInput(todobook.WithReviewInputID(t.ID), todobook.WithReviewInputAt(time.Now().UTC()), todobook.WithReviewInputSG(sg), todobook.WithReviewInputClose(reviewCloseToBook(closing)), todobook.WithReviewInputStore(s.supervisionDB()), todobook.WithReviewInputPersisted(s.supervisionDB() != nil && s.todoDB() != nil), todobook.WithReviewInputHasStore(s.store() != nil), todobook.WithReviewInputNeedsWrite(hasGuard || sg.DirectionID != nil || sg.ClearStartFailureAt != nil), todobook.WithReviewInputHasGuard(hasGuard), todobook.WithReviewInputTool(true), todobook.WithReviewInputHost(s), todobook.WithReviewInputFacts(todobook.NewReviewFacts(todobook.WithReviewFactsBefore(t), todobook.WithReviewFactsSelf(self), todobook.WithReviewFactsLink(a.Link), todobook.WithReviewFactsLinks(append([]todobook.VisualLink(nil), a.Links...)), todobook.WithReviewFactsVerdict(verdict), todobook.WithReviewFactsNote(note), todobook.WithReviewFactsReason(a.Reason), todobook.WithReviewFactsChecks(checks), todobook.WithReviewFactsUserCheck(a.UserCheck), todobook.WithReviewFactsOutcome(a.Outcome), todobook.WithReviewFactsWithdraw(withdraw), todobook.WithReviewFactsFindingDrop(findingDrop), todobook.WithReviewFactsDecided(decided), todobook.WithReviewFactsDecision(todobook.NewReviewDecisionFacts(todobook.WithReviewDecisionFactsKey(intent.Key()), todobook.WithReviewDecisionFactsDepth(decision.Depth), todobook.WithReviewDecisionFactsWhyOwner(decision.WhyOwner), todobook.WithReviewDecisionFactsHeadline(decision.Headline), todobook.WithReviewDecisionFactsReason(decision.Reason), todobook.WithReviewDecisionFactsEvidenceDetail(decision.EvidenceDetail), todobook.WithReviewDecisionFactsRecommend(decision.Recommend), todobook.WithReviewDecisionFactsCostOfWaiting(decision.CostOfWaiting), todobook.WithReviewDecisionFactsCanWait(held), todobook.WithReviewDecisionFactsOptions(decision.Options), todobook.WithReviewDecisionFactsVisualEvidence(decision.VisualEvidence))), todobook.WithReviewFactsReworkKind(a.ReworkKind), todobook.WithReviewFactsQualityDefect(a.QualityDefect), todobook.WithReviewFactsDeferredScope(a.DeferredScope), todobook.WithReviewFactsReversible(a.Reversible), todobook.WithReviewFactsAutoReviewWaiver(a.AutoReviewWaiver), todobook.WithReviewFactsDelivery(delivery), todobook.WithReviewFactsPipelinePlannedVerdict(pipelinePlannedVerdict), todobook.WithReviewFactsPark(park), todobook.WithReviewFactsParkTarget(target), todobook.WithReviewFactsParkConnections(parkConnections), todobook.WithReviewFactsParkChecked(parkChecked), todobook.WithReviewFactsParkDelayConsent(parkDelayConsent), todobook.WithReviewFactsHasPriorReply(priorReply != nil), todobook.WithReviewFactsDeadline(deadline), todobook.WithReviewFactsPreparedImages(preparedImages), todobook.WithReviewFactsModelLed(modelLed), todobook.WithReviewFactsIsMain(isMain), todobook.WithReviewFactsReworkCap(reworkCap), todobook.WithReviewFactsReviewFallback(reviewFallback), todobook.WithReviewFactsAutoReviewID(autoTargetReviewID), todobook.WithReviewFactsAutoReviewRound(autoTargetReviewRound), todobook.WithReviewFactsAutoTaskRound(autoTargetTaskRound), todobook.WithReviewFactsAutoStartedAt(autoTargetReviewStartedAt), todobook.WithReviewFactsOwnerDecisionID(ownerDecisionID), todobook.WithReviewFactsOwnerClaimID(a.OwnerDeliveryDecisionID), todobook.WithReviewFactsGiven(a.Checks, note), todobook.WithReviewFactsFollowUpID(a.FollowUpTodoID), todobook.WithReviewFactsFollowUpMode(a.FollowUpMode), todobook.WithReviewFactsCoverTargetID(coverReg.targetID), todobook.WithReviewFactsCoverFingerprint(coverReg.fingerprint), todobook.WithReviewFactsGapDisposition(gapDisposition), todobook.WithReviewFactsSelectorsResolved(selectorsResolved), todobook.WithReviewFactsDoneWhen(doneWhen), todobook.WithReviewFactsRestartUserCheck(restartUserCheck), todobook.WithReviewFactsStructuredDrop(structuredDrop), todobook.WithReviewFactsTerminating(terminating), todobook.WithReviewFactsTerminationAt(terminationAt), todobook.WithReviewFactsReviewer(self), todobook.WithReviewFactsCancelChecked(cancelCheckedAgents), todobook.WithReviewFactsCancelGone(cancelWorkersGone), todobook.WithReviewFactsStaleChecked(staleCheckedAgents), todobook.WithReviewFactsStaleGone(staleWorkersGone), todobook.WithReviewFactsReviewEvidence(reviewEvidence), todobook.WithReviewFactsDeliveryReviewKey(a.DeliveryReviewKey), todobook.WithReviewFactsRechecking(rechecking), todobook.WithReviewFactsAcceptedGaps(acceptedGaps), todobook.WithReviewFactsPipelineRerouted(pipelineCommit != nil && pipelineCommit.Plan.Sync.Rerouted), todobook.WithReviewFactsPipelineReadOnlyBlock(pipelineCommit != nil && pipelineCommit.Plan.Sync.ReadOnlyBlocked), todobook.WithReviewFactsPipelineWrite(pipelineWrite), todobook.WithReviewFactsStopCheck(reviewStopCheck(stillStopped)))))

		var reviewOutcome todobook.ReviewOutcome
		reviewOutcome, err = s.commitTaskReview(ctx, reviewInput)
		v = reviewOutcome.Ledger()
		ledgerChanged = reviewOutcome.Changed()
		if closing == nil {
			s.tasks.completionMu.Unlock()
		}
		followUpErr = reviewOutcome.FollowUpErr()
		coverTargetErr = reviewOutcome.CoverTargetErr()
		ownerResultChanged = reviewOutcome.OwnerResultChanged()
		findingErr = reviewOutcome.FindingErr()
		criteriaErr = reviewOutcome.CriteriaErr()
		parkTargetErr = reviewOutcome.ParkTargetErr()
		autoReviewErr = reviewOutcome.AutoReviewErr()
		resumedErr = reviewOutcome.ResumedErr()
		unauthorized = reviewOutcome.Unauthorized()
		withdrawGone = reviewOutcome.WithdrawGone()
		judgedDone = reviewOutcome.JudgedDone()
		wasNeedsUser = reviewOutcome.WasNeedsUser()
		supersededReason = reviewOutcome.SupersededReason()
		refused, refusedSafetyCap, refusedCount = reviewOutcome.Refused(), reviewOutcome.RefusedSafetyCap(), reviewOutcome.RefusedCount()
		over, overSafetyCap, overCount = reviewOutcome.Over(), reviewOutcome.OverSafetyCap(), reviewOutcome.OverCount()
		parks = reviewOutcome.Parks()
		waiting = reviewOutcome.Waiting()
		waitProgressErr = reviewOutcome.WaitProgressErr()
		reviewedAt = reviewOutcome.ReviewedAt()
		verdict = reviewOutcome.Verdict()
		ownerDecisionID = reviewOutcome.OwnerDecisionID()
		pipelineSkipped = reviewOutcome.PipelineSkipped()
		if reviewOutcome.PipelineWrite() != nil {
			pipelineWrite = reviewOutcome.PipelineWrite()
		}
		if closing != nil {
			closing.expected = reviewOutcome.Expected()
			closing.closed = reviewOutcome.Closed()
			closing.row = reviewOutcome.Row()
		}
		if followUpErr != nil {
			return "", followUpErr
		}
		if coverTargetErr != nil {
			return "", coverTargetErr
		}
		if ownerResultChanged {
			return "", errOwnerResultNeedsReview
		}
	} else if closing != nil {
		closing.row, err = s.commitReviewedTodo(ctx, t.ID, closing, nil, false)
		closing.closed = closing.row != nil
	}
	if rechecking && errors.Is(findingErr, db.ErrTodoDeliveryChanged) {
		err = findingErr
	}
	if err != nil {
		if errors.Is(err, db.ErrTodoRolePipelineConflict) {
			rolePipelineStoreHost{s}.DropCached(t.ID)
			return "", errors.New("the collaboration pipeline changed before the review could be applied; retry task_review; nothing was recorded")
		}
		if rechecking && (errors.Is(err, db.ErrTodoDeliveryChanged) || errors.Is(err, db.ErrTodoRepositoryRevision)) {
			if retryErr := s.requestAcceptanceRecheck(ctx, t.ID); retryErr != nil {
				s.logf("task %s: refresh acceptance recheck: %v", t.ID, retryErr)
			}
		}
		return "", s.taskCloseToolError(ctx, err, taskCloseReviewGuidance(verdict))
	}
	if findingErr != nil {
		return "", findingErr
	}
	if ledgerChanged && decisionbrief.ScheduledCheckOf(ctx) == "" {
		s.markRound(ctx, t.ID, time.Time{}) // reviewed: a new round starts where its links are now
	}
	pipelineSync := rolepipeline.TaskReviewSync{}
	if pipelineCommit != nil && !pipelineSkipped {
		pipelineSync = pipelineCommit.Plan.Sync
	}
	if ledgerChanged && pipelineCommit != nil && !pipelineSkipped {
		var pipelineErr error
		if pipelineWrite != nil && len(pipelineWrite.Pipeline) > 0 && s.supervisionDB() != nil && s.todoDB() != nil {
			saved := rolepipeline.Clone(pipelineCommit.Plan.Next)
			if saved != nil {
				saved.Revision = pipelineWrite.ExpectedRevision + 1
				saved.UpdatedAt = pipelineWrite.At
				rolePipelineStoreHost{s}.SetCached(t.ID, saved)
				s.todosChanged(ctx)
				pipelineErr = s.finishRolePipelineReviewCommit(context.WithoutCancel(ctx), t, pipelineCommit, saved)
			}
		} else if !a.UserCheck && (verdict == todobook.ReviewAccepted || verdict == todobook.ReviewCancelled || verdict == todobook.ReviewRework) {
			pipelineSync, pipelineErr = s.syncRolePipelineTaskReviewRequest(ctx, t, verdict, note, checks, "", reviewedAt)
		}
		if pipelineErr == nil && verdict == todobook.ReviewRework && pipelineCommit.Plan.Sync.Rerouted && !pipelineSync.Rerouted {
			pipelineErr = errors.New("the collaboration pipeline changed before the rework could be applied; retry task_review")
		}
		if pipelineErr != nil {
			if verdict == todobook.ReviewRework {
				return "", fmt.Errorf("recorded rework round %d, but the collaboration pipeline reroute failed: %v; the rework was not sent to the read-only reviewer. Retry task_review or finish the pipeline rework before continuing", v.Round, pipelineErr)
			}
			s.logf("task %s: task_review pipeline sync: %v", t.ID, pipelineErr)
		}
	}
	if parkTargetErr != nil {
		return "", parkTargetErr
	}
	if autoReviewErr != nil {
		return "", autoReviewErr
	}
	if resumedErr != nil {
		return "", s.resumedAcceptError(ctx, t)
	}
	if unauthorized {
		return "", taskapp.NotHandedOutError(t.ID)
	}
	if criteriaErr != nil {
		return "", criteriaErr
	}
	if refused {
		return "", taskapp.ReworkCapError(t.ID, refusedSafetyCap, refusedCount, todobook.EffectiveMaxReworkRounds(reworkCap), todobook.MaxReworkRounds)
	}
	if waitProgressErr != nil {
		return "", waitProgressErr
	}
	if parks > 0 {
		return "", taskapp.ReparkError(t.ID, parks)
	}
	if closing == nil && (coverReg.targetID != "" || t.FailedStart()) {
		if cur, ok := s.book().Now(t.ID); ok {
			t = cur
		}
	}
	if waiting != nil {
		return "", taskapp.OwnerWaitError(t.ID, waiting.Reason)
	}
	if withdrawGone {
		return "", fmt.Errorf("task %s no longer waits for the user (needs_user): nothing to withdraw; review it as usual", t.ID)
	}
	if restartUserCheck {
		open := false
		// The review also identifies the new decision ask. Reopen at that instant so the ask belongs to this round.
		if _, err := s.editTodo(ctx, t.ID, db.TodoEdit{Done: &open, RestartWorkAt: &reviewedAt}); err != nil {
			return "", err
		}
		t, _ = s.book().Now(t.ID)
	}
	if v.AutoReview != nil && v.AutoReview.State == todobook.AutoRunning && (verdict != todobook.ReviewAccepted || !v.AutoReview.StartedAt.IsZero()) {
		s.endAutoReview(ctx, t.ID, v.AutoReview.ID, reviewEnd{cancelled: codereview.WhyDecided})
	}
	if a.Verdict == todobook.ReviewRework { // after the judge's done, a wrong "done" in the work stats (agents_work_wrong_done.go)
		s.workEvent("", "", reviewReworkEvent, map[string]any{"todo": t.ID, "judged_done": judgedDone})
	}
	if verdict != todobook.ReviewAccepted { // by the reviewer's model and effort; an acceptance once it closed the task (below)
		s.taskReviewed(ctx, self, t.ID, verdict, a.ReworkKind, v)
	}
	if verdict == todobook.ReviewRework || verdict == todobook.ReviewNeedsUser || a.UserCheck || a.Outcome == acceptance.OutcomeCannot {
		s.setTaskStageKind(ctx, t.ID, "unverified", "", "", false)
	}
	releaseExecuteWakeTodo(s, t.ID)
	b := &s.supervise
	b.mu.Lock()
	b.init()
	var keys []string
	for _, k := range []string{supervisequeue.SigAcceptanceRecheck, supervisequeue.SigReview, supervisequeue.SigReviewNudge, supervisequeue.SigIdle, supervisequeue.SigUnjudged, supervisequeue.SigOutageRecovery, supervisequeue.SigNeedsYou, supervisequeue.SigStalled, supervisequeue.SigNoProgress, supervisequeue.SigAllStopped, supervisequeue.SigTimedOut, supervisequeue.SigOrphaned, supervisequeue.SigRecovered, supervisequeue.SigOverdue, supervisequeue.SigEstimateDue, supervisequeue.SigRecheck, supervisequeue.SigUndecidable, supervisequeue.SigDeliveryHold, supervisequeue.SigOwnerCannot, supervisequeue.SigParkedDue, supervisequeue.SigCardlessWait, supervisequeue.SigFailed, supervisequeue.SigStuck, supervisequeue.SigStuckEscalated} {
		keys = append(keys, t.ID+"|"+k)
	}
	if verdict == todobook.ReviewAccepted || verdict == todobook.ReviewCancelled {
		// Closed: a decision that ended a parking has nothing left to move. A review that leaves the task open, parking
		// it again included, does not say its supervisor heard of the decision: that waits for its message (decidedPark).
		keys = append(keys, t.ID+"|"+supervisequeue.SigParkDecided)
	}
	extPrefix := t.ID + "|" + supervisequeue.SigNeedsUserExternalInfo + "@"
	for k := range b.pending {
		if strings.HasPrefix(k, extPrefix) {
			delete(b.pending, k)
		}
	}
	forgetPendingLocked(s, keys...)
	s.forgetSupervisePendingPrefix(extPrefix)
	b.mu.Unlock()
	if verdict == todobook.ReviewAccepted || verdict == todobook.ReviewCancelled {
		s.tasks.turns.RecordDirective(ctx, t.ID, supervisequeue.TurnAgent{}, reviewedAt) // a verdict is on the whole task
		_ = s.retractSupervisedTurnSignals(ctx, t.ID, supervisequeue.DirectiveRetraction(supervisequeue.TurnAgent{}, reviewedAt))
	} else if verdict == todobook.ReviewRework {
		// Retract pre-review queued/pending signals at review time without stamping a future
		// directive cutoff until the supervisor dispatches an actual instruction via agent_send.
		_ = s.retractSupervisedTurnSignals(ctx, t.ID, supervisequeue.DirectiveRetraction(supervisequeue.TurnAgent{}, reviewedAt))
	}
	dismissFor := self
	if verdict == todobook.ReviewAccepted || verdict == todobook.ReviewCancelled {
		dismissFor = ""
	}
	s.dismissAgentSendReplyWaitsForTodo(dismissFor, t.ID, time.Now(), t.Agents...)
	s.resetBackgroundBreakerForTodo(t.ID)
	// How it ended against what was asked (task_brief_result.go): each criterion of the brief, as scope changes left them.
	var result *briefs.BriefResult
	if verdict == todobook.ReviewAccepted || verdict == todobook.ReviewCancelled {
		result = s.recordBriefResult(ctx, t, checks, a.AlsoDone, "", verdict)
	}
	body := reviewFeedBody{Title: t.Title, Verdict: verdict, Round: v.Round, Note: note, Checks: checks, Result: result, SupersededReason: supersededReason}
	if verdict == todobook.ReviewRework {
		body.ReworkKind = a.ReworkKind
	}
	if verdict == todobook.ReviewParked { // what it waits for is what the line says; an older app shows it as the note
		body.Note, body.Until, body.WaitingOn = cmp.Or(note, park.Reason), park.Until, park.WaitingOn
	}
	if background { // it took no turn of t.Origin: the apps may draw this entry there as the only word of it
		body.By = reviewByBackground
	}
	_, _ = s.appendFeedAt(ctx, cmp.Or(t.Origin, v.Supervisor), feedReview, t.ID, body, time.Now())
	if wasNeedsUser && !(verdict == todobook.ReviewNeedsUser && priorReply != nil) {
		// Supersede and clear any previous pending needs_user card across clients before posting any replacement card (#13112).
		s.supersedeDecision(ctx, t.ID, supersededReason)
	} else if verdict != todobook.ReviewNeedsUser && verdict != todobook.ReviewAccepted {
		s.supersedeDecision(ctx, t.ID, supersededReason) // the review moved on: a decision still waiting on the owner is over (conclusion.go)
	}
	switch verdict {
	case todobook.ReviewAccepted, todobook.ReviewCancelled:
		if verdict == todobook.ReviewAccepted && a.UserCheck {
			s.reports().Drop(t.ID)
			s.supersedeDecision(ctx, t.ID, "")
			s.sendsAccepted(ctx, t.ID, time.Now())
			s.clearDriftCheck(t.ID)
			s.tasks.turns.ClearPlaceholder(ctx, t.ID, false)
			if cur, ok := s.book().Now(t.ID); ok {
				ag := todobook.LastAgent(cur)
				s.askAcceptanceRound(ctx, cur, ag.MachineID, ag.SessionID, taskapp.ReviewReply(note, checks), true)
			}
			// Delivered advisory (#29998): ordinary after dependents may learn the work is delivered and awaiting
			// owner verification now; this never resolves blockers or auto-starts anything.
			s.evaluateTodoDeliveredDependents(ctx, t.ID)
			if a.FollowUpMode == taskapp.FollowUpModeDecide && a.FollowUpTodoID != "" {
				deferredScopeAdvisory += fmt.Sprintf(" Separate repair decision remains open on %s; owner Pass verifies this report only.", a.FollowUpTodoID)
			}
			return fmt.Sprintf("Task %s is accepted by you and remains open awaiting the owner's verification (user_check). "+
				"Its Agent stays available. The owner's \"Pass\" completes it; change feedback returns it to ongoing work. "+
				"They can find it in the main conversation's Pending acceptance filter (also labeled To verify). Do not direct them to Needs you, the Inbox or Overview for this acceptance. Don't ask them again. Terminal cleanup: skipped.", t.ID) + result.Words() + deferredScopeAdvisory + deliveryverify.UncheckedNotice(s.lang(ctx), reviewEvidence) + s.visualHandoffHint(ctx, t, nil, true), nil
		}
		reason, closed := closing.reason, closing.closed
		carded := false
		acceptedHere := false
		if t.DoneAt == nil || t.StartError != "" {
			if t.DoneAt == nil {
				acceptedHere = closed && verdict == todobook.ReviewAccepted
				if closed && verdict == todobook.ReviewAccepted { // accepted and closed (availability_supervision.go)
					s.taskReviewed(ctx, self, t.ID, verdict, a.ReworkKind, v)
				}
				// A failed start was closed already: its review clears the error without inventing completion effects.
				switch {
				case closed && withdraw:
					// The supervisor took its needs_user back: no conclusion card, no push, no closed report (the owner
					// was never asked by anyone but the supervisor, and nothing of this is theirs to read).
					s.reports().Drop(t.ID)
				case closed && ownerDeliveryMessageID(ownerDelivery) != "":
					s.reports().Drop(t.ID) // the checked reply or the committed notice carries this task's result
					if verdict == todobook.ReviewAccepted && !withdraw {
						cur := t
						if latest, ok := s.book().Now(t.ID); ok {
							cur = latest
						}
						s.deliverOwnerResultToOrigin(ctx, cur, ownerDelivery, conclusion, reviewedAt)
					}
				case closed && ledger && verdict == todobook.ReviewAccepted:
					keepOff := s.pushOwnerAccepted(ctx, self, t, note, a.Reason)
					if ch, _ := s.taskOriginChannel(t); ch != channel.Feishu {
						conclusion.KeepOffChat = keepOff
					}
					// Keep one conclusion rather than a second line in the task report.
					s.reports().Drop(t.ID)
					if cur, ok := s.book().Now(t.ID); ok {
						conclusion.Verified = supervisorVerified(cur)
						carded = s.askConclusion(ctx, cur, conclusion)
					}
				case closed:
					s.taskClosedReport(t, reason) // the bot's task report says it is closed, as for the judge's (reports.go)
				}
			}
		}
		if verdict == todobook.ReviewAccepted {
			s.sendsAccepted(ctx, t.ID, time.Now()) // what was sent its agent before is answered: closed already, too (#7539)
		}
		s.clearDriftCheck(t.ID)
		s.tasks.turns.ClearPlaceholder(ctx, t.ID, true)
		backlogHint := s.supervisorBacklogHint(ctx, self, t.ID)
		if verdict == todobook.ReviewCancelled {
			s.oneShot.RevokeTodo(t.ID)
			settleCancelledTask(ctx, s, t, self, note)
			return fmt.Sprintf("Task %s is cancelled and closed; its Agent conversations stay usable. They will be stopped and "+
				"archived only when idle and the user has been inactive for 10 minutes (their terminals stay). "+
				"Tell the user only if they need to know.", t.ID) + backlogHint, nil
		}
		completed := completionOf(t)
		if closing.row != nil {
			completed = committedCompletion(t.ID, *closing.row)
		}
		s.autoSeeAcceptedTodo(ctx, completed, conclusion.Outcome, a.UserCheck)
		authorized := isMain || background || t.Supervision != nil && t.Supervision.Supervisor == self ||
			t.Supervision == nil && t.Origin == self
		cleanup := s.finishTaskTerminal(ctx, t, acceptedHere && authorized && a.Outcome != acceptance.OutcomeCannot && !a.UserCheck)
		if a.FollowUpMode == taskapp.FollowUpModeDecide && a.FollowUpTodoID != "" {
			deferredScopeAdvisory += fmt.Sprintf(" Separate repair decision remains open on %s.", a.FollowUpTodoID)
		}
		against := terminalCleanupWords(cleanup) + result.Words() + deferredScopeAdvisory + deliveryverify.UncheckedNotice(s.lang(ctx), reviewEvidence)
		if gaps := result.Unsettled(); len(gaps) > 0 {
			against += " You accepted it with criteria of its brief not shown met: if one no longer applies, say so with task_scope before accepting next time."
		}
		against += backlogHint + s.reworkReceipts(ctx, t, true)
		verifiedBySup := false
		if withdraw {
			s.todoPushOver(t.ID) // the next push about the to-do may ring again; nothing new goes out now
		} else if ledger && verdict == todobook.ReviewAccepted {
			// Checked by the supervisor: its "Please verify" is passed, not left for the owner to press (#3240).
			if ok, err := s.verifyBySupervisor(ctx, t.ID); err != nil {
				s.logf("task %s: supervisor verify: %v", t.ID, err)
			} else {
				verifiedBySup = ok && ownerDelivery == nil
			}
		}
		return supervisepure.AcceptedReviewReply(t.ID, against+acceptedGaps.SkippedNote(), withdraw, verifiedBySup, acceptedHere && ownerDelivery != nil, carded), nil
	case todobook.ReviewNeedsUser:
		if priorReply != nil {
			choice, err := s.keepPriorDecisionReply(ctx, t, decision, priorReply, reviewedAt)
			if err != nil {
				return "", err
			}
			if choice != "" {
				return fmt.Sprintf("Recorded the owner's exact choice %q from the Agent conversation. No card was sent. Review the task's result.", choice), nil
			}
			return "The owner already replied in the Agent conversation. The reply was handed to you for review and no card was sent. Verify the result or clarify the question.", nil
		}
		conclusion.Outcome, conclusion.Headline, conclusion.Reason, conclusion.EvidenceDetail, conclusion.Recommend, conclusion.Decision = acceptance.OutcomeDecide, decision.Headline, decision.Reason, decision.EvidenceDetail, decision.Recommend, decision
		conclusion.VisualEvidence = decision.VisualEvidence.Clone()
		for i, p := range preparedVisual {
			if i < len(conclusion.VisualEvidence.Screenshots) {
				conclusion.VisualEvidence.Screenshots[i] = conclusion.VisualEvidence.Screenshots[i].WithPreflight(p.name, p.data)
			}
		}
		conclusion.AskedAt, conclusion.Reviewer = reviewedAt, self
		conclusion.Check = checkSource // recurring check, or the internal-delay consent answer path
		deadline = decisionDeadline
		conclusion.Deadline, conclusion.Reversible = deadline, reversible
		if over { // the note is the rework asked for, written to the agent: not the owner's question
			conclusion.Note = ""
		}
		// One that can wait is held for the next briefing: no card and no push now (#4930, decision_wait.go).
		escalates := !isMain && (background || s.supervisionRoleOf(ctx, v.Supervisor).IsLeader() || s.sideSupervisor(ctx, v.Supervisor)) // the main conversation hears of it too
		conclusion.ForBriefing = held
		if held && escalates {
			conclusion.RaisedBy = self // told when it is pushed, whoever the task's ledger names by then
		}
		carded := s.askConclusion(ctx, t, conclusion)
		// #28548: name dropped screenshots in the tool result; empty when nothing was rejected.
		visualNotice := s.taskReviewVisualRejectionNotice(ctx, t, decision.VisualEvidence) +
			s.visualHandoffHint(ctx, t, decision.VisualEvidence, false)
		if parkDelayConsent {
			return fmt.Sprintf("Task %s: the requested internal postponement until %s was NOT parked. The owner was asked whether to "+
				"postpone it, with options to agree or do it now. Only explicit agreement parks it; no answer and no deadline never "+
				"count as consent. Any other answer returns the task to you immediately. Do not park it again while this card is open.",
				t.ID, park.Until.In(s.location(ctx)).Format(toolTimeLayout)), nil
		}
		if heldNow, _ := s.briefingHolds()(t.ID); held && !heldNow { // the ask was not kept as held: nothing would push it later
			held, notHeld = false, directionwake.NotKept
		}
		// A held decision that blocks the direction's only active work tells main now, without a
		// phone push (#33596 A). The read fails closed: when state cannot be read, the sweep fallback
		// (decision_wait.go) still tells main after the hold matures.
		heldMainTold := false
		if held && escalates && s.supervisionRoleOf(ctx, v.Supervisor).IsLeader() {
			if wake, ok := s.directionWakeCheck(ctx, self, t.ID, time.Now()); ok && wake.OnlyHeldDecisionLeft() && s.accept.MainTold(ctx, t.ID, conclusion.AskedAt) {
				heldMainTold = true
				s.escalateToMain(ctx, self, t, v.Round, conclusion.AskedAt, cmp.Or(conclusion.Headline, conclusion.Reason, note), decision.Recommend, true, false)
			}
		}
		if !held && escalates && !carded {
			s.escalateToMain(ctx, self, t, v.Round, conclusion.AskedAt, cmp.Or(conclusion.Headline, conclusion.Reason, note), decision.Recommend, false, false)
		}
		// A recommendation is also pushed to their phone, whose OK takes it (todo_ask.go), with the bot on or off. The hub
		// taking the push does not say a device got it, nor that the app shows its OK: without a card the supervisor still
		// asks, and is told OK may come first.
		deadlineStr := ""
		if !deadline.IsZero() {
			deadlineStr = deadline.In(s.location(ctx)).Format(toolTimeLayout)
		}
		waitBacklogHint := ""
		if !background {
			waitBacklogHint = s.supervisorBacklogHintOnWait(ctx, self, t.ID, todobook.ReviewNeedsUser)
		}
		briefingOn, pushNotice := false, ""
		if held {
			briefingOn = !s.briefingDue(ctx, time.Now()).IsZero()
		} else {
			receipt, err := s.pushDecisionErr(ctx, t.ID)
			pushNotice = pushgrade.DecisionPushNotice(receipt, err)
			if err != nil || receipt != nil && s.attentionMode().HoldsDecisions(ctx) {
				s.accept.Unpushed(ctx, t.ID, conclusion.AskedAt)
			}
		}
		return supervisepure.NeedsUserReviewReply(t.ID, deadlineStr, supervisepure.NoDefaultReason(ownerWaits, permconfirm.NoDefaultReason(decision.Options, decision.Recommend, decision.WhyOwner)), directionwake.NoWaitReason(notHeld, decisionDeadline, !acceptance.NeverDefault(decision.WhyOwner) && grantsByPress(decision.Options, decision.Recommend)), waitBacklogHint, visualNotice,
			reversible, grantsByPress(decision.Options, decision.Recommend), ownerWaits, over, overSafetyCap, held, briefingOn, heldMainTold, pushNotice, carded, conclusion.Recommend != "", background,
			overCount, reworkCap, todobook.MaxTotalReworkRounds), nil
	case todobook.ReviewParked:
		if !ledgerChanged {
			return "", errors.New("task changed before parking was recorded; review it again")
		}
		s.dropPendingSignals(t.ID, truth.Unattended)
		p := v.Parking()
		if p != nil { // the answer carries the count the ledger came to
			park.Count, park.WaitReading = p.Parks, p.WaitReading
		}
		if p != nil && p.Evidence != nil && p.Evidence.Kind == "watch" {
			s.logf("task %s: watch parked at %s until %s", t.ID, p.At.Format(time.RFC3339Nano), p.Until.Format(time.RFC3339Nano))
			s.startParkWatchSweep(context.WithoutCancel(ctx), time.Now().UTC())
		} else if p != nil && p.Evidence != nil && p.Evidence.WakeOn != nil {
			s.schedule().WatchWakeOn(p.Evidence.WakeOn)
		}
		var ans string
		if coverPark {
			ans = watchstall.ParkAnswer(t.ID, coverReg.target.ID, coverReg.target.Title)
		} else {
			ans = parkedAnswerForPolicy(t.ID, park, s.location(ctx), modelLed) + parkconsent.AutonomousNote(autonomousDelay)
		}
		if prAdmissionWarn != "" {
			ans += " " + prAdmissionWarn
		}
		if mrTimedRecheck {
			ans += " The provider has no source for the requested MR event. A timed recheck is registered for the deadline above."
		}
		if park.WaitReading == nil && modelLed && park.Count > maxReparks {
			left := max(0, 1+reparkLimitForPolicy(true)-park.Count)
			if left > 0 {
				ans += fmt.Sprintf(" Note: this task has been parked %d times in a row (re-parked %d time(s)) without an agent turn; %d re-park(s) remain before the hard safety limit of %d consecutive re-parks.", park.Count, park.Count-1, left, maxReparksModelLed)
			} else {
				ans += fmt.Sprintf(" Note: this task has reached the hard safety limit of %d consecutive re-parks (%d parks in a row) without an agent turn.", maxReparksModelLed, park.Count)
			}
		}
		if !background {
			ans += s.supervisorBacklogHintOnWait(ctx, self, t.ID, todobook.ReviewParked)
		}
		ans += s.tasks.sendFailures.ParkWarning(self, time.Now(), s.location(ctx))
		if park.Evidence.IsScheduledRecheck() {
			return parkwatch.RecheckAnswer(t.ID, park.Until, assistantwire.WaitRecheckParked, ans), nil
		}
		return ans, nil
	}
	s.clearBacklogHintForTask(self, t.ID)
	if pipelineSync.Rerouted || pipelineSync.ReadOnlyBlocked {
		reason := "routed to the collaboration pipeline's writable producing stage"
		return reworkescalation.Reply(v.Round, reworkCap, todobook.MaxTotalReworkRounds, reason, a.ReworkKind, v.StalledReworkRoundsOf(), modelLed, dc.QualityReworkCount(t.ReopenedAt, len(v.Reviews), v.ReworkReviews())), nil
	}
	// The task's origin still owns delivery. Attribute an owner-only refusal to the supervisor who tried this rework.
	deliveryCtx := context.WithValue(ctx, reworkReviewerKey{}, beginResumeReview(self))
	return s.sendReviewRework(deliveryCtx, turn, t, v, "", false, note, checks)
}

// reworkEscalate reports the ladder action taken, whether it handled delivery or an owner handoff,
// and the labeled context for a fallback ordinary send. The orchestration lives in dispatchcontrol so
// the root package keeps only the thin review projection and delegation.
func (s *Service) reworkEscalate(ctx context.Context, t todobook.Todo, v todobook.Supervision, kind, text string) (string, bool, context.Context) {
	_, publishSamples := ctx.Value(reworkReviewerKey{}).(todobook.ResumeReview)
	return dc.ReworkEscalate(ctx, s.store(), s, t.ID, t.Project, t.ReopenedAt, len(v.Reviews), v.ReworkReviews(), kind, text, publishSamples, s.logf)
}

func (s *Service) ReworkRouting(ctx context.Context, id string) (*db.ModelRoutingRow, error) {
	st, ok := s.store().(models.ModelRoutingLatest)
	if !ok {
		return nil, nil
	}
	return st.LatestModelRouting(ctx, id)
}

func (s *Service) ReworkProfile(ctx context.Context) (*models.ModelProfile, error) {
	return s.models().ActiveTiers(ctx)
}

func (s *Service) ReworkHandoff(ctx context.Context, id, _, launcher, model, effort, tier, prompt, action string, nextIndex, count int) error {
	req := todoHandoffPostRequest{Launcher: launcher, Tier: tier, Model: model, Effort: effort, Prompt: prompt, qualityNext: dc.QualityNext(ctx, id, action, nextIndex, count)}
	var pick *models.TierPick
	var err error
	if nextIndex >= 0 && !s.collaborationRolesEnabled(ctx) {
		if pick, err = reworkescalation.LegacyPick(ctx, s.models(), tier, nextIndex, launcher, model, effort); err != nil {
			return err
		}
		req.Tier = "" // Use the guarded explicit handoff for the already-resolved legacy candidate.
	}
	// Arm the early-turn cache before launch; captured identity lets the bind reject a stale/superseded handoff.
	beginOut, _, beginErr := s.book().BeginEscalationWatch(ctx, id, s.supervisionDB(), s.todoDB() != nil)
	if beginErr != nil {
		s.logf("task %s: review rework dispatch: %v", id, beginErr)
	} else {
		s.ledgerCommitEffects(ctx, id, beginOut)
		s.notifyLedgerProgress(beginOut.Progress())
	}
	handoff, _, _, err := s.executeOwnerTodoHandoff(ctx, id, req)
	if err == nil && handoff != nil && handoff.DeliveryStatus == handoffDeliveryAccepted {
		if pick != nil {
			reworkescalation.RecordLegacyPick(ctx, s.models(), *pick, id, string(handoff.TargetMachine), string(handoff.TargetSession))
		}
		m, ssn := string(handoff.TargetMachine), string(handoff.TargetSession)
		bindOut, _, bindErr := s.book().BindEscalatedTarget(ctx, id, m, ssn, s.supervisionDB(), s.todoDB() != nil)
		if bindErr != nil {
			s.logf("task %s: review rework dispatch: %v", id, bindErr)
		} else {
			s.ledgerCommitEffects(ctx, id, bindOut)
			s.notifyLedgerProgress(bindOut.Progress())
		}
	}
	return err
}

func (s *Service) ReworkEmit(ctx context.Context, d map[string]any) {
	s.workEvent("", "", reworkescalation.ReworkEscalatedEvent, d)
}

func (s *Service) ReworkOwner(ctx context.Context, id, reason string) error {
	out, _, err := s.book().RecordOwnerRework(ctx, id, s.supervisionDB(), s.todoDB() != nil)
	if err == nil {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
		s.push(withCard(ctx, cardOwnerDirection), Notification{Title: "Task needs you", Body: reason}) // i18n-ignore: ladder owner exit
	}
	return err
}

func withdrawNeedsUserError(t todobook.Todo, self string, isMain bool) error {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	return taskapp.WithdrawNeedsUserError(t.ID, t.Supervision != nil, isMain, sup, self, t.DoneAt != nil, t.Supervision.StateOf(t), t.Supervision != nil && t.Supervision.Waits != nil)
}

// followUpDecisionPiece permits an authorized supervisor of an ordinary supervised parent to open needs_user on a linked child.
func followUpDecisionPiece(s *Service, ctx context.Context, self string, child todobook.Todo) bool {
	if child.DoneAt != nil || child.Supervision != nil {
		return false
	}
	for _, parentID := range taskapp.LinkedParentIDs(child.PartOf, child.After) {
		parent, ok := s.book().Now(parentID)
		if taskapp.FollowUpDecisionPieceAllowed(ok, parent.DoneAt != nil,
			parent.Supervision != nil && !parent.Supervision.Investigation.UnreportedEmpty(), parent.Supervision != nil,
			ok && s.canReviewLedger(ctx, self, parent, parent.Supervision), false, false, parentID != child.ID) {
			return true
		}
	}
	return false
}

func (s *Service) requireMatterReport(ctx context.Context, t todobook.Todo) error {
	stage, err := s.readonlyReportStage(ctx, t.ID)
	if err != nil {
		return err
	}
	declared := t.Supervision != nil && !t.Supervision.Investigation.UnreportedEmpty()
	if !declared && stage.Readonly && taskapp.AllWorkersConfirmedNoReportChannel(stage.NoReportChannelSessions, len(t.Agents), func(i int) (bool, bool, bool, string, string) {
		a := t.Agents[i]
		failed := a.StartError != ""
		return a.Active() && !failed, a.ReleasedAt != nil && a.DismissedAt == nil && !failed, a.Source == todobook.SourceReview, s.canonical(a.MachineID), a.SessionID
	}) {
		return nil
	}
	return gate.RequireSupervisorReport(stage.Readonly && t.Supervision != nil, false, declared)
}

// acceptMatterStep runs under both writers. The two last siblings cannot
// both observe each other as open. Review jobs only finish their own runs,
// parent and coverage sweeps enqueue a lookback, and merge has its own target.
func (s *Service) acceptMatterStep(ctx context.Context, cur todobook.Todo, disposition acceptanceGapDisposition, covered, leader bool) error {
	if cur.PartOf == "" {
		return nil
	}
	ancestors := map[string]bool{cur.ID: true}
	var root todobook.Todo
	_, ok := autonomy.MatterRoot(cur.PartOf, func(id string) (string, bool) {
		var found bool
		root, found = s.book().Now(id)
		ancestors[id] = true
		return root.PartOf, found && id != cur.ID
	})
	if !ok {
		return db.ErrTodoNotFound
	}
	if root.DoneAt != nil || root.Cancelled() || root.IsConcern() || isAskTodo(root.ID) || isOutsideDecisionTodo(root.ID) || todobook.EffectiveItemType(root, false) == db.ItemTypePersonal {
		return nil
	}
	open := func(t todobook.Todo) bool {
		return !ancestors[t.ID] && (t.DoneAt == nil && t.StartError == "" || t.FollowUpStartFailed()) && !t.Cancelled() && !t.IsConcern() && !isAskTodo(t.ID) && !isOutsideDecisionTodo(t.ID) && t.ItemType != db.ItemTypePersonal
	}
	// A named follow-up is a deliberate commitment. An unnamed sibling
	// needs evidence of work, a bounded wait or a real pending decision.
	active := func(t todobook.Todo) bool {
		if !open(t) {
			return false
		}
		if p := t.Supervision.Parking(); p != nil {
			if p.WaitingOn == parkCoveredBy {
				_, err := s.validateCoveredByTarget(t.ID, t.CoveredBy)
				return err == nil && t.CoveredBy != cur.ID
			}
			return p.Until.After(time.Now())
		}
		state := t.Supervision.StateOf(t)
		if state == todobook.ReviewNeedsUser || state == todobook.ReviewUserCheck {
			a, ok := s.accept.Ask(t.ID)
			return cardlessPendingAsk(t, a, ok) && a.RecheckAt.IsZero() && !ownerDecisionReturned(t.Supervision) && !a.Ended(taskFacts(t), "")
		}
		return todobook.TodoHasActiveAgent(t) || t.PlanID != "" || t.Supervision != nil && t.Supervision.Supervisor != "" && (state == "working" || state == todobook.ReviewPending || state == todobook.ReviewRework)
	}
	followUp, _ := s.book().Now(disposition.FollowUpID())
	carried := covered || disposition.FollowUpKnown() && open(followUp) || root.StartError == "" && todobook.TodoHasActiveAgent(root)
	for id := range ancestors {
		carried = carried || slices.ContainsFunc(s.realPartOfChildren(todobook.Todo{ID: id}), active)
	}
	host, _ := s.store().(gate.Host)
	return gate.Accept(ctx, host, root.ID, carried, leader, cur.ID)
}

// validateFollowUpDisposition checks follow-up linkage and explicit follow_up_mode readiness inside the write lock.
func validateFollowUpDisposition(s *Service, parent todobook.Todo, followUpID, mode string) (todobook.Todo, error) {
	followUp, ok := s.book().Now(followUpID)
	linked := ok && gate.Linked(parent.ID, parent.PartOf, followUp.PartOf, followUp.After)
	ask, hasAsk := s.accept.Ask(followUp.ID)
	validDecision := ok && hasAsk && ask.IsDecision() && !ask.Superseded && !ask.Stale(taskFacts(followUp))
	fState := followUp.Supervision.StateOf(followUp)
	hasOpenDecision := validDecision && followUp.DoneAt == nil && fState == todobook.ReviewNeedsUser && ask.Open(taskFacts(followUp)) && ask.RecheckAt.IsZero() && !ownerDecisionReturned(followUp.Supervision)
	hasAnsweredDecision := validDecision && !ask.AcceptedAt.IsZero() && !ask.ByAssistant && !ask.BySupervisor
	hasActiveAgent := ok && slices.ContainsFunc(followUp.Agents, func(a todobook.TodoAgent) bool { return a.Active() })
	hasActiveSup := ok && followUp.DoneAt == nil && followUp.Supervision != nil && followUp.Supervision.Supervisor != "" && taskapp.IsActiveSupervisionState(fState)
	hasSchedule := ok && taskapp.HasScheduleTime(followUp.RemindAt, followUp.DueAt, followUp.DueDate, followUp.SomedayUntil)
	hasPark := ok && followUp.Supervision != nil && fState == todobook.ReviewParked && followUp.Supervision.Parking() != nil
	return followUp, taskapp.ValidateFollowUpDisposition(mode, parent.ID, followUpID, ok, linked,
		ok && followUp.DoneAt != nil, ok && followUp.Cancelled(), ok && followUp.StartError != "",
		hasOpenDecision, hasAnsweredDecision, hasActiveAgent, ok && followUp.PlanID != "", hasActiveSup, hasSchedule, hasPark)
}

// feedReview is a review in the conversation's feed: ref the todo id, body reviewFeedBody.
const feedReview = "review"

// reviewByBackground is reviewFeedBody.By of a review the background supervisor wrote.
const reviewByBackground = "background"

type reviewFeedBody struct {
	Title      string                 `json:"title"`
	Verdict    string                 `json:"verdict"`
	Round      int                    `json:"round,omitempty"`
	ReworkKind string                 `json:"rework_kind,omitempty"`
	Note       string                 `json:"note,omitempty"`
	Checks     []todobook.ReviewCheck `json:"checks,omitempty"`
	// By: reviewByBackground when the background supervisor wrote it (supervise_background.go); "" for the review of
	// the conversation that handed the task out, a leader's, the main conversation's and a sampled acceptance.
	By string `json:"by,omitempty"`
	// A parked review's (parked.go): until when it waits and on what kind of thing; Note says for what.
	Until     time.Time `json:"until,omitzero"`
	WaitingOn string    `json:"waiting_on,omitempty"`
	// Result: an accepted or cancelled review against the task's brief (task_brief_result.go): each criterion met,
	// not_met, unchecked or dropped, then what was done beyond it.
	Result *briefs.BriefResult `json:"result,omitempty"`
	// SupersededReason records why this review superseded an earlier pending needs_user decision (#13112).
	SupersededReason string `json:"superseded_reason,omitempty"`
}

type taskReviewClose struct {
	reason        string
	accepted      bool
	exempt        todobook.TaskCloseExempt
	ownerDelivery *todobook.OwnerResultDelivery
	closed        bool
	row           *db.TodoRow
	after         func()
	expected      db.TodoReviewGuard
}

type reviewCommitter struct {
	s             *Service
	ctx           context.Context
	id            string
	close         *taskReviewClose
	ledger        *todobook.Supervision
	ownerPass     bool
	cancelChecked []todobook.TodoAgent
	cancelGone    bool
	staleChecked  []todobook.TodoAgent
	staleGone     bool
}

func (c reviewCommitter) CommitReviewClose(ctx context.Context) (*db.TodoRow, error) {
	if current, ok := c.s.book().Now(c.id); ok && (current.DoneAt == nil || current.FollowUpStartFailed()) {
		if err := c.s.reviewInvestigationCloseErrorLocked(ctx, current, c.ledger == nil && !c.close.accepted,
			c.cancelChecked, c.cancelGone, c.staleChecked, c.staleGone); err != nil {
			return nil, err
		}
	}
	row, after, err := c.s.reviewDoneTodoLocked(ctx, c.id, c.close, c.ledger, c.ownerPass)
	c.close.after = after
	return row, err
}

// reviewDoneTodo closes todo id after its review (done_by review or cancelled, with reason); false when it was done already. An
// accepted task's outcome is recorded, as when it closes by itself or the user closes it (todo_outcome.go, #2820); a
// cancelled one came to nothing and records none.
func (s *Service) reviewDoneTodo(ctx context.Context, id, reason string, accepted bool) (bool, error) {
	return s.reviewDoneTodoWithSupervision(ctx, id, reason, accepted, nil, false)
}

func (s *Service) reviewDoneTodoWithSupervision(ctx context.Context, id, reason string, accepted bool, ledger *todobook.Supervision, ownerPass bool) (bool, error) {
	row, err := s.commitReviewedTodo(ctx, id, &taskReviewClose{reason: reason, accepted: accepted}, ledger, ownerPass)
	return row != nil, err
}

func (s *Service) commitReviewedTodo(ctx context.Context, id string, close *taskReviewClose, ledger *todobook.Supervision, ownerPass bool) (*db.TodoRow, error) {
	if close.accepted {
		if err := s.outboundCompletionError(ctx, id); err != nil {
			return nil, err
		}
	}
	if !ownerPass {
		s.fleet.list.LoadSeen(ctx, activityHost{s})
		_ = s.loadTaskActivity(ctx)
	}
	allowStaleCancel := ledger == nil && !close.accepted
	var cancelChecked, staleChecked []todobook.TodoAgent
	var cancelGone, staleGone bool
	if pre, ok := s.book().Now(id); ok && (pre.DoneAt == nil || pre.FollowUpStartFailed()) {
		if allowStaleCancel {
			cancelChecked, cancelGone = s.checkStaleInvestigationCancelWorkers(ctx, pre)
		} else {
			staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, pre)
		}
	}
	commit := reviewCommitter{s: s, ctx: ctx, id: id, close: close, ledger: ledger, ownerPass: ownerPass,
		cancelChecked: cancelChecked, cancelGone: cancelGone, staleChecked: staleChecked, staleGone: staleGone}
	out, err := s.book().CommitReviewed(ctx, id, commit)
	if err != nil {
		return nil, err
	}
	if close.after != nil {
		close.after()
	}
	return out.Row(), nil
}

func (s *Service) reviewInvestigationCloseErrorLocked(ctx context.Context, t todobook.Todo, allowStaleCancellation bool, cancelChecked []todobook.TodoAgent, cancelGone bool, staleChecked []todobook.TodoAgent, staleGone bool) error {
	if allowStaleCancellation {
		if t.Supervision == nil || t.Supervision.Investigation.UnreportedEmpty() || currentInvestigationCancelAllowed(t) || staleInvestigationCancelAllowed(t, cancelChecked, cancelGone) {
			return s.receivedFindingsCancelError(ctx, t)
		}
	}
	return s.investigationCloseErrorWithProbe(ctx, t, staleChecked, staleGone)
}

// reviewDoneTodoLocked commits the closure while the book's writer is held and returns its post-commit effects.
func (s *Service) reviewDoneTodoLocked(ctx context.Context, id string, close *taskReviewClose, ledger *todobook.Supervision, ownerPass bool) (*db.TodoRow, func(), error) {
	s.logicalHistory().RefreshLogicalIndex()
	guard := func() error {
		if t, ok := s.book().Now(id); ok {
			if !ownerPass {
				if !ownerDeliveryCurrent(s, close.ownerDelivery, t) {
					return errOwnerResultNeedsReview
				}
				return s.taskCloseSnapshotErrorExcept(t, time.Now(), close.exempt)
			}
			if work := s.unconfirmedTaskClose(ctx, t); work != nil {
				return &taskCloseHoldError{todo: t.ID, work: work}
			}
		}
		return nil
	}
	if err := guard(); err != nil {
		return nil, nil, err
	}
	if t, ok := s.book().Now(id); ok && t.IsConcern() {
		return nil, nil, nil // only its report closes a concern (concerns.go)
	}
	now := time.Now().UTC()
	var row db.TodoRow
	var notice *db.FeedRow
	st := s.supervisionDB()
	persisted := st != nil && s.todoDB() != nil
	if d := close.ownerDelivery; d != nil && d.Notice() != nil {
		if !now.Truncate(time.Microsecond).After(d.After()) || !persisted && s.store() != nil {
			return nil, nil, errOwnerResultNeedsReview
		}
		d.Notice().At = now
		item := feedwindow.FeedRowOfItem(*d.Notice())
		notice = &item
	}
	s.accept.CancelRework(id)
	if persisted {
		var review *db.TodoSupervisionRow
		if ledger != nil {
			r := ledger.Row(id)
			review = &r
		}
		r, ok, err := st.ReviewTodo(ctx, id, close.reason, close.accepted, now, review, notice, close.expected, guard)
		if err == nil && review != nil {
			ledger.Reviews = records.ReviewTail(ledger.Reviews, review.Reviews)
		}
		if err != nil || !ok {
			return nil, nil, err
		}
		row = *r
	} else {
		t, ok := s.book().Now(id)
		if !ok {
			return nil, nil, db.ErrTodoNotFound
		}
		row = t.ReviewedRow(close.expected.CoveredBy)
		applyReviewCloseRow(&row, close.reason, close.accepted, now)
	}
	var before todobook.Todo
	var activityErr error
	_, doneKeys, ok := s.setReviewedTodoRow(id, row, ledger, func(t todobook.Todo) bool {
		if !persisted && !ownerPass {
			if !ownerDeliveryCurrent(s, close.ownerDelivery, t) {
				activityErr = errOwnerResultNeedsReview
				return false
			}
			if activityErr = s.taskCloseSnapshotErrorExcept(t, time.Now(), close.exempt); activityErr != nil {
				return false
			}
		}
		if t.DoneAt == nil || t.StartError != "" || s.supervisionDB() != nil {
			before = t // its agents as they worked on it, before done releases them
			return true
		}
		return false
	})
	if activityErr != nil {
		return nil, nil, activityErr
	}
	if !ok {
		return nil, nil, nil
	}
	if notice != nil && !persisted {
		s.tasks.memory.RecordReviewNotice(feedwindow.FeedItemOfRow(*notice))
	}
	return &row, func() {
		if notice != nil {
			s.broadcastFeedItem(ctx, notice.Conversation, feedwindow.FeedItemOfRow(*notice))
		}
		s.todoRowSet(ctx, doneKeys)
		if before.FailedStart() {
			s.republishTodoPlan(ctx, before)
		}
		s.afterReviewClose(ctx, before, row, close.accepted)
	}, nil
}

func (s *Service) afterReviewClose(ctx context.Context, before todobook.Todo, row db.TodoRow, accepted bool) {
	id, reason := row.ID, row.DoneReason
	s.clearDriftCheck(id)
	// Recording an outcome and telling the planning conversation belong to a newly closed open task, not a failed start.
	if before.DoneAt == nil || before.FollowUpStartFailed() {
		s.todoPushOver(id) // closed: nothing about it waits on the owner any more
		if accepted && row.DoneAt != nil {
			s.goRecordTaskOutcome(before, *row.DoneAt)
			s.learnAcceptedEstimate(ctx, id)
			s.goLearnTaskLessons(ctx, before, *row.DoneAt) // what it taught its project's next Agents (task_lessons.go)
			// Post-closure PR lifecycle: keep watching this to-do's own still-open delivery PRs without reopening it (#12371).
			if cur, ok := s.book().Now(id); ok {
				s.createPRFollowups(ctx, cur)
			}
		}
		s.onTodoWorkspaceReleased(ctx, before, accepted)
		if s.supervisedTaskRecoveryEnabled(ctx) {
			if recErr := s.ResetSupervisedTaskRecovery(ctx, id); recErr != nil {
				s.logf("task %s: reset restart recovery: %v", id, recErr)
			}
		}
		if t, ok := s.book().Now(id); ok {
			// A side conversation's task the main conversation supervised: the planning conversation hears it ended (#4669).
			go s.taskEndedNotice(context.WithoutCancel(ctx), t, accepted, reason)
		}
	}
	if row.DoneAt != nil && (before.DoneAt == nil || before.FailedStart()) {
		s.evaluateTodoAfterDependents(ctx, id)
		s.evaluateParentCloseoutForChild(ctx, id)
	}
}

// pickTaskAgent is the agent of a task that most needs what is sent to it: one waiting for the user, then working,
// then done unseen, then the latest. No agent picks no agent: every caller lists a task's agents and checks the list
// before sending, and one that cannot must get the zero Session — an index past the end here reaches a background
// goroutine with no recover, which takes the whole manager down with it (#27079). The ordering itself lives in the
// agentpick component so the root package only shrinks.
func pickTaskAgent(agents []proto.Session) proto.Session { return agentpick.Pick(agents) }

// A manual retry waits for the worker on a task-owned context outside the review turn.
func (s *Service) sendToTask(ctx context.Context, t todobook.Todo, text string) (string, error) {
	return s.sendTaskInput(ctx, t, text, true, nil, true, nil)
}

// sendToTaskAs is sendToTask; with wait, a closed agent's resume and send is waited for too (up to 5 minutes), so the
// caller learns whether the text reached it (inboxToAgent, #7346). It is a relay, not rework, and never resumes a stopped Agent.
func (s *Service) sendToTaskAs(ctx context.Context, t todobook.Todo, text string, wait bool) (string, error) {
	return s.sendTaskInput(ctx, t, text, wait, nil, false, nil)
}

func (s *Service) sendTaskInput(ctx context.Context, t todobook.Todo, text string, wait bool, event *turns.TaskInboxEvent, rework bool, beforeSend func(context.Context) error) (string, error) {
	var machine, session string
	if event != nil && event.Retried {
		machine, session = event.Machine, event.Session
	}
	c, resumeStopped, err := agentdelivery.TaskRecipient(s.taskAgents(ctx, t), event != nil && event.Retried, machine, session)
	if err != nil {
		return "", err
	}
	if resumeStopped {
		if !rework {
			return "", errTaskAgentsStopped
		}
		if _, ok := s.taskSpaceOf(ctx, t.ID); !ok {
			return "", errTaskAgentsStopped
		}
	}
	if err := codereview.NotifyReworkTargetBound(ctx, c.MachineID, c.SessionID); err != nil {
		return "", err // rework pending registration failed: never send unregistered
	}
	if resumeStopped {
		sent, err := s.resumeStoppedTaskAgent(ctx, t, c, text, "")
		if err == nil {
			codereview.NotifyReworkDelivered(ctx, c)
		}
		return sent, err
	}
	return s.sendTaskInputTo(ctx, t, c, text, wait, event, rework, beforeSend)
}

func (s *Service) sendTaskInputTo(ctx context.Context, t todobook.Todo, c proto.Session, text string, wait bool, event *turns.TaskInboxEvent, rework bool, beforeSend func(context.Context) error) (string, error) {
	if _, ok, err := s.deviceWithErr(ctx, c.MachineID); err != nil || !ok {
		return "", cmp.Or(err, errors.New("its machine is offline"))
	}
	send := func(ctx context.Context) error {
		// The user may complete or reopen the task during session lookup or before an offline send starts.
		cur, ok := s.book().Now(t.ID)
		if !ok {
			return db.ErrTodoNotFound
		}
		if cur.DoneAt != nil || cur.ReopenedAt != nil && (t.ReopenedAt == nil || !cur.ReopenedAt.Equal(*t.ReopenedAt)) {
			return db.ErrTodoCompleted
		}
		if beforeSend != nil {
			if err := beforeSend(ctx); err != nil {
				return err
			}
		}
		if event != nil {
			if !event.Retried {
				event.Machine, event.Session = c.MachineID, c.SessionID
			}
			duplicate, err := s.tasks.turns.RecordInboxEvent(ctx, *event)
			if err != nil {
				return err
			}
			if duplicate {
				return nil
			}
		}
		codereview.MarkReworkWrite(ctx)
		if err := s.call(ctx, c.MachineID, DeviceSessionSend, map[string]any{"session_id": c.SessionID, "text": text, "message_source": prompts.TaskInputSource(cmp.Or(t.Origin, todobook.SupervisorOf(t)), text)}, nil); err != nil { // Persona's words, not the owner typing there (#28883)
			return err
		}
		codereview.NotifyReworkDelivered(ctx, c)
		dc.RetrySent(ctx, s.store(), t.ID, c.MachineID, c.SessionID)
		_, err := s.appendFeedAt(ctx, cmp.Or(t.Origin, todobook.SupervisorOf(t)), feedRouted, t.ID, map[string]string{"text": text, "from": routedFromAssistant,
			"machine_id": c.MachineID, "session_id": c.SessionID}, time.Now()) // the run it told (#10465)
		if err != nil && (event != nil || rework) {
			// The node already accepted this event/rework; a feed failure cannot revoke delivery.
			s.logf("task %s: delivery feed: %v", t.ID, err)
			return nil
		}
		return err
	}
	return agentdelivery.SendTaskInput(ctx, c.Status == proto.StatusOffline, wait, rework, beforeSend != nil, send, func(err error) { s.logf("task %s: relay: %v", t.ID, err) })
}

// resumeStoppedTaskAgent resumes only an explicit rework of a recorded herdr leader task. The ordinary guarded
// resume path supplies context compaction, stop provenance, the task workspace, and the resume note on the card.
func (s *Service) resumeStoppedTaskAgent(ctx context.Context, t todobook.Todo, c proto.Session, text, clientMsgID string) (string, error) {
	am, ok, lookupErr := s.deviceWithErr(ctx, c.MachineID)
	if lookupErr != nil || !ok {
		return "", cmp.Or(lookupErr, errors.New("its machine is offline"))
	}
	reviewer, _ := ctx.Value(reworkReviewerKey{}).(todobook.ResumeReview)
	if err := s.resumeAllowed(ctx, cmp.Or(t.Origin, todobook.SupervisorOf(t)), am, c, "rework of this task", nil, reviewer); err != nil {
		return "", err
	}
	// Thread the deterministic idempotency key through session.start when the caller has one (the sentinel recovery
	// passes its stable sentinel-recovery:<todo>:<episode>:<attempt> id, matching resumeStoppedPlaceholderTarget).
	// A rework-triggered resume has no such key and keeps the historical params shape (#19627 ARK R9 P2).
	params := map[string]any{"text": text}
	if clientMsgID != "" {
		params["client_msg_id"] = clientMsgID
	}
	return s.resumeAndSend(ctx, cmp.Or(t.Origin, todobook.SupervisorOf(t)), am, c, params, "rework of this task", text, "", nil)
}

// restated checks a needs_user against what the owner answered the task's decision before (decision.go): after "You
// decide" the same question is not asked again, and one that cannot be undone or that others will see comes back only
// as a plain approval (two options: go ahead or not).
func restated(t todobook.Todo, verdict string, d reviewDecision) error {
	v := t.Supervision
	if verdict != todobook.ReviewNeedsUser || v == nil || len(v.Reviews) == 0 {
		return nil
	}
	prev := v.Reviews[len(v.Reviews)-1]
	prevHead := prev.Headline
	if prevHead == "" && prev.Reason != "" {
		prevHead, _ = splitDecisionText(prev.Reason, decisionHeadlineMaxRunes)
	}
	return taskapp.RestatedDecisionError(verdict, prev.Verdict, prev.OwnerResponse, prev.WhyOwner,
		prevHead, prev.Reason, d.Headline, d.Reason, decisionElse, acceptance.NeverDefault(prev.WhyOwner), len(d.Options))
}

// settleCancelledTask settles pending supervision cards scoped to a cancelled task and best-effort
// soft-interrupts exclusive still-active workers while preserving Agent conversations (#6819, #35312).
func settleCancelledTask(ctx context.Context, s *Service, t todobook.Todo, self, note string) {
	if cur, ok := s.book().Now(t.ID); ok {
		t = cur
	}
	active := activeTodoAgents(t)
	candidates := make([][2]string, 0, len(active))
	for _, a := range active {
		if a.MachineID != "" && a.SessionID != "" {
			candidates = append(candidates, [2]string{s.canonical(a.MachineID), a.SessionID})
		}
	}
	cfg := s.settings(ctx)
	protected := map[string]bool{self: true, t.Origin: true, cfg.Main: true, cfg.BackgroundSupervisor: true}
	if t.Supervision != nil {
		protected[t.Supervision.Supervisor] = true
	}
	for _, f := range cfg.Former {
		protected[f.SessionID] = true
	}
	for _, c := range candidates {
		if s.supervisorConversation(ctx, c[1]) {
			protected[c[1]] = true
		}
	}
	shared := s.book().SharedActiveSessions(t.ID, s.canonical)
	var pending []supervisepure.PendingCardView
	for _, v := range s.fleet.cards.Views() {
		ix := v.Ix()
		pending = append(pending, supervisepure.NewPendingCardView(ix.ID, s.canonical(ix.MachineID), ix.SessionID, ix.Kind, v.RouteTodo(), v.RouteWork(), v.Claimed(), ix.Private, v.Routed(), v.Told()))
	}
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	supervisepure.SettleCancelledTask(ictx, t.ID, note, candidates, protected, shared, pending,
		func(id string, res proto.Resolution) bool {
			err := s.resolveRemembered(id, res, false)
			var answered *answeredJustNow
			if err != nil && !errors.Is(err, cardanswer.ErrNotPending) && !errors.As(err, &answered) {
				s.logf("task %s: settle pending card %s on cancel: %v", t.ID, id, err)
			}
			return err == nil
		},
		s.sessions,
		func(c context.Context, m, sid string) error {
			return s.call(c, m, "session.interrupt", map[string]any{"session_id": sid}, nil)
		}, s.logf)
}

// pushOwnerAccepted reports an owner's own accepted work and says whether its conclusion must stay off chat.
func (s *Service) pushOwnerAccepted(ctx context.Context, self string, t todobook.Todo, note, reason string) bool {
	if b, ok := s.tbriefs.OfTodo(s, t.ID); !ok || !briefs.OwnerAsked(b) || strings.TrimSpace(t.ID) == "" {
		return false
	}
	first, _, _ := strings.Cut(note, "\n")
	body := cmp.Or(strings.TrimSpace(first), clip(oneLine(reason), 120), "验收通过") // i18n-ignore: as the review's reason above
	c, _ := ctx.Value(toolCallerKey{}).(toolCaller)                              // the machine; the hub's own call carries none
	space, spaceKnown := s.selfSpace(ctx, self)
	s.fleet.done.NoteAsked(self, time.Now()) // the acceptance replaces this conversation's completion notice
	return pushgrade.DeliverOwnerAccepted(withCard(ctx, cardOwnerAccepted), Notification{ID: "ntf_" + randomHex(8), Subtitle: "Persona", DeviceID: c.machine,
		SessionID: self, Title: t.Title, Body: body, Track: space, Level: assistantwire.LevelP1}, t.ID, cardOwnerAccepted, spaceKnown, s.pushResult, s.notifyLog().Record, s.channelsPushed, s.recordNotify)
}

func (s *Service) ScheduledReviewBy(ctx context.Context) string {
	return roundbind.ScheduledCheckReviewBy(decisionbrief.ScheduledCheckOf(ctx))
}

type reviewStopCheck func() bool

func (f reviewStopCheck) StillStopped() bool { return f != nil && f() }

// ReviewHost is the root-owned fact and publication surface used by book review operations.
var _ todobook.ReviewHost = (*Service)(nil)

func (s *Service) ValidateFindingDropOptions(t todobook.Todo, options []todobook.DecisionOption, asked time.Time) error {
	return validateFindingDropOptions(t, options, asked)
}

func (s *Service) CriteriaChangedError() error {
	return errors.New("done_when changed during verification; read the current task and review again")
}

func reviewCloseToBook(c *taskReviewClose) *todobook.ReviewClose {
	if c == nil {
		return nil
	}
	return todobook.NewReviewClosePtr(todobook.WithReviewCloseReason(c.reason), todobook.WithReviewCloseAccepted(c.accepted), todobook.WithReviewCloseExempt(todobook.NewTaskCloseExempt(c.exempt.Untouched(), c.exempt.Viewers(), c.exempt.ProtectInteractions())), todobook.WithReviewCloseOwnerDelivery(c.ownerDelivery), todobook.WithReviewCloseExpected(c.expected))

}

func (s *Service) OwnerDeliveryCurrent(t todobook.Todo, d *todobook.OwnerResultDelivery) bool {
	return ownerDeliveryCurrent(s, d, t)
}

func (s *Service) CompleteGapCriteriaError(doneWhen []string, checks []todobook.ReviewCheck, note, reason string, disposition acceptgap.Disposition) error {
	return completeGapReviewCriteriaError(doneWhen, checks, note, reason, disposition)
}

func (s *Service) AcceptanceGapDisposition(doneWhen []string) acceptgap.Disposition {
	return s.acceptanceGapDisposition(doneWhen, "", "")
}

func (s *Service) IsLeaderRef(ref string) bool { return s.isLeaderRef(ref) }

func (s *Service) CanReviewLedger(ctx context.Context, t todobook.Todo, self string, v *todobook.Supervision) bool {
	return s.canReviewLedger(ctx, self, t, v)
}

func (s *Service) VerifiedOwnerAutoReviewDecision(ctx context.Context, t todobook.Todo, id string, startedAt time.Time) string {
	return s.verifiedOwnerAutoReviewDecision(ctx, t, id, startedAt)
}

func (s *Service) RequireMatterReport(ctx context.Context, t todobook.Todo) error {
	return s.requireMatterReport(ctx, t)
}

func (s *Service) DeliveryHoldAcceptError(t todobook.Todo, outcome string, userCheck, withdraw, leader bool, note, reason string) error {
	return deliveryHoldAcceptError(t, outcome, userCheck, withdraw, leader, note, reason)
}

func (s *Service) AcceptMatterStep(ctx context.Context, t todobook.Todo, disposition acceptgap.Disposition, covered, leader bool) error {
	return s.acceptMatterStep(ctx, t, disposition, covered, leader)
}

func (s *Service) InvestigationCancelAllowed(cur todobook.Todo, checked []todobook.TodoAgent, gone, leader bool) bool {
	return !leader && currentInvestigationCancelAllowed(cur) || staleInvestigationCancelAllowed(cur, checked, gone)
}

func (s *Service) InvestigationTransitionError(ctx context.Context, t todobook.Todo, v *todobook.Supervision, park *todobook.ParkEvidence, checked []todobook.TodoAgent, gone bool) error {
	return s.investigationTransitionErrorWithProbe(ctx, t, v, park, checked, gone)
}

func (s *Service) ReceivedFindingsCloseError(t todobook.Todo, checks []todobook.ReviewCheck) error {
	return s.receivedFindingsCloseError(t, checks)
}

func (s *Service) ReceivedFindingsCancelError(ctx context.Context, t todobook.Todo) error {
	return s.receivedFindingsCancelError(ctx, t)
}

func (s *Service) ValidateFollowUpDisposition(ctx context.Context, parent todobook.Todo, id, mode string) (todobook.Todo, error) {
	return validateFollowUpDisposition(s, parent, id, mode)
}

func (s *Service) ValidateCoveredByTarget(sourceID, targetID string) (todobook.Todo, error) {
	return s.validateCoveredByTarget(sourceID, targetID)
}

func (s *Service) TaskWorkCurrent(id string, at time.Time) bool { return s.taskWorkCurrent(id, at) }
func (s *Service) TaskStartOnWay(id string) bool                { return s.tasks.starts.TaskStartOnWay(id) }

func (s *Service) WatchStallSettings(ctx context.Context) watchstall.Settings {
	return s.settings(ctx).WatchStall
}

func (s *Service) MachineFresh(machine string) bool { return s.machineFresh(machine) }
func (s *Service) ProofEpoch(machine string) (uint64, time.Time) {
	return s.tasks.turns.ProofEpoch(machine)
}

func (s *Service) SupervisorIsLeader(ctx context.Context, ref string) bool {
	return s.supervisionRoleOf(ctx, ref).IsLeader()
}

func (s *Service) FormerMainSupervisor(ctx context.Context, ref string) bool {
	return isFormerMain(s.settings(ctx), ref)
}

func (s *Service) AcceptWriteRefusal(ctx context.Context, t todobook.Todo, open bool, at *time.Time, stop todobook.ReviewStopCheck) error {
	var stillStopped func() bool
	if stop != nil {
		stillStopped = stop.StillStopped
	}
	return s.acceptWriteRefusal(t, open, at, stillStopped)
}

func (s *Service) ParkDecision(ctx context.Context, id, waitingOn, target string, now, until time.Time) (bool, error) {
	return gate.Park(ctx, s.todoDB(), id, waitingOn, target, now, until)
}

func (s *Service) VerifyParkTarget(t todobook.Todo, target todobook.ParkTarget) error {
	return verifyParkTarget(t, target)
}

func (s *Service) DeliveryRecheckKey(at time.Time, delivery *todobook.ReviewDelivery) string {
	return deliveryRecheckKey(at, delivery)
}

func (s *Service) ChainCancelHandoffGuard(guard db.TodoReviewGuard, t todobook.Todo) db.TodoReviewGuard {
	guard.CheckTx = s.chainCancelHandoffTxCheck(guard.CheckTx, t)
	return guard
}

func (s *Service) HasReceivedFindings(id string) bool {
	return len(s.investigationReceivedFindings(id)) > 0
}

func (s *Service) PrepareReviewNotice(close todobook.ReviewClose, now time.Time, persisted, hasStore bool) (*db.FeedRow, error) {
	d := close.OwnerDelivery()
	if d == nil || d.Notice() == nil {
		return nil, nil
	}
	if !now.Truncate(time.Microsecond).After(d.After()) || !persisted && hasStore {
		return nil, errOwnerResultNeedsReview
	}
	item := *d.Notice()
	item.At = now
	row := feedwindow.FeedRowOfItem(item)
	return &row, nil
}

func (s *Service) ValidateReviewClose(ctx context.Context, t todobook.Todo, close todobook.ReviewClose) error {
	d := close.OwnerDelivery()
	if !ownerDeliveryCurrent(s, d, t) {
		return errOwnerResultNeedsReview
	}
	exempt := todobook.NewTaskCloseExempt(close.Exempt().Untouched(), close.Exempt().Viewers(), close.Exempt().ProtectInteractions())
	return s.taskCloseSnapshotErrorExcept(t, time.Now(), exempt)
}

func (s *Service) PublishReviewEffects(ctx context.Context, effects todobook.ReviewEffects) {
	s.runTodoRowEffects(effects.RowEffects())
	if effects.Notice() != nil && !effects.Persisted() {
		s.tasks.memory.RecordReviewNotice(feedwindow.FeedItemOfRow(*effects.Notice()))
	}
	if effects.Notice() != nil {
		s.broadcastFeedItem(ctx, effects.Notice().Conversation, feedwindow.FeedItemOfRow(*effects.Notice()))
	}
	s.todoRowSet(ctx, effects.DoneKeys())
	if effects.Before().FailedStart() {
		s.republishTodoPlan(ctx, effects.Before())
	}
	s.afterReviewClose(ctx, effects.Before(), effects.Row(), effects.Accepted())
}

// applyReviewCloseRow applies the review terminal markers to a memory row.
func applyReviewCloseRow(row *db.TodoRow, reason string, accepted bool, at time.Time) {
	row.DoneAt, row.DoneBy, row.DoneReason, row.StartError, row.UpdatedAt = &at, db.DoneByReview, reason, "", at
	if !accepted {
		row.DoneBy = db.DoneByCancelled
	}
}
