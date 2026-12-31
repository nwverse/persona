package acceptance

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptfeedback"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AgentLink is the membership timeline of one Agent linked to a to-do, as acceptance rules read it.
type AgentLink struct {
	MachineID   string
	SessionID   string
	LinkedAt    time.Time
	ReleasedAt  *time.Time
	DismissedAt *time.Time
	StartError  string
}

// Task is what the rounds' rules read of a to-do, as the caller last read it. The zero Task is one that is not known.
type Task struct {
	known              bool
	doneAt, reopenedAt *time.Time
	doneBy, state      string
	refusedAt          time.Time
	ownerPark          bool
	returned           bool
	verifying          bool
	agents             []AgentLink
}

// NewTask is a known to-do, closed at doneAt by doneBy (nil: open) and last reopened at reopenedAt.
func NewTask(doneAt, reopenedAt *time.Time, doneBy string) Task {
	return Task{known: true, doneAt: doneAt, reopenedAt: reopenedAt, doneBy: doneBy}
}

// WithAgents returns t with its linked Agent membership timeline.
func (t Task) WithAgents(agents []AgentLink) Task {
	t.agents = agents
	return t
}

// WithAgentLinks returns t with its Agent membership timeline extracted from agents.
func WithAgentLinks[T any](t Task, agents []T, extract func(T) AgentLink) Task {
	if len(agents) == 0 {
		return t
	}
	links := make([]AgentLink, len(agents))
	for i, ag := range agents {
		links[i] = extract(ag)
	}
	t.agents = links
	return t
}

// Reviewed is t with what its supervision says: the review state; when its latest review did not accept the work (zero:
// it did, or there is none); whether an old owner-priority park is still on top of its reviews; whether its decision is
// back with its supervisor; and whether the owner is still to verify it, their recorded Pass included.
func (t Task) Reviewed(state string, refusedAt time.Time, ownerPark, returned, verifying bool) Task {
	t.state, t.refusedAt, t.ownerPark, t.returned, t.verifying = state, refusedAt, ownerPark, returned, verifying
	return t
}

// The verdicts of a conclusion. "" reads as done.
const (
	OutcomeDone   = "done"
	OutcomeCannot = "cannot"
	OutcomeDecide = "decide"
)

// earlierMost is how many cards of earlier rounds a task's ask remembers.
const earlierMost = 20

// PendingFeedback is a copy of the owner's feedback on a that is still being taken up.
func (a *Ask) PendingFeedback() *acceptfeedback.Round {
	if a == nil {
		return nil
	}
	return acceptfeedback.Pending(a.AskedAt, a.AcceptedAt, a.Feedback)
}

// Blocked: the recorded answer was refused by the Agent's computer before anything was typed (#25490).
func (a *Ask) Blocked() bool { return a.Answer != nil && a.Answer.Delivery == "blocked" }

func (a *Ask) blockedTarget() (machine, session string) {
	if a == nil {
		return "", ""
	}
	if a.Answer != nil && a.Answer.ProbeMachine != "" && a.Answer.ProbeSession != "" {
		return a.Answer.ProbeMachine, a.Answer.ProbeSession
	}
	if a.Answer != nil && a.Answer.SourceMachine != "" && a.Answer.SourceSession != "" {
		return a.Answer.SourceMachine, a.Answer.SourceSession
	}
	if a.MachineID != "" && a.SessionID != "" {
		return a.MachineID, a.SessionID
	}
	return "", ""
}

func (a *Ask) matchesTargetLink(linkedAt time.Time) bool {
	if a == nil || a.Answer == nil || a.Answer.ProbeLinkedAt.IsZero() && a.Answer.TemporaryLinkedAt.IsZero() {
		return true
	}
	return a.Answer.MatchesLink(linkedAt)
}

