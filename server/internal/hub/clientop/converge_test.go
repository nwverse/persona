package clientop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientopstore"
	"github.com/nwverse/persona/server/internal/i18n"
)

type convergeStore struct {
	ops          map[string]clientopstore.ClientOp
	finishCalls  int
	failFinish   error
	beforeFinish func()
	modelInput   devicewire.ModelInputState
}

func (s *convergeStore) ClientOp(_ context.Context, id string) (*clientopstore.ClientOp, error) {
	op, ok := s.ops[id]
	if !ok {
		return nil, nil
	}
	return &op, nil
}

// FinishClientOp mirrors db.DB.FinishClientOp's conditional guard so tests verify concurrent-finish safety.
func (s *convergeStore) FinishClientOp(_ context.Context, id, state string, result json.RawMessage) error {
	s.finishCalls++
	if s.beforeFinish != nil {
		s.beforeFinish()
	}
	if s.failFinish != nil {
		return s.failFinish
	}
	op, ok := s.ops[id]
	if !ok {
		return nil
	}
	unfinished := op.State == "pending" || (op.State == "unknown" && op.RecoveredAt != nil && len(op.Result) == 0)
	if !unfinished {
		return nil
	}
	op.State = state
	op.Result = result
	op.RecoveredAt = nil
	s.ops[id] = op
	return nil
}

func (s *convergeStore) MessageModelInput(_ context.Context, _, _, _ string) (devicewire.ModelInputState, error) {
	return s.modelInput, nil
}

func TestConvergeStalePendingOpPersistsTerminalUnknownWithoutEnablingDuplicateRetry(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111101"
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	staleAt := now.Add(-PendingStaleAfter - time.Minute)
	store := &convergeStore{
		ops: map[string]clientopstore.ClientOp{
			id: {
				ID:        id,
				Kind:      "message",
				State:     "pending",
				Target:    devicewire.ClientOpTarget("/api/v1/sessions/m1/s1/messages", ""),
				CreatedAt: staleAt,
				UpdatedAt: staleAt,
			},
		},
	}

	op := store.ops[id]
	raw, err := json.Marshal(ReadView(context.Background(), store, &op, i18n.Default, now))
	if err != nil {
		t.Fatal(err)
	}
	if store.finishCalls != 1 {
		t.Fatalf("finishCalls = %d, want 1", store.finishCalls)
	}
	persisted := store.ops[id]
	if persisted.State != "unknown" || persisted.RecoveredAt != nil {
		t.Fatalf("persisted op = %+v, want state=unknown recovered_at=nil", persisted)
	}

	var got struct {
		State    string `json:"state"`
		Terminal bool   `json:"terminal"`
		Result   struct {
			Status      int    `json:"status"`
			Body        []byte `json:"body"`
			ContentType string `json:"content_type"`
		} `json:"result"`
		ModelInput devicewire.ModelInputState `json:"model_input"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != "unknown" || !got.Terminal {
		t.Fatalf("response = %s, want state=unknown terminal=true", raw)
	}
	if got.Result.Status != http.StatusGatewayTimeout || got.Result.ContentType != "application/json" {
		t.Fatalf("result = %+v, want 504 application/json", got.Result)
	}
	var body struct {
		Code      string `json:"code"`
		Delivered string `json:"delivered"`
	}
	if err := json.Unmarshal(got.Result.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != TimeoutCode || body.Delivered != "unknown" {
		t.Fatalf("result body = %s, want code=%s delivered=unknown", got.Result.Body, TimeoutCode)
	}
	if MessageTypedNothing(got.Result.Status, got.Result.Body) {
		t.Fatal("converged timeout result must never be classified as typed-nothing / safely reopenable")
	}
	if got.ModelInput != devicewire.ModelInputUnconfirmed {
		t.Fatalf("model_input = %q, want unconfirmed", got.ModelInput)
	}
}

func TestConvergeProtectsActiveReopenedAndZeroTimestampPendingOps(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		op   clientopstore.ClientOp
	}{
		{
			name: "fresh in-flight pending",
			op: clientopstore.ClientOp{
				ID:        "11111111-1111-4111-8111-111111111102",
				Kind:      "message",
				State:     "pending",
				CreatedAt: now.Add(-PendingStaleAfter + time.Second),
				UpdatedAt: now.Add(-PendingStaleAfter + time.Second),
			},
		},
		{
			name: "reopened pending uses UpdatedAt rather than old CreatedAt",
			op: clientopstore.ClientOp{
				ID:        "11111111-1111-4111-8111-111111111103",
				Kind:      "message",
				State:     "pending",
				CreatedAt: now.Add(-2 * time.Hour),
				UpdatedAt: now.Add(-10 * time.Second),
			},
		},
		{
			name: "zero timestamps never expire",
			op: clientopstore.ClientOp{
				ID:    "11111111-1111-4111-8111-111111111104",
				Kind:  "message",
				State: "pending",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &convergeStore{ops: map[string]clientopstore.ClientOp{tc.op.ID: tc.op}}
			op := tc.op
			raw, err := json.Marshal(ReadView(context.Background(), store, &op, i18n.Default, now))
			if err != nil {
				t.Fatal(err)
			}
			if store.finishCalls != 0 {
				t.Fatalf("finishCalls = %d, want 0", store.finishCalls)
			}
			var got struct {
				State    string `json:"state"`
				Terminal bool   `json:"terminal"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.State != "pending" || got.Terminal {
				t.Fatalf("response = %s, want state=pending terminal=false", raw)
			}
		})
	}
}

