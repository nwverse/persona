package integration_test

import (
	"context"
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
			hub.beforeSend = func(id string) {
				if id == arWorkerSess {
					attempts.Add(1)
				}
			}
			hub.sendErr = tc.cause
			msg, failed := reviewOfflineTask(t, svc, "rework")
			if !failed || !strings.Contains(msg, tc.cause.Error()) || !strings.Contains(msg, "round 1") {
				t.Fatalf("missing delivery error: %s", msg)
			}
			if tc.unknown {
				if !strings.Contains(msg, "Delivery is unconfirmed") || !strings.Contains(msg, "Do not resend") || strings.Contains(msg, "agent_send") {
					t.Fatalf("unsafe retry advice: %s", msg)
				}
			} else if !strings.Contains(msg, "did not receive") || !strings.Contains(msg, "agent_send") {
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

func TestOfflineReworkKeepsReviewTurnUntilReceipt(t *testing.T) {
	svc, st, hub := offlineReworkEnv(t)
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	hub.beforeSend = func(id string) {
		if id == arWorkerSess {
			close(entered)
			<-release
			if autoReviewTodoDone(st) {
				t.Error("worker received rework after acceptance")
			}
		}
	}
	type result struct {
		msg    string
		failed bool
	}
	review := func(verdict string) <-chan result {
		out := make(chan result, 1)
		go func() { msg, failed := reviewOfflineTask(t, svc, verdict); out <- result{msg, failed} }()
		return out
	}
	rework := review("rework")
	select {
	case <-entered:
	case r := <-rework:
		t.Fatalf("returned before send: %+v", r)
	case <-time.After(5 * time.Second):
		t.Fatal("no send")
	}
	accepted := review("accepted")
	select {
	case r := <-rework:
		t.Fatalf("returned before receipt: %+v", r)
	case r := <-accepted:
		t.Fatalf("accepted before receipt: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	for _, out := range []<-chan result{rework, accepted} {
		select {
		case r := <-out:
			if r.failed {
				t.Fatal(r.msg)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("review stuck")
		}
	}
	if !autoReviewTodoDone(st) {
		t.Fatal("task still open")
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.sends) != 1 || hub.sends[0].SessionID != arWorkerSess || !strings.Contains(hub.sends[0].Text, "Correct the missing totals") {
		t.Fatalf("sends: %+v", hub.sends)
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