func (a *Ask) blockedTargetActive(t Task, mid, sid string, answerAt time.Time) bool {
	if mid != "" && sid != "" {
		for _, ag := range t.agents {
			if ag.ReleasedAt == nil && ag.DismissedAt == nil && ag.MachineID == mid && ag.SessionID == sid && a.matchesTargetLink(ag.LinkedAt) {
				return true
			}
		}
		return false
	}
	for _, ag := range t.agents {
		if ag.ReleasedAt == nil && ag.DismissedAt == nil && !ag.LinkedAt.After(answerAt) {
			return true
		}
	}
	return false
}

// BlockedSupersededByContinuation reports that a's blocked target session is no longer active on t
// and a newer active continuation session (linked after the decision was answered, without a start error)
// has taken over the task (#51106).
func (a *Ask) BlockedSupersededByContinuation(t Task) bool {
	if !a.Blocked() || !t.known || len(t.agents) == 0 {
		return false
	}
	answerAt := cmp.Or(a.AcceptedAt, a.AskedAt)
	if answerAt.IsZero() {
		return false
	}
	mid, sid := a.blockedTarget()
	if a.blockedTargetActive(t, mid, sid, answerAt) {
		return false
	}
	for _, ag := range t.agents {
		if ag.ReleasedAt != nil || ag.DismissedAt != nil || ag.StartError != "" {
			continue
		}
		if ag.LinkedAt.After(answerAt) && !(mid != "" && ag.MachineID == mid && ag.SessionID == sid && a.matchesTargetLink(ag.LinkedAt)) {
			return true
		}
	}
	return false
}

// BlockedTargetReleased reports that a's blocked target session is no longer active on t and cannot safely be retried:
// either it was dismissed or released at/after the answer, or an explicit target session is no longer present as a
// pre-answer released link (#51106).
func (a *Ask) BlockedTargetReleased(t Task) bool {
	if !a.Blocked() || !t.known {
		return false
	}
	answerAt := cmp.Or(a.AcceptedAt, a.AskedAt)
	mid, sid := a.blockedTarget()
	if a.blockedTargetActive(t, mid, sid, answerAt) {
		return false
	}
	if mid != "" && sid != "" {
		for _, ag := range t.agents {
			if ag.MachineID == mid && ag.SessionID == sid && ag.DismissedAt == nil && ag.ReleasedAt != nil && !answerAt.IsZero() && ag.ReleasedAt.Before(answerAt) {
				return false
			}
		}
		return true
	}
	for _, ag := range t.agents {
		if ag.DismissedAt != nil || ag.ReleasedAt != nil && (answerAt.IsZero() || !ag.ReleasedAt.Before(answerAt)) {
			return true
		}
	}
	return false
}

// BlockedGuard reports whether an in-flight decision send may still proceed against t.
func (a *Ask) BlockedGuard(t Task) bool {
	return t.doneAt == nil && !a.Stale(t) && (!a.Blocked() || a.BlockedWaits(t) && !a.BlockedTargetReleased(t))
}

// BlockedReplayErr classifies a blocked decision round for replay/retry callers: staleErr once the round no
// longer waits, releasedErr when its target session was released after the answer, or nil when retryable.
func (a *Ask) BlockedReplayErr(t Task, exists bool, staleErr, releasedErr error) error {
	if !a.Blocked() {
		return nil
	}
	if !exists || !a.BlockedWaits(t) {
		return staleErr
	}
	if a.BlockedTargetReleased(t) {
		return releasedErr
	}
	return nil
}

// BlockedSubmitErr maps a blocked submit's early-stop or guard refusal back to its stale/released error.
func (a *Ask) BlockedSubmitErr(t Task, exists bool, err error, early bool, completedErr, staleErr, releasedErr error) error {
	if !a.Blocked() {
		return nil
	}
	if early && err == nil || errors.Is(err, completedErr) {
		return a.BlockedReplayErr(t, exists, staleErr, releasedErr)
	}
	return nil
}