func TestConvergePreservesConcurrentRealCompletion(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111105"
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	staleAt := now.Add(-PendingStaleAfter - time.Minute)
	doneResult := json.RawMessage(`{"status":200,"body":"eyJvayI6dHJ1ZX0="}`)
	store := &convergeStore{
		ops: map[string]clientopstore.ClientOp{
			id: {
				ID:        id,
				Kind:      "message",
				State:     "pending",
				CreatedAt: staleAt,
				UpdatedAt: staleAt,
			},
		},
	}
	store.beforeFinish = func() {
		// Real executor commits "done" right before stale convergence runs FinishClientOp.
		op := store.ops[id]
		op.State = "done"
		op.Result = doneResult
		store.ops[id] = op
	}

	staleCopy := store.ops[id]
	got := Converge(context.Background(), store, &staleCopy, now)
	if got.State != "done" || string(got.Result) != string(doneResult) {
		t.Fatalf("converged op = %+v, want concurrently committed done result", got)
	}
}

func TestIsTerminalAndStaleRecoveredAndTodoSettle(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	recentRec := now.Add(-5 * time.Second)
	oldRec := now.Add(-LateFinish - time.Second)
	staleAt := now.Add(-PendingStaleAfter - time.Minute)
	freshAt := now.Add(-2 * time.Minute)

	t.Run("recently recovered unknown stays non-terminal", func(t *testing.T) {
		op := &clientopstore.ClientOp{State: "unknown", RecoveredAt: &recentRec, CreatedAt: recentRec, UpdatedAt: recentRec}
		if IsTerminal(op, now) {
			t.Fatal("want non-terminal during LateFinish grace")
		}
	})

	t.Run("expired recovered unknown past PendingStaleAfter seals durably", func(t *testing.T) {
		const id = "11111111-1111-4111-8111-111111111106"
		op := clientopstore.ClientOp{ID: id, Kind: "message", State: "unknown", RecoveredAt: &oldRec, CreatedAt: staleAt, UpdatedAt: staleAt}
		store := &convergeStore{ops: map[string]clientopstore.ClientOp{id: op}}
		got := Converge(context.Background(), store, &op, now)
		if store.finishCalls != 1 || got.State != "unknown" || got.RecoveredAt != nil || len(got.Result) == 0 || !IsTerminal(got, now) {
			t.Fatalf("got %+v (finishCalls=%d), want sealed terminal unknown", got, store.finishCalls)
		}
	})

	t.Run("active todo settle stays non-terminal until PendingStaleAfter", func(t *testing.T) {
		freshSettle := &clientopstore.ClientOp{
			State:     "unknown",
			Result:    json.RawMessage(`{"status":200,"body":"e30=","settle":{"manager":"m","ref":"r"}}`),
			CreatedAt: freshAt,
			UpdatedAt: freshAt,
		}
		if IsTerminal(freshSettle, now) {
			t.Fatal("active to-do settlement must stay non-terminal")
		}
		staleSettle := *freshSettle
		staleSettle.CreatedAt = staleAt
		staleSettle.UpdatedAt = staleAt
		if !IsTerminal(&staleSettle, now) {
			t.Fatal("stale to-do settlement past PendingStaleAfter must be terminal")
		}
	})

	t.Run("recorded unknown without settle is terminal without mutating store", func(t *testing.T) {
		const id = "11111111-1111-4111-8111-111111111107"
		op := clientopstore.ClientOp{
			ID:        id,
			Kind:      "message",
			State:     "unknown",
			Result:    json.RawMessage(`{"status":502,"body":"eyJkZWxpdmVyZWQiOiJ1bmtub3duIn0="}`),
			CreatedAt: freshAt,
			UpdatedAt: freshAt,
		}
		store := &convergeStore{ops: map[string]clientopstore.ClientOp{id: op}}
		raw, err := json.Marshal(ReadView(context.Background(), store, &op, i18n.Default, now))
		if err != nil {
			t.Fatal(err)
		}
		if store.finishCalls != 0 {
			t.Fatalf("finishCalls = %d, want 0", store.finishCalls)
		}
		var got struct {
			State    string `json:"state"`
			Terminal bool   `json:"terminal"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.State != "unknown" || !got.Terminal {
			t.Fatalf("response = %s, want state=unknown terminal=true", raw)
		}
	})
}

func TestReadViewStripsReconcileStartAndFallsBackOnStoreError(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	t.Run("strips reconcile_start while keeping other result fields", func(t *testing.T) {
		op := &clientopstore.ClientOp{
			ID:     "11111111-1111-4111-8111-111111111108",
			Kind:   "assistant_start",
			State:  "unknown",
			Result: json.RawMessage(`{"status":502,"body":"e30=","content_type":"application/json","reconcile_start":true}`),
		}
		raw, err := json.Marshal(ReadView(context.Background(), nil, op, i18n.Default, now))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Terminal bool           `json:"terminal"`
			Result   map[string]any `json:"result"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if !got.Terminal {
			t.Fatalf("expected terminal=true, got %s", raw)
		}
		if _, present := got.Result["reconcile_start"]; present {
			t.Fatalf("reconcile_start leaked in response: %s", raw)
		}
		if got.Result["content_type"] != "application/json" {
			t.Fatalf("content_type lost in response: %s", raw)
		}
	})

	t.Run("finish error still returns converged view", func(t *testing.T) {
		const id = "11111111-1111-4111-8111-111111111109"
		staleAt := now.Add(-PendingStaleAfter - time.Minute)
		op := clientopstore.ClientOp{ID: id, Kind: "message", State: "pending", CreatedAt: staleAt, UpdatedAt: staleAt}
		store := &convergeStore{ops: map[string]clientopstore.ClientOp{id: op}, failFinish: errors.New("db unavailable")}
		got := Converge(context.Background(), store, &op, now)
		if got.State != "unknown" || !IsTerminal(got, now) {
			t.Fatalf("got %+v, want fallback converged unknown", got)
		}
	})
}
