package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func offlineReworkEnv(t *testing.T) (*assistant.Service, *autoReviewStore, *autoReviewHub) {
	t.Helper()
	worker := autoReviewAcceptWorker(time.Now())
	worker.Status, worker.State = proto.StatusOffline, proto.StateOffline
	worker.Capabilities = &proto.SessionCapabilities{Read: true, Send: true}
	return newAutoReviewEnv(t, worker, nil, nil)
}

func reviewOfflineTask(t *testing.T, svc *assistant.Service, verdict string) (string, bool) {
	t.Helper()
	args := map[string]any{"todo_id": arTodoID, "verdict": verdict, "note": "Correct the missing totals"}
	if verdict == "accepted" {
		args["checks"] = autoReviewAcceptChecks()
		args["note"] = "Verified all criteria"
	}
	return acceptAutoReview(t, svc, args)
}

func TestOfflineReworkDeliveryResult(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cause   error
		unknown bool
	}{
		{"refused", errors.New("worker has exited"), false},
		{"timeout", context.DeadlineExceeded, true},
		{"disconnect", rpc.ErrDropped, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, hub := offlineReworkEnv(t)
			var attempts atomic.Int32
			hub.beforeSend = func(_ context.Context, id string, _ json.RawMessage) error {
				if id == arWorkerSess {
					attempts.Add(1)
				}
				return nil
			}
			hub.sendErr = tc.cause
			msg, failed := reviewOfflineTask(t, svc, "rework")
			if !failed || !strings.Contains(msg, tc.cause.Error()) || !strings.Contains(msg, "round 1") {
				t.Fatalf("missing delivery error: %s", msg)
			}
			if tc.unknown {
				if !strings.Contains(msg, "Delivery is unconfirmed") || !strings.Contains(msg, "Do not resend") || strings.Contains(msg, "retry_rework") {
					t.Fatalf("unsafe retry advice: %s", msg)
				}
			} else if !strings.Contains(msg, "did not receive") || !strings.Contains(msg, "retry_rework") {
				t.Fatalf("missing recovery advice: %s", msg)
			}
			st.mu.Lock()
			defer st.mu.Unlock()
			v := st.supervision[0]
			if attempts.Load() != 1 || v.State != "rework" || v.Round != 1 {
				t.Fatalf("attempts=%d state=%s round=%d", attempts.Load(), v.State, v.Round)
			}
		})
	}
}

func TestOfflineReworkAfterAcceptanceDoesNotSend(t *testing.T) {
	svc, st, hub := offlineReworkEnv(t)
	if msg, failed := reviewOfflineTask(t, svc, "accepted"); failed || !autoReviewTodoDone(st) {
		t.Fatalf("acceptance: %s", msg)
	}
	if msg, failed := reviewOfflineTask(t, svc, "rework"); !failed {
		t.Fatalf("closed task allowed rework: %s", msg)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.sends) != 0 {
		t.Fatalf("sends: %+v", hub.sends)
	}
}
