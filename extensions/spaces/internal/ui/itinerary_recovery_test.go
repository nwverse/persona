package ui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var lostWrite = errors.New("storage update refused")

func TestTripReviewKeepsConflictTimesOutsideTruncatedSubtitles(t *testing.T) {
	a, s := travelStore(t, 0)
	ready := enableTravel(t, a, s)
	ready.J.Tab = "review"
	v := tripView(t, a, ready, 18, "en")
	var details []string
	for _, section := range v.Sections[1:] {
		for _, item := range section.Items {
			if item.Type == "text" {
				details = append(details, item.Text)
			}
		}
	}
	if len(details) != 2 || !strings.Contains(details[0], "20 min") || !strings.Contains(details[1], "15 min") {
		t.Fatalf("missing transfer information %v", details)
	}
}

// Simulate a failure after building a complete change but before publishing it.
type refusingStore struct {
	kernel.Storage
	writes int
}

func (s *refusingStore) Update(fn func(*kernel.Base, time.Time) error) error {
	s.writes++
	return s.Storage.Update(func(b *kernel.Base, now time.Time) error {
		if err := fn(b, now); err != nil {
			return err
		}
		return lostWrite
	})
}

func TestTripDraftSurvivesWriteFailure(t *testing.T) {
	a, s := travelStore(t, 0)
	ready := enableTravel(t, a, s)
	backing := a.st
	gate := &refusingStore{Storage: backing}
	a.st = gate
	move := act(t, a, ready, "itinerary:move", nil)
	preview := act(t, a, decode(t, move.View), "itinerary:preview", map[string]string{"departure": "2027-06-01"})
	if gate.writes != 0 {
		t.Fatal("preview attempted to write")
	}
	guard := tripAction(t, preview.View, "trip_apply:")
	state := decode(t, preview.View)
	_, err := a.Act(context.Background(), request(6, state, nil, guard.ID))
	if !errors.Is(err, lostWrite) || gate.writes != 1 {
		t.Fatal("lost write should not produce a saved receipt", err)
	}
	if body := viewText(drawPage(t, a, ready, 6)); !strings.Contains(body, "2027-05-08") {
		t.Fatal("failed write changed the trip")
	}
	restored := drawPage(t, a, state, 6)
	if tripAction(t, restored, "trip_apply:").ID != guard.ID || decode(t, restored).J.Draft != "2027-06-01" {
		t.Fatal("preview or draft lost")
	}
	a.st = backing
	saved := act(t, a, state, guard.ID, nil)
	if !strings.Contains(viewText(saved.View), "2027-06-01") {
		t.Fatal("retry failed", saved.Toast)
	}
}