// BlockedWaits reports that a's recorded answer is still blocked for owner retry and has not been superseded by task
// completion, reopen, personal verification (user_check), terminal acceptance/cancellation, a later review round, or a
// continuation session taking over after the blocked target session was released (#48833, #51106).
func (a *Ask) BlockedWaits(t Task) bool {
	return a.Blocked() && t.doneAt == nil && !a.Stale(t) &&
		t.state != "user_check" && t.state != "accepted" && t.state != "cancelled" &&
		!t.refusedAt.After(a.AskedAt) &&
		!a.BlockedSupersededByContinuation(t)
}

// Held: a decision that waits for a briefing to bring it to the owner.
func (a *Ask) Held() bool {
	return a != nil && a.IsDecision() && a.ForBriefing && !a.AskedAt.IsZero() && a.AcceptedAt.IsZero() && a.AgentReply == nil
}

// WaitFacts is what the wait rules (directionwake.WaitOver, WithOwner) read of a.
func (a *Ask) WaitFacts() directionwake.DecisionFacts {
	return directionwake.NewDecisionFacts(a.AskedAt, a.Deadline, a.DueAt, a.AcceptedAt, a.MainToldAt, a.AgentReply != nil, a.ForBriefing)
}

// answerable is Open less what is with somebody else: over, or back with its supervisor.
func (a *Ask) answerable(t Task) bool {
	return a.Open(t) && !a.Ended(t, "") && a.RecheckAt.IsZero() && !t.returned
}

// Waits says that a, not passed, is still listed as waiting; one back with its supervisor only with returned.
func (a *Ask) Waits(t Task, policy string, returned bool) bool {
	return !a.Ended(t, policy) && !a.Stale(t) && (returned || a.RecheckAt.IsZero() && !t.returned)
}

// PassPending: the owner's Pass of this round is recorded, and what follows it (completion, ledger and verification
// writes) is not all done.
func (a *Ask) PassPending(t Task) bool {
	return a != nil && !a.AskedAt.IsZero() && !a.AcceptedAt.IsZero() && !a.Conclusion && !a.ByAssistant && !a.BySupervisor &&
		t.verifying && !a.Stale(t)
}

// reminderDue: a card again only for an ask that has a card; a card-less one (NoCard) is listed by the briefing and the
// board, and so is a conclusion: it was pushed once, and the next pushes are the briefing's (#1226).
func (a *Ask) reminderDue(today time.Time) bool {
	return a != nil && a.MessageID != "" && !a.Conclusion && a.AcceptedAt.IsZero() && a.AskedAt.Before(today) && a.RemindedAt.Before(today)
}

// DeadlineDue: decision a waits past its deadline and was not handled yet.
func (a *Ask) DeadlineDue(now time.Time) bool {
	return a != nil && a.IsDecision() && !a.AskedAt.IsZero() && a.AcceptedAt.IsZero() && a.AgentReply == nil && !a.Deadline.IsZero() && a.DueAt.IsZero() &&
		a.RecheckAt.IsZero() && !now.Before(a.Deadline)
}

// takesDefault says the hub may answer a with its recommendation now that its deadline passed. A recommendation that
// only the owner's press can grant is never taken.
func (a *Ask) takesDefault(now time.Time) bool {
	return a.IsDecision() && a.Reversible && !a.Deadline.IsZero() && a.DueAt.IsZero() && !now.Before(a.Deadline) &&
		!a.IsFindingDrop() && !permconfirm.GrantsByPress(a.Options, a.Recommend)
}

// earlierCards are the cards of a and of the rounds before it, dead once another round takes a's place.
func (a *Ask) earlierCards() []string { return lastOf(slices.Concat(a.Earlier, a.Messages)) }

// cardOfEarlier keeps card mid, which landed after its round had ended, as an earlier round's.
func (a *Ask) cardOfEarlier(mid string) {
	a.Earlier = lastOf(append(slices.Clone(a.Earlier), mid))
}

