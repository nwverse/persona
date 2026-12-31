package taskapp

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// CloneAsks is a copy of asks that shares nothing with it.
func CloneAsks(asks []assistantwire.PendingOwnerAsk) []assistantwire.PendingOwnerAsk {
	out := slices.Clone(asks)
	for i := range out {
		out[i].Questions = slices.Clone(out[i].Questions)
	}
	return out
}

// OwnerOnly says that only the owner may settle an ask of class.
func OwnerOnly(class proto.DecisionClass) bool {
	switch class {
	case proto.DecisionMoney, proto.DecisionOutward, proto.DecisionIrreversible, proto.DecisionInPerson:
		return true
	}
	return false
}

// AskClass is the decision class of a why_owner. A recommendation that cannot be undone is irreversible whatever
// reason it gives.
func AskClass(why string, reversible *bool) proto.DecisionClass {
	return undoClass(cardpolicy.AskUserDecisionClass(why, ""), reversible)
}

// CardAsk is the ask an ask_user card puts to the owner.
func CardAsk(ix proto.Interaction) assistantwire.PendingOwnerAsk {
	a := assistantwire.PendingOwnerAsk{Class: undoClass(ix.DecisionClass, ix.Reversible), At: ix.CreatedAt, Round: ix.CreatedAt, Card: ix.ID}
	for _, q := range ix.Questions {
		a.Questions = append(a.Questions, q.Question)
	}
	return a
}

// PendingCardAsks are the asks of to-do todoID's owner cards still out. They count even when an earlier wait kept them
// from being registered on the ledger.
func PendingCardAsks(todoID string, pending []proto.Interaction) []assistantwire.PendingOwnerAsk {
	var out []assistantwire.PendingOwnerAsk
	for _, ix := range pending {
		if PendingOwnerQuestion(todoID, []proto.Interaction{ix}) {
			out = append(out, CardAsk(ix))
		}
	}
	return out
}

