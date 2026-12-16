package dispatchcontrol

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func StartSnapshot(ctx context.Context, store any, c Config, todo, plan, kind string, locked bool, expected *db.TodoRun, read func(context.Context, string) (*db.TodoRun, error), profile func(context.Context) (*assistantwire.ModelProfile, error)) (Snapshot, error) {
	material, err := visual.ReadDecisionSnapshot(ctx, store, todo)
	if err != nil || material.Todo() == nil || material.Todo().DoneAt != nil || material.Revision() == "" || len(c.Projects) > 0 && !slices.Contains(c.Projects, material.Todo().Project) {
		return Snapshot{}, ErrRejected
	}
	run, err := read(ctx, todo)
	if err != nil || run == nil || expected == nil || *run != *expected {
		return Snapshot{}, ErrRejected
	}
	attempt := runID(*run)
	p, err := profile(ctx)
	return Initial(Snapshot{Todo: todo, Revision: Digest(plan, attempt, material.Revision(), kind), Requirements: material.Revision(), Attempt: attempt, Policy: "v1", Phase: "initial", Kind: kind, Signal: "none", Locked: locked || kind == "unknown" || kind == "research"}, c, p, err), nil
}

func runID(run db.TodoRun) string { return fmt.Sprintf("%d.%d", run.ReopenEpoch, run.RunEpoch) }

// RequestTarget reads only outbound arguments. Never trust a session's reported model.
func RequestTarget(ctx context.Context, store any, params map[string]any) *Receipt {
	st, ok := store.(SettingStore)
	if !ok || ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var cfg struct {
		Enabled bool `json:"usage_task_outcomes"`
	}
	if found, err := st.Setting(ctx, settings.ProfileKey, &cfg); err != nil || !found || !cfg.Enabled || ctx.Err() != nil {
		return nil
	}
	model, _ := params["model"].(string)
	effort, _ := params["effort"].(string)
	return &Receipt{Model: model, Effort: effort}
}

type bindingStore interface {
	ReadTodoRun(context.Context, string) (db.TodoRun, error)
	AddDispatchBinding(context.Context, string, db.TodoRun, db.WorkEvent) error
}

func RecordStart(ctx context.Context, store any, todo, mid, sid, op, key string, run *db.TodoRun, want *Receipt) error {
	if run == nil || op == "" || want == nil {
		return nil
	}
	if key == "" {
		key = Digest("start", todo, op)
	}
	return record(ctx, store, todo, mid, sid, key, runID(*run), "start", *run, want)
}

// RecordReplacement is reached only by the quality ladder's second next step.
// Owner handoffs, unknown delivery, and stale predecessor sessions supply no evidence.
func RecordReplacement(ctx context.Context, store any, todo, operation string, h *assistantwire.TodoContextHandoff, want *Receipt) error {
	st, ok := store.(bindingStore)
	if !ok || want == nil || h == nil || h.DeliveryStatus != "accepted" || h.ID == "" || operation == "" || string(h.OperationID) != operation || string(h.TodoID) != todo || h.SourceSession == "" || h.SourceSession == h.TargetSession && h.SourceMachine == h.TargetMachine {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	run, err := st.ReadTodoRun(ctx, todo)
	if err != nil {
		return err
	}
	key := Digest("quality_next", todo, operation)
	return record(ctx, store, todo, string(h.TargetMachine), string(h.TargetSession), key, Digest("attempt", todo, string(h.ID)), "quality_next", run, want)
}

func record(ctx context.Context, store any, todo, mid, sid, key, attempt, kind string, run db.TodoRun, want *Receipt) error {
	st, ok := store.(bindingStore)
	if !ok || ctx.Err() != nil || todo == "" || mid == "" || sid == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	detail := bindingDetail(todo, attempt, key, Receipt{Model: want.Model, Effort: want.Effort})
	detail["action_kind"] = kind
	return st.AddDispatchBinding(ctx, todo, run, db.WorkEvent{MachineID: mid, SessionID: sid, Kind: "dispatch_binding", Detail: detail})
}
