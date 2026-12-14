package reworkescalation

import "context"

// FuncHost is a Host assembled from function values, so the assistant root can wire the executor at the rework call
// site with closures over its existing Service methods without adding a root-package adapter file or method. A nil
// function behaves as an unsupported capability (ok=false / no-op), letting the caller supply only what the path has.
type FuncHost struct {
	Dispatch func(ctx context.Context, todoID string) (tier, launcher, model, effort string, candidate, of int, levels []string, ok bool)
	Continue func(ctx context.Context, todoID, machine, launcher, model, effort, tier, prompt, action string, nextIndex, round int) error
	Emit     func(ctx context.Context, detail map[string]any)
	ToOwner  func(ctx context.Context, todoID, reason string) error
}

func (f FuncHost) ReworkDispatch(ctx context.Context, todoID string) (string, string, string, string, int, int, []string, bool) {
	if f.Dispatch == nil {
		return "", "", "", "", 0, 0, nil, false
	}
	return f.Dispatch(ctx, todoID)
}

func (f FuncHost) ReworkContinuation(ctx context.Context, todoID, machine, launcher, model, effort, tier, prompt, action string, nextIndex, round int) error {
	if f.Continue == nil {
		return nil
	}
	return f.Continue(ctx, todoID, machine, launcher, model, effort, tier, prompt, action, nextIndex, round)
}

func (f FuncHost) ReworkEmit(ctx context.Context, detail map[string]any) {
	if f.Emit != nil {
		f.Emit(ctx, detail)
	}
}

func (f FuncHost) ReworkHandToOwner(ctx context.Context, todoID, reason string) error {
	if f.ToOwner == nil {
		return nil
	}
	return f.ToOwner(ctx, todoID, reason)
}
