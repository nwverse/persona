package truth

import (
	"cmp"
	"strings"
	"time"
)

func InScope(sid, supervisor, origin, direction, conversation string) bool {
	return sid != "" && (sid == supervisor || sid == origin || sid == direction || sid == conversation)
}

// Pointer keeps the application-specific pointer type outside the library.
func Pointer[T any](p Projection, makePointer func(string, string, string, string, time.Time) T, id, title, phase, review, stage, waiting, blocker string, updated, created time.Time) T {
	switch strings.ToLower(strings.TrimSpace(waiting)) {
	case "user", "owner":
		if p.Complete() && !p.ids[id] {
			blocker = "INVALID_OWNER_WAIT " + blocker
		}
	}
	if updated.IsZero() {
		updated = created
	}
	return makePointer(id, title, cmp.Or(phase, review, stage, "open"), blocker, updated)
}
