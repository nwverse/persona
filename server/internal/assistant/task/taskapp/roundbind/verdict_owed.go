package roundbind

import (
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// VerdictOvertaken reports that nothing follows any more from the verdict kept at judged, though what follows it was
// not done yet: the task is not open under a supervisor for this work any more (open: not closed, held or opened again
// since), new work began (sameWork), its ledger has another verdict (sameVerdict), another run began (was, now), or
// something came later, a review or a judgment (newer).
func VerdictOvertaken(judged time.Time, open, sameWork, sameVerdict bool, was, now *db.TodoRun, newer ...time.Time) bool {
	if !open || !sameWork || !sameVerdict || was != nil && (now == nil || *now != *was) {
		return true
	}
	for _, at := range newer {
		if at.After(judged) {
			return true
		}
	}
	return false
}

// KeptError is the error a judgment was kept with, from its text: it is still each of kinds whose text it has. No text,
// no error.
func KeptError(text string, kinds ...error) error {
	if text == "" {
		return nil
	}
	e := keptError{text: text}
	for _, kind := range kinds {
		if strings.Contains(text, kind.Error()) {
			e.kinds = append(e.kinds, kind)
		}
	}
	return e
}

type keptError struct {
	text  string
	kinds []error
}

func (e keptError) Error() string { return e.text }

func (e keptError) Is(target error) bool {
	for _, kind := range e.kinds {
		if errors.Is(kind, target) {
			return true
		}
	}
	return false
}