func lastOf(cards []string) []string { return cards[max(0, len(cards)-earlierMost):] }

// keepPrepared keeps on the ledger's ask what was readied on a copy for its card, whether or not the card went out.
func (a *Ask) keepPrepared(prepared *Ask, visualUpdated bool) {
	if visualUpdated {
		a.VisualEvidence = prepared.VisualEvidence.Clone()
	}
	if prepared.IsDecision() {
		a.Story = prepared.Story
	}
}

// toldByBriefing: a briefing brought decision a to the owner now, on its card or in its list. It counts as the push that
// was due: one that waited for a briefing, one whose push did not go out, and one that came back from its supervisor.
func (a *Ask) toldByBriefing() {
	if a.ForBriefing || a.Unpushed || !a.RaisedAt.IsZero() {
		a.ForBriefing, a.Unpushed, a.PushedAt = false, false, time.Now().UTC()
	}
}

// NeverDefault: a decision of this why_owner is never taken by default: it cannot be undone, or other people will see it.
func NeverDefault(why string) bool {
	return why == cardburst.WhyIrreversible || why == cardburst.WhyVisible
}

// NeverTaken: a has no deadline, and nothing but the owner's answer ends it. Waits: the owner keeps decisions like it
// waiting (assistant.direction_decisions_wait). Sends: its recommendation sends a follow-up message.
func (a *Ask) NeverTaken(waits, sends bool) bool {
	return a.Deadline.IsZero() && (waits || sends || a.IsFindingDrop() || permconfirm.GrantsByPress(a.Options, a.Recommend) ||
		NeverDefault(a.WhyOwner) || !a.RaisedAt.IsZero() || a.OutsideID != "" && !a.DefaultAllowed)
}

// DeadlineText is the line a's deadline adds to its card and push (askround.DecisionDeadlineText). Direction: a is about
// priority or acceptance. Only such a decision can be reminded at its deadline and then have its setting switched off, so
// only its line reads the handled deadline; every other kind keeps the line it had.
func (a *Ask) DeadlineText(l i18n.Lang, loc *time.Location, now time.Time, manual, direction, waits bool) string {
	handled := time.Time{}
	if direction {
		handled = a.DueAt
	}
	return askround.DecisionDeadlineText(l, loc, a.Deadline, handled, now, manual, a.Reversible && !a.IsFindingDrop(),
		permconfirm.GrantsByPress(a.Options, a.Recommend), waits)
}

// IsFindingDrop says that a asks whether to drop investigation findings.
func (a *Ask) IsFindingDrop() bool { return IsFindingDrop(a.Reason, a.Options) }

// IsFindingDrop says that question with options asks to drop investigation findings. Every answer to it, Keep
// included, is the owner's alone.
func IsFindingDrop(question string, options []assistantwire.TodoDecisionOption) bool {
	_, legacy := taskapp.FindingDropIDs(question)
	return legacy || slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool { return len(o.DropsFindings) > 0 })
}

// How an answer in the owner's words went (Ask.TextDelivery): to the Agent, or recorded for the supervisor to follow up.
const (
	TextAgent    = "agent"
	TextRecorded = "recorded_for_supervisor"
)

// DecisionAgentReply is what the owner wrote about a decision in a chat instead of on its card.
type DecisionAgentReply struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	At        time.Time `json:"at"`
	ToldAt    time.Time `json:"told_at,omitzero"`
	Text      string    `json:"text,omitempty"`
	Handled   bool      `json:"handled,omitempty"`
	Closeout  string    `json:"closeout,omitempty"`
	// FromSupervisor marks a reply the owner wrote in a supervisor / direction conversation's
	// reverse-lookup path, rather than in the task's worker Agent chat. The restart sweep uses it
	// to rebuild the supervisor-specific routing (an explicit leader destination); records
	// written before this field existed stay false and keep the legacy no-To route.
	FromSupervisor bool `json:"from_supervisor,omitempty"`
}
