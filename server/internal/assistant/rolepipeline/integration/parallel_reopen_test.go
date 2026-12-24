package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type reopenGateStore struct {
	*reviewStore
	enabled    atomic.Bool
	unreadable bool
}

func (s *reopenGateStore) ListTodoRepositories(_ context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	if !s.enabled.Load() {
		return nil, nil
	}
	if s.unreadable {
		return nil, errors.New("repository gate unavailable")
	}
	out := make(map[string][]repository.TaskRepository)
	for _, id := range ids {
		out[id] = []repository.TaskRepository{{RepoID: "repository", Links: []repository.TaskLink{{Kind: "pull_request", Role: repository.LinkRoleDelivery, CanonicalURL: "https://github.com/example/project/pull/1"}}}}
	}
	return out, nil
}

type reopenGateHub struct {
	*roleTestHub
	starts atomic.Int32
}

func (h *reopenGateHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceSessionStart {
		h.starts.Add(1)
	}
	return h.roleTestHub.DeviceCall(ctx, call)
}

func TestParallelOrdinaryPatchReopenReadsTheLiveRepositoryGate(t *testing.T) {
	for _, gate := range []string{"pending pull request", "failed repository read"} {
		t.Run(gate, func(t *testing.T) {
			hub := &reopenGateHub{roleTestHub: &roleTestHub{}}
			st := &reopenGateStore{reviewStore: newReviewStore(&platformtest.MemStore{}), unreadable: gate == "failed repository read"}
			on, off := true, false
			if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off}); err != nil {
				t.Fatal(err)
			}
			finished := make(chan struct{}, 1)
			svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: kernel.Builtin(), ID: "assistant", Logf: func(format string, _ ...any) {
				if strings.Contains(format, "prepare verification seats") {
					select {
					case finished <- struct{}{}:
					default:
					}
				}
			}})
			if res := pipelineWrite(t, svc, http.MethodPut, "/api/v1/assistant", `{"collaboration_roles":true,"tasks_kernel":true}`); res.Code != http.StatusOK {
				t.Fatalf("enable: %d %s", res.Code, res.Body)
			}
			id := createReviewTodo(t, svc, "Reopen gated verification")
			p, _ := parallelReceiptFixture(t, id, time.Now().UTC())
			p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "server", SessionID: "producer", Cwd: "/work"}}
			st.seedPipeline(t, id, &p)
			for _, body := range []string{`{"done":true}`, `{"done":false}`} {
				rec := pipelineWrite(t, svc, http.MethodPatch, "/api/v1/todos/"+id, body)
				if rec.Code != http.StatusOK {
					t.Fatalf("PATCH %s: %d %s", body, rec.Code, rec.Body)
				}
				st.enabled.Store(true)
			}
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatalf("reopen dispatch did not observe the task gate: %+v", st.pipelineDocument(t, id))
			}
			reopened := st.pipelineDocument(t, id)
			if reopened.State != assistantwire.RolePipelineRunning || reopened.Stages[2].VerifyGeneration != p.Stages[2].VerifyGeneration+1 || hub.starts.Load() != 0 {
				t.Fatalf("gated reopen launched work: starts=%d doc=%+v", hub.starts.Load(), reopened)
			}
			for i, seat := range reopened.Stages[2].VerifySeats {
				if seat.State != assistantwire.RolePipelineSeatStatePending || seat.MachineID != "" || seat.StartKey == "" || seat.StartKey == p.Stages[2].VerifySeats[i].StartKey {
					t.Fatalf("reserved key lost or claimed under a task gate: %+v", seat)
				}
			}
			if !st.unreadable {
				got := pipelineResult(t, pipelineRequest(svc, "todos/"+id+"/pipeline", "full", "en", ""))
				if got.Summary.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting {
					t.Fatalf("dispatch and detail disagree: %+v", got.Summary)
				}
			}
		})
	}
}
