package book

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestRuntimeProviderWaitSkipsHistoricalReference(t *testing.T) {
	const reference = "https://github.com/example/app/pull/10"
	const source = "https://github.com/example/app/pull/12"
	now := time.Now().UTC()

	sourceStatus := stages.TodoPRStatus{URL: source, State: "merged", CheckedAt: now}
	historicalStatus := stages.TodoPRStatus{URL: reference, State: "open", Checks: "pending"}
	stage := stages.TodoStage{
		PR:              source,
		PRStatus:        &sourceStatus,
		PRs:             []string{reference},
		EarlierPRStatus: map[string]stages.TodoPRStatus{reference: historicalStatus},
		Phase:           assistantwire.TaskPhaseWaiting,
		ObservedWait:    true,
		WaitState: &assistantwire.TaskWaitState{
			WaitingOn: assistantwire.WaitExternal,
			Target:    assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: reference},
		},
	}

	store := &historyStageStore{values: map[string]any{db.TodoStagesKey: map[string]stages.TodoStage{"t": stage}}}
	stageBook := stages.New(&historyStageHost{store: store})
	book := New(Config{})
	book.rows = map[string]*Todo{"t": {ID: "t"}}

	inputs := stages.NewRuntimeInputs(
		func() string { return "merged" },
		"checks pending",
		false,
		func(pr string, earlier []string) []string {
			deliveries := []string{pr}
			for _, url := range earlier {
				if url != reference {
					deliveries = append(deliveries, url)
				}
			}
			return deliveries
		},
		map[string]bool{reference: true},
	)

	updated, _, err := stageBook.ObservePR(context.Background(), "t", sourceStatus, &inputs,
		func(stages.TodoPRStatus, *stages.TodoPRStatus) (map[string]any, error) { return nil, nil },
		func(observed stages.TodoStage, _ stages.Observed) { book.SetStage("t", observed) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Phase != assistantwire.TaskPhaseReviewing || updated.WaitState != nil || updated.Delivery == nil ||
		updated.Delivery.State != stages.DeliveryMerged {
		t.Fatalf("a reference was treated as pending delivery: phase=%s wait=%+v delivery=%+v",
			updated.Phase, updated.WaitState, updated.Delivery)
	}

	row, ok := book.Resident("t")
	if !ok {
		t.Fatal("stage publication missing from Book")
	}
	if row.Phase != assistantwire.TaskPhaseReviewing || row.WaitState != nil ||
		row.Delivery == nil || row.Delivery.State != stages.DeliveryMerged {
		t.Fatalf("Book row was not published: phase=%s wait=%+v delivery=%+v",
			row.Phase, row.WaitState, row.Delivery)
	}
}
