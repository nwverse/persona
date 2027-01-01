package autopull

import "time"

// NewReplenishDeletedTodoEvent resolves the three direction keys of a deleted to-do through fixed and assembles the
// replenishment event. It does no I/O; the root reads Identities once and passes its Fixed method.
func NewReplenishDeletedTodoEvent(
	id, notes, rawDirectionID, rawSupervisor, rawOrigin string,
	hasSupervision bool,
	landed, alreadyCancelled bool,
	cancelledAt, doneAt *time.Time,
	supervisionUpdatedAt, updatedAt, createdAt time.Time,
	fixed func(string) string,
) DeletedTodoEvent {
	directionID := fixed(rawDirectionID)
	supervisor := ""
	if hasSupervision {
		supervisor = fixed(rawSupervisor)
	}
	origin := fixed(rawOrigin)
	return NewDeletedTodoEvent(
		id, notes, directionID, supervisor, origin,
		landed, alreadyCancelled, cancelledAt, doneAt,
		supervisionUpdatedAt, updatedAt, createdAt,
	)
}
