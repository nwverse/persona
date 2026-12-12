// Package delivered holds the two-level after-dependency readiness rule for the
// owner-verification state.
//
// A prerequisite can be supervisor-accepted and still be open in user_check: the
// owner has not yet tapped Pass and may send the work back for rework. Ordinary
// after edges may receive a *delivered* advisory at that point — "delivered,
// awaiting owner verification" — but that is never final satisfaction. The strict
// gate (DoneAt, merged delivery PRs, request/part_of acceptance, dispatch SQL and
// automatic candidate selection) keeps its own criterion and must not use this
// package. The advisory only reaches the owning supervisor and never starts work.
//
//persona:layer library
package delivered

import (
	"slices"
	"strings"
	"time"
)

// ReasonUserCheck is the SupervisePrerequisite.Reason value for a prerequisite
// whose delivery is accepted by the supervisor but still awaits the owner's Pass.
const ReasonUserCheck = "user_check"

// KeyPrefix names the advisory round in the signal key / durable outbox round. It
// is deliberately disjoint from the strict "after:" and blocker round namespaces.
const KeyPrefix = "delivered:after:"

// Facts is the small, store-free projection of one prerequisite to-do the rule needs.
type Facts struct {
	// Done is true once the to-do has a terminal closure (DoneAt != nil).
	Done bool
	// Cancelled excludes a prerequisite that can never deliver.
	Cancelled bool
	// StartError is the prerequisite's non-empty failed-start marker ("" when healthy).
	StartError string
	// UserCheck is true while the effective review state is reviewUserCheck
	// (supervisor accepted with user_check, the owner still owes Pass).
	UserCheck bool
}

// PendingOwnerCheck reports whether the prerequisite is delivered but not finally
// closed: it is open, healthy and sitting in owner verification. Such a node may
// only produce a delivered advisory, never strict satisfaction.
func PendingOwnerCheck(f Facts) bool {
	return !f.Done && !f.Cancelled && f.StartError == "" && f.UserCheck
}

// Level is the readiness of one ordinary after edge.
type Level int

const (
	// None means the prerequisite is neither finally satisfied nor delivered.
	None Level = iota
	// Delivered means supervisor-accepted in user_check, pending the owner's Pass.
	Delivered
	// Satisfied means terminal closure or merged delivery (the existing strict rule).
	Satisfied
)

// Of classifies a prerequisite from its projected facts. Strict terminal closure
// wins over the user_check flag (a closed row never stays "delivered").
func Of(f Facts) Level {
	if f.Cancelled || f.StartError != "" {
		return None
	}
	if f.Done {
		return Satisfied
	}
	if f.UserCheck {
		return Delivered
	}
	return None
}

// RoundStamp returns the microsecond-truncated timestamp that names the current
// owner-verification round. A zero time yields the empty string so callers fall
// back to a stable "open" segment rather than formatting the zero instant.
func RoundStamp(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// Edge is one ordinary after prerequisite projected for the advisory evaluation.
type Edge struct {
	ID    string
	Title string
	Facts
	// CheckAt names the current user_check round (the accepting review time, or the
	// supervision ledger update). It rotates when the owner rejects and work returns.
	CheckAt time.Time
}

// Prerequisite is a delivered edge rendered on the supervision entry.
type Prerequisite struct {
	ID    string
	Title string
}

// Advisory evaluates the ordinary after edges of one dependent.
//
// ok is true only when every edge is resolved either by terminal closure or by a
// delivered user_check round AND at least one edge is still in user_check. Open
// work, missing, cancelled or failed edges make ok false so the caller stays
// silent (the strict path owns those). The returned key is the stable,
// order-independent idempotency round; the user_check stamps make a rejection and
// re-acceptance a new round.
func Advisory(edges []Edge, candidateReopenedAt time.Time) (prereqs []Prerequisite, key string, ok bool) {
	ids := make([]string, 0, len(edges))
	stamps := make([]string, 0, len(edges))
	for _, e := range edges {
		id := strings.TrimSpace(e.ID)
		if id == "" {
			continue
		}
		ids = append(ids, id)
		switch Of(e.Facts) {
		case Satisfied:
			continue
		case Delivered:
			prereqs = append(prereqs, Prerequisite{ID: id, Title: e.Title})
			stamps = append(stamps, id+"@"+RoundStamp(e.CheckAt))
		default:
			return nil, "", false
		}
	}
	if len(prereqs) == 0 {
		return nil, "", false
	}
	slices.Sort(ids)
	key = KeyPrefix + strings.Join(ids, ",")
	if !candidateReopenedAt.IsZero() {
		key += "@reopen:" + RoundStamp(candidateReopenedAt)
	}
	slices.Sort(stamps)
	key += "@uc:" + strings.Join(stamps, ",")
	return prereqs, key, true
}
