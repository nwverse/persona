package availability

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestSummarizeFrontLane(t *testing.T) {
	now := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	decided := func(at time.Time, state, outcome, by string, ms float64) db.WorkEvent {
		return db.WorkEvent{At: at, SessionID: "main", Kind: FrontLaneShadowEvent, Detail: map[string]any{"state": state, "outcome": outcome, "by": by, "ms": ms}}
	}
	events := []db.WorkEvent{
		decided(now.Add(-2*time.Hour), waitOwnerRound, "answer", "model", 1),
		decided(now, waitOwnerRound, "answer", "model", 400),
		decided(now.Add(time.Minute), waitOwnerRound, "main", "timeout", 2000),
		decided(now.Add(2*time.Minute), WaitBackground, "route", "named", 0),
	}
	acted := decided(now, WaitBackground, "answer", "model", 1)
	acted.Kind = FrontLaneEvent
	view := SummarizeAvailability(1, now.Add(-time.Hour), append(events, acted), time.UTC, nil, nil)
	if got := view.FrontLane; got == nil || got.Decide.N != 1 || got.Outcomes[WaitBackground]["answer"] != 1 {
		t.Errorf("acted on: %+v", got)
	}
	got := view.FrontLaneShadow
	if got == nil || !got.RecordedSince.Equal(now) || got.Outcomes[waitOwnerRound]["answer"] != 1 || got.Outcomes[waitOwnerRound]["main"] != 1 ||
		got.Outcomes[WaitBackground]["route"] != 1 || got.By["timeout"] != 1 || got.Decide.N != 3 || got.Decide.Median != 0.4 || got.Decide.P90 != 2 {
		t.Errorf("%+v", got)
	}
	if none := SummarizeAvailability(1, now.Add(time.Hour), events, time.UTC, nil, nil).FrontLaneShadow; none != nil {
		t.Errorf("a period without any reads %+v", none)
	}
}