// HoldAsks are the asks that stay with the owner when an ask of class next, put in words, takes their place on the
// ledger: what is owner-only stays so until an ask that is owner-only too puts the same question. unclassed keeps the
// asks that name no class as well, for a task whose plan may give them one. Such an ask is a judge's summary, so any
// owner-only ask, or the judge's next one, takes its place.
func HoldAsks(asks []assistantwire.PendingOwnerAsk, next proto.DecisionClass, words []string, unclassed bool) []assistantwire.PendingOwnerAsk {
	var out []assistantwire.PendingOwnerAsk
	for _, a := range asks {
		if !OwnerOnly(a.Class) && (a.Class.Valid() || !unclassed) ||
			OwnerOnly(next) && (!a.Class.Valid() || putsAsk(words, a)) ||
			!a.Class.Valid() && a.Card == "" && !next.Valid() ||
			a.Card != "" && slices.ContainsFunc(out, func(o assistantwire.PendingOwnerAsk) bool { return o.Card == a.Card }) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// OpenAsks are the asks the owner has not answered in rows.
func OpenAsks(rows []db.TodoDecisionRow, todoID string, createdAt time.Time, reopenedAt *time.Time, asks []assistantwire.PendingOwnerAsk) []assistantwire.PendingOwnerAsk {
	return slices.DeleteFunc(slices.Clone(asks), func(a assistantwire.PendingOwnerAsk) bool {
		return ownerAnswer(rows, todoID, createdAt, reopenedAt, a) != ""
	})
}

// ReplacedAskError refuses a needs_user that would take the place of open, an ask of to-do todoID the owner has not
// settled.
func ReplacedAskError(todoID string, open assistantwire.PendingOwnerAsk) error {
	return fmt.Errorf("task %s still waits for the owner on a decision only they can make (%s): %q. Another needs_user would end that ask "+
		"unanswered, so nothing was written: wait for the owner's answer first. To put the same decision to them again, repeat that question "+
		"word for word as the headline or reason, with why_owner irreversible or visible_to_others", todoID, open.Class, AskWords(open))
}

// MergedAsksError refuses a needs_user that would take the place of n asks of to-do todoID the owner has not settled.
func MergedAsksError(todoID string, n int) error {
	return fmt.Errorf("task %s: this needs_user would take the place of %d decisions only the owner can make, and one answer cannot settle "+
		"them all, so nothing was written. Put one of them again, with no other's question as the headline or reason; when they share the "+
		"same question, wait for the owner's answers", todoID, n)
}

// AskWords is the question ask puts, in one line.
func AskWords(ask assistantwire.PendingOwnerAsk) string {
	for _, q := range ask.Questions {
		if strings.TrimSpace(q) != "" {
			return q
		}
	}
	return ""
}

// OwnerOnlyAsks are the asks among asks that only the owner can settle, each with its class. An ask that names no class
// takes the owner_step its planned task declared: a named class describes the ask, the step the whole task. A card
// listed twice, on the ledger and among those still out, is one ask of the stricter class.
func OwnerOnlyAsks(asks []assistantwire.PendingOwnerAsk, ownerStep string) []assistantwire.PendingOwnerAsk {
	var merged []assistantwire.PendingOwnerAsk
	for _, a := range asks {
		i := -1
		if a.Card != "" {
			i = slices.IndexFunc(merged, func(o assistantwire.PendingOwnerAsk) bool { return o.Card == a.Card })
		}
		switch {
		case i < 0:
			merged = append(merged, a)
		case OwnerOnly(a.Class) && !OwnerOnly(merged[i].Class) || !merged[i].Class.Valid():
			merged[i].Class = a.Class
		}
		if i >= 0 && merged[i].Round.IsZero() {
			merged[i].Round = a.Round
		}
	}
	var out []assistantwire.PendingOwnerAsk
	for _, a := range merged {
		if step := proto.DecisionClass(ownerStep); !a.Class.Valid() && OwnerOnly(step) {
			a.Class = step
		}
		if OwnerOnly(a.Class) {
			out = append(out, a)
		}
	}
	return out
}

// WithdrawalDecisionError refuses to withdraw to-do todoID's owner-only asks unless the owner answered each of them and
// id names one of those answers. rows are the to-do's decisions, oldest first. Which option the owner chose does not
// matter, because withdrawing carries nothing out.
func WithdrawalDecisionError(rows []db.TodoDecisionRow, todoID, id string, createdAt time.Time, reopenedAt *time.Time, asks []assistantwire.PendingOwnerAsk) error {
	if len(asks) == 0 {
		return nil
	}
	named, open := false, -1
	for i, a := range asks {
		answer := ownerAnswer(rows, todoID, createdAt, reopenedAt, a)
		named = named || answer != "" && answer == id
		if answer == "" && open < 0 {
			open = i
		}
	}
	why, class := "", asks[max(open, 0)].Class
	switch {
	case id == "":
		why = "withdraw_needs_user needs owner_withdraw_decision_id"
	case !named:
		why = "owner_withdraw_decision_id does not name a current owner answer to this ask"
	case open >= 0:
		why = fmt.Sprintf("owner_withdraw_decision_id answers one ask, and the owner has not answered another: %q", strings.Join(asks[open].Questions, " / "))
	default:
		return nil
	}
	return fmt.Errorf("task %s waits for the owner on a decision only they can make (%s): %s. It must be this task's own decision, "+
		"made by the owner after the ask was raised, by a press on that card or an answer bound to that ask; agent notes and answers "+
		"to other questions do not count. Without one, leave the ask with the owner", todoID, class, why)
}

// ownerAnswer is the id of the owner's latest current answer to ask. Provenance is what OwnerDeliveryWaiverDecision
// accepts: an owner card press, or a manual row bound to an ask round.
func ownerAnswer(rows []db.TodoDecisionRow, todoID string, createdAt time.Time, reopenedAt *time.Time, ask assistantwire.PendingOwnerAsk) string {
	latest := ""
	since := MaxTime(ask.At, ask.Round).Truncate(time.Microsecond)
	for _, d := range rows {
		if d.TodoID != todoID || strings.TrimSpace(d.Choice) == "" || d.CreatedAt.Before(since) ||
			!OwnerDecisionCurrent(d.CreatedAt, createdAt, reopenedAt, d.SupersededBy != "") {
			continue
		}
		card := OwnerCancellationCard(d, ownerwait.DecisionPrefix, time.RFC3339Nano)
		if (card || d.Source == db.DecisionManual && d.AskID != "") && answersAsk(d, card, ask) {
			latest = d.ID
		}
	}
	return latest
}

// answersAsk reports whether d names ask. The same question asked again on another card or in another round is another
// ask, so the words decide only for an ask that has neither. A card's grant is recorded under the card's creation time
// (ownerwait.DecisionSourceMessage) instead of its id, which another card can share: there the question must match too.
func answersAsk(d db.TodoDecisionRow, card bool, ask assistantwire.PendingOwnerAsk) bool {
	asked := slices.ContainsFunc(ask.Questions, func(q string) bool { return sameQuestion(q, d.Question) })
	switch {
	case ask.Card != "":
		return card && (d.SourceMessage == ask.Card || asked && decisionRound(d.SourceMessage, ask.Round))
	case !ask.Round.IsZero():
		return decisionRound(d.AskID, ask.Round) || card && decisionRound(d.SourceMessage, ask.Round)
	}
	return asked
}

// putsAsk reports whether words put ask's own question again. Only the question itself counts, not what else it says.
func putsAsk(words []string, ask assistantwire.PendingOwnerAsk) bool {
	return slices.ContainsFunc(words, func(w string) bool { return sameQuestion(w, AskWords(ask)) })
}

func undoClass(class proto.DecisionClass, reversible *bool) proto.DecisionClass {
	if !OwnerOnly(class) && reversible != nil && !*reversible {
		return proto.DecisionIrreversible
	}
	return class
}

// decisionRound compares instants, to the microsecond Postgres keeps: a round id may have the offset or the precision
// its time was stored with.
func decisionRound(id string, asked time.Time) bool {
	round, ok := strings.CutPrefix(id, ownerwait.DecisionPrefix)
	if !ok || asked.IsZero() {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, round)
	return err == nil && at.Truncate(time.Microsecond).Equal(asked.Truncate(time.Microsecond))
}

func sameQuestion(a, b string) bool {
	a, b = strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " ")
	return a != "" && strings.EqualFold(a, b)
}
