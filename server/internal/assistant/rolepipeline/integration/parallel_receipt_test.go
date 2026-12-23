package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Both receipt requests must reach the same storage CAS before either succeeds.
// Fail the first subsequent review write after the final receipt has committed.
type parallelReviewStore struct {
	*roleStore
	started atomic.Int32
	ready   chan struct{}
	reviews atomic.Int32
}

func (s *parallelReviewStore) PutTodoRolePipeline(ctx context.Context, id string, data json.RawMessage, expected int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	if expected == 1 {
		if s.started.Add(1) == 2 {
			close(s.ready)
		}
		select {
		case <-s.ready:
		case <-time.After(5 * time.Second):
			return nil, errors.New("the second receipt never reached the revision guard")
		}
	}
	return s.roleStore.PutTodoRolePipeline(ctx, id, data, expected, at)
}

func (s *parallelReviewStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	if row.State == "pending_review" && s.reviews.Add(1) == 1 {
		return errors.New("review ledger unavailable")
	}
	return s.roleStore.PutTodoSupervision(ctx, row)
}

func TestParallelRESTConcurrentReceiptsAndFinalLedgerReplay(t *testing.T) {
	now := time.Now().UTC()
	const id = "t_parallel"
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(toReviewPipeline(t, id, "producer", now), &p); err != nil {
		t.Fatal(err)
	}
	head := p.Attempts[1].Head
	p.StageHeads = []string{"", head, ""}
	stage := &p.Stages[p.Current]
	stage.ReadOnly, stage.VerifyGeneration = true, 3
	stage.ParallelRoles = []assistantwire.CollaborationRoleSlug{"@review", "@codeinsight"}
	var requests []assistantwire.RolePipelineReceiptRequest
	for _, role := range stage.ParallelRoles {
		key := proto.NewStartIdempotencyKey(now)
		stage.VerifySeats = append(stage.VerifySeats, assistantwire.RolePipelineVerifySeat{
			Role: role, StartKey: key, Head: head, MachineID: "server", SessionID: assistantwire.RolePipelineSessionID(role),
			State: assistantwire.RolePipelineSeatStateRunning, StartedAt: now,
		})
		requests = append(requests, assistantwire.RolePipelineReceiptRequest{SeatStartKey: key,
			Receipt: assistantwire.RolePipelineReceipt{StageIndex: p.Current, SeatRole: role, Kind: "done", Head: head, Verdict: "pass", Summary: "Checked the change"},
		})
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	st := &parallelReviewStore{roleStore: newRoleStore([]db.TodoRow{{ID: id, Title: "Verify changes", Origin: "conv1", CreatedAt: now, UpdatedAt: now}}, nil, map[string][]byte{id: raw}), ready: make(chan struct{})}
	st.supRows = []db.TodoSupervisionRow{{TodoID: id, Supervisor: "conv1", Reviews: json.RawMessage("[]"), UpdatedAt: now}}
	on, off := true, false
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{Hub: &roleTestHub{}, Store: func() assistant.Store { return st }, Logf: t.Logf, Modules: kernel.Builtin(), ID: "assistant"})
	if rec := pipelineWrite(t, svc, http.MethodPut, "/api/v1/assistant", `{"collaboration_roles":true,"tasks_kernel":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	post := func(in assistantwire.RolePipelineReceiptRequest) *httptest.ResponseRecorder {
		body, _ := json.Marshal(in)
		return pipelinePost(t, svc, id, "receipt", string(body))
	}
	out := make(chan *httptest.ResponseRecorder, 2)
	for _, in := range requests {
		go func() { out <- post(in) }()
	}
	a, b := <-out, <-out
	if a.Code != http.StatusOK {
		a, b = b, a
	}
	got := st.pipelineDocumentForTest(t, id)
	revision := st.pipeRevForTest(id)
	if a.Code != http.StatusOK || b.Code == http.StatusOK || st.reviews.Load() != 1 || got.State != assistantwire.RolePipelinePendingReview ||
		len(got.Attempts) != len(p.Attempts)+2 || got.Attempts[2].Role == got.Attempts[3].Role {
		t.Fatalf("concurrent receipts: %d %s and %d %s, reviews=%d stored=%+v", a.Code, a.Body, b.Code, b.Body, st.reviews.Load(), got)
	}
	final, prior := requests[0], requests[1]
	if final.Receipt.SeatRole != got.Attempts[3].Role {
		final, prior = prior, final
	}
	wrongKey, wrongBody := final, final
	wrongKey.SeatStartKey = prior.SeatStartKey
	wrongBody.Receipt.Summary += " (changed)"
	for _, stale := range []assistantwire.RolePipelineReceiptRequest{prior, wrongKey, wrongBody} {
		if rec := post(stale); rec.Code != http.StatusConflict || st.reviews.Load() != 1 {
			t.Fatalf("unrelated receipt started review: %d %s", rec.Code, rec.Body)
		}
	}
	if rec := post(final); rec.Code != http.StatusOK || st.reviews.Load() != 2 || st.supervisionStateForTest(id) != "pending_review" ||
		st.pipeRevForTest(id) != revision || !strings.Contains(rec.Body.String(), `"wait_review":true`) {
		t.Fatalf("final ledger compensation: %d %s, writes=%d", rec.Code, rec.Body, st.reviews.Load())
	}
}
