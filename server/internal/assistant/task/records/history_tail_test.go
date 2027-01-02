package records

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db/todohistory"
)

type syntheticEvent struct {
	Kind     string            `json:"kind"`
	By       string            `json:"by,omitempty"`
	Approval map[string]string `json:"approval,omitempty"`
	Round    string            `json:"round_id,omitempty"`
	local    int
}

type historyWriter struct {
	BriefStore
	updated bool
}

func (w historyWriter) PutTaskBriefState(context.Context, string, json.RawMessage, time.Time) (bool, error) {
	return w.updated, nil
}

func TestBriefTailPreservesScopeLimitsAndApprovals(t *testing.T) {
	for _, limit := range []int{40, 100} {
		var log []syntheticEvent
		for i := range limit {
			log = append(log, syntheticEvent{Kind: []string{"scope", "estimate"}[i%2], By: "owner", Approval: map[string]string{"conversation": "approver"}, local: i + 1})
		}
		for i := range 150 {
			log = append(log, syntheticEvent{Kind: "dispatch", Round: fmt.Sprint(i)}, syntheticEvent{Kind: "completion", Round: fmt.Sprint(i)})
		}
		state, err := json.Marshal(map[string]any{"log": log})
		if err != nil {
			t.Fatal(err)
		}
		hot, err := SaveBrief(t.Context(), historyWriter{updated: true}, "brief", state, log, &todohistory.Summary{})
		if err != nil || len(hot) != 128 {
			t.Fatalf("limit %d: %d hot, %v", limit, len(hot), err)
		}
		if n := ScopeChanges(hot, func(e syntheticEvent) string { return e.Kind }); n != limit {
			t.Fatalf("count reset to %d", n)
		}
		for i := range limit {
			if hot[i].local != i+1 || hot[i].Approval["conversation"] != "approver" || hot[i].By != "owner" {
				t.Fatal("approval or rollback marker lost")
			}
		}
		if _, err := SaveBrief(t.Context(), historyWriter{}, "brief", state, log, &todohistory.Summary{}); err == nil {
			t.Fatal("zero-row update published")
		}
		if len(log) != limit+300 || log[limit].Round != "0" {
			t.Fatal("writer modified input")
		}
	}
}
