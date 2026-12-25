package rolepipeline

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// unreadableOnce is a recovery's delivery store whose task facts cannot be read for the first failures reads.
type unreadableOnce struct {
	*recoveryDeliveryStore
	failures atomic.Int32
}

func (d *unreadableOnce) TaskFactsFor(context.Context) TaskFacts {
	if d.failures.Add(-1) >= 0 {
		return TaskFacts{ReadFailed: true}
	}
	return TaskFacts{}
}

// An owner's retry reads the task, and the handoff it keys then cannot: the retry reports the read and stays pending,
// nothing starts and the stage records no blocked receipt, and the owner's next retry starts the stage.
func TestKeyedRetryStaysPendingWhenTheHandoffCannotReadTheTask(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State, p.Current = assistantwire.RolePipelineNeedsUser, 1
	p.Stages[p.Current].Worktree = false
	store := newTestCASStore(p)
	delivery := &unreadableOnce{recoveryDeliveryStore: &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: store},
		confirmed: make(chan struct{}, 1)}}
	delivery.failures.Store(1)
	var starts atomic.Int32
	var mu sync.Mutex
	var receipts []assistantwire.RolePipelineReceipt
	manager := &managerHostAdapter{
		OnFn:       func(context.Context) bool { return true },
		LangFn:     func(context.Context) string { return "en" },
		LogfFn:     t.Logf,
		TitleFn:    func(string) string { return "Test" },
		NotesFn:    func(string) string { return "" },
		DeliveryFn: func(string) DeliveryHost { return delivery },
		UnknownFn:  func(error) bool { return false },
		// Receipts are applied and saved, so a blocked stage would make the pending recovery stale, as in production.
		ApplyReceiptFn: func(_ context.Context, _ string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
			mu.Lock()
			receipts = append(receipts, in)
			mu.Unlock()
			return ApplyReceipt(store.load, store.save, in, expected, now)
		},
		StartWorkerFn: func(context.Context, string, assistantwire.ResolvedLaunchWire, any, any, string, string, proto.StartIdempotencyKey) (proto.Session, error) {
			starts.Add(1)
			return proto.Session{SessionID: "new", MachineID: "box", Agent: "codex"}, nil
		},
	}
	host := &routeHostAdapter{
		LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
		SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return store.save(doc, rev, at)
		},
		LangFn:      func(context.Context) string { return "en" },
		TaskFactsFn: func(context.Context, string) TaskFacts { return TaskFacts{} }, // recovery's own read passes
		RedispatchKeyedFn: func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
			ss, bound := StageSessionFor(doc, doc.Current)
			h := &dispatchTestHost{ManagerHost: manager, active: bound, agent: "codex", session: string(ss.SessionID),
				resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: "/work", Capability: "workspace"}}
			if err := RedispatchStageWithKey(ctx, h, id, doc, key, at); err != nil {
				return err
			}
			select {
			case <-delivery.confirmed:
				return nil
			case <-time.After(3 * time.Second):
				return errors.New("delivery confirmation timed out")
			}
		},
	}
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "retry"}
	if _, _, err := Recover(ctx, host, "t1", in, now); !errors.Is(err, ErrTaskFactsUnavailable) {
		t.Fatalf("retry while the handoff cannot read the task: %v", err)
	}
	mid, _ := store.load()
	i := findRecoveryOp(mid, "retry")
	mu.Lock()
	blocked := len(receipts)
	mu.Unlock()
	if i < 0 || !mid.RecoveryOps[i].Pending || mid.RecoveryOps[i].Stale || starts.Load() != 0 || blocked != 0 {
		t.Fatalf("after the unreadable handoff: op %d %+v, starts %d, receipts %d", i, mid.RecoveryOps, starts.Load(), blocked)
	}
	final, _, err := Recover(ctx, host, "t1", in, now.Add(time.Minute))
	if err != nil || starts.Load() != 1 || HasPendingRecovery(final) {
		t.Fatalf("the owner's next retry: err %v, starts %d, pending %v", err, starts.Load(), final != nil && HasPendingRecovery(final))
	}
}
