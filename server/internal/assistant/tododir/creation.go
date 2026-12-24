package tododir

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// SetCreatedDirection stores a creation decision once. Only legacy parents may infer a direction from
// supervision; an explicitly cleared parent's old supervisor must not restore its direction.
// parent and resolve keep the assistant's snapshots and topology access outside this pure rule.
func SetCreatedDirection[T any](row *db.TodoRow, parent func(string) (T, bool),
	stored func(T) (string, bool), resolve func(T) string, origin T, isLeader func(string) bool,
) {
	row.DirectionID = strings.TrimSpace(row.DirectionID)
	if row.DirectionID == "" && !row.DirectionStored {
		if isLeader(row.Origin) {
			row.DirectionID = row.Origin
		} else if p, ok := parent(row.PartOf); ok {
			id, explicit := stored(p)
			row.DirectionID = id
			if id == "" && !explicit {
				row.DirectionID = resolve(p)
			}
		}
		if row.DirectionID == "" && row.Origin != "" {
			row.DirectionID = resolve(origin)
		}
	}
	row.DirectionStored = true
}

// SupervisorDirection resolves either a direction leader or a task-leader supervision chain.
func SupervisorDirection[T, D any](ctx context.Context, supervisor string, origin T,
	isLeader func(context.Context, string) bool, resolve func(context.Context, T) (string, *D, bool),
) string {
	if isLeader(ctx, supervisor) {
		return supervisor
	}
	id, _, _ := resolve(ctx, origin)
	return id
}

// ClaimCandidate is the read-only snapshot of an open to-do evaluated when a conversation is promoted to a direction.
type ClaimCandidate struct {
	id, partOf, origin, conversationID, directionID, supervisor string
	createdAt, updatedAt                                        int64
}

// NewClaimCandidate constructs a ClaimCandidate snapshot for promoted-direction task claiming.
func NewClaimCandidate(id, partOf, origin, conversationID, directionID, supervisor string, createdAt, updatedAt time.Time) ClaimCandidate {
	var cns, uns int64
	if !createdAt.IsZero() {
		cns = createdAt.UnixNano()
	}
	if !updatedAt.IsZero() {
		uns = updatedAt.UnixNano()
	}
	return ClaimCandidate{
		id: id, partOf: partOf, origin: origin, conversationID: conversationID,
		directionID: directionID, supervisor: supervisor,
		createdAt: cns, updatedAt: uns,
	}
}

// ClaimPromotedDirectionIDs returns the sorted IDs of unassigned open to-dos that belong to conversation directionID
// when it becomes a direction.
//
// Rules:
//   - Only unassigned tasks (directionID == "") are eligible; tasks explicitly assigned to any direction are untouched.
//   - Direct claim: tasks supervised by directionID (including task-leader workers resolved onto directionID), or
//     unsupervised tasks whose conversationID (or origin when conversationID is empty) is directionID.
//   - When previouslyEndedAt > 0 (the direction had ended before and is being reopened), unsupervised tasks created at
//     or before previouslyEndedAt are not reclaimed — ending the direction already cleared their direction label.
//   - When promotedAt > 0 (startup reconciliation for already-active directions), only tasks created strictly before
//     promotedAt and not updated after promotedAt are eligible, so an explicit manual clear (PATCH direction_id="")
//     after promotion is never undone.
//   - Unassigned open descendants connected via partOf to any claimed task are claimed along with it (unless guarded
//     out by another supervisor, explicit direction_id, or the reopen/reconciliation timestamps).
func ClaimPromotedDirectionIDs(directionID string, candidates []ClaimCandidate, previouslyEndedAt, promotedAt int64) []string {
	if directionID == "" || len(candidates) == 0 {
		return nil
	}
	byID := make(map[string]ClaimCandidate, len(candidates))
	children := make(map[string][]string)
	for _, c := range candidates {
		if c.id == "" {
			continue
		}
		byID[c.id] = c
	}
	for _, c := range byID {
		if c.partOf != "" && c.partOf != c.id {
			if _, ok := byID[c.partOf]; ok {
				children[c.partOf] = append(children[c.partOf], c.id)
			}
		}
	}

	reconcileEligible := func(c ClaimCandidate) bool {
		if promotedAt <= 0 {
			return true
		}
		return c.createdAt > 0 && c.createdAt < promotedAt && (c.updatedAt == 0 || c.updatedAt <= promotedAt)
	}

	claimed := make(map[string]bool)
	queue := make([]string, 0)
	for _, c := range byID {
		if strings.TrimSpace(c.directionID) != "" {
			continue
		}
		if !reconcileEligible(c) {
			continue
		}
		direct := false
		if c.supervisor != "" {
			direct = c.supervisor == directionID
		} else {
			home := strings.TrimSpace(c.conversationID)
			if home == "" {
				home = strings.TrimSpace(c.origin)
			}
			if home == directionID && (previouslyEndedAt <= 0 || c.createdAt > previouslyEndedAt) {
				direct = true
			}
		}
		if direct {
			claimed[c.id] = true
			queue = append(queue, c.id)
		}
	}

	for len(queue) > 0 {
		parentID := queue[0]
		queue = queue[1:]
		for _, childID := range children[parentID] {
			if claimed[childID] {
				continue
			}
			child := byID[childID]
			if strings.TrimSpace(child.directionID) != "" {
				continue
			}
			if child.supervisor != "" && child.supervisor != directionID {
				continue
			}
			if !reconcileEligible(child) {
				continue
			}
			if child.supervisor == "" && previouslyEndedAt > 0 && child.createdAt <= previouslyEndedAt {
				continue
			}
			claimed[childID] = true
			queue = append(queue, childID)
		}
	}

	if len(claimed) == 0 {
		return nil
	}
	out := make([]string, 0, len(claimed))
	for id := range claimed {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}
