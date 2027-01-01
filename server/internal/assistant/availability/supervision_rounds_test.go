package availability

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestSummarizeSupervisionRounds(t *testing.T) {
	now := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	round := func(at time.Time, detail string) db.WorkEvent {
		var d map[string]any
		if err := json.Unmarshal([]byte(detail), &d); err != nil {
			t.Fatal(err)
		}
		return db.WorkEvent{At: at, MachineID: "server", SessionID: "main", Kind: SupervisionRoundEvent, Detail: d}
	}
	events := []db.WorkEvent{
		round(now.Add(-2*time.Hour), `{"role":"main","signals":9,"joined":9,"waits":{"return":[9]}}`),
		round(now, `{"role":"main","signals":3,"joined":2,"waits":{"return":[10,30],"decision":[5]}}`),
		round(now.Add(time.Minute), `{"role":"main","signals":1,"joined":0,"waits":{"return":[20]}}`),
		round(now.Add(time.Minute), `{"role":"leader","signals":1,"joined":0,"waits":{"notice":[600]}}`),
	}
	got := SummarizeAvailability(1, now.Add(-time.Hour), events, time.UTC, nil, nil).SupervisionRounds
	if got.RecordedSince == nil || !got.RecordedSince.Equal(now) {
		t.Errorf("recorded since %v", got.RecordedSince)
	}
	main := got.ByRole[SupervisorMain]
	if main.Rounds != 2 || main.Signals != 4 || main.Joined != 2 {
		t.Errorf("main: %+v", main)
	}
	if w := main.Wait["return"]; w.N != 3 || w.Median != 20 || w.P90 != 30 {
		t.Errorf("main's returns waited %+v", w)
	}
	if w := got.ByRole[SupervisorLeader]; w.Rounds != 1 || w.Wait["notice"].Median != 600 || len(w.Wait) != 1 {
		t.Errorf("leader: %+v", w)
	}

	none, err := json.Marshal(SummarizeAvailability(1, now, nil, time.UTC, nil, nil).SupervisionRounds)
	if err != nil || strings.Contains(string(none), "recorded_since") || strings.Contains(string(none), "rounds\":0") {
		t.Errorf("a period without the metric reads %s, %v", none, err)
	}
}
