package startflow

import (
	"cmp"
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
)

type taskSpaceKey struct{}

type reopenWorktreeWorkspaceKey struct{}

type Space struct {
	task, id, label string
	adopted         bool
	mu              sync.Mutex
	got             string
}

func (p *SessionStartParams) WorkspaceContext(ctx context.Context) (context.Context, *Space) {
	ctx, space := WithSpace(ctx, p.TaskID, p.WorkspaceID, p.WorkspaceLabel)
	if p.ReopenWorktreeWorkspace && space == nil {
		ctx = context.WithValue(ctx, reopenWorktreeWorkspaceKey{}, true)
	}
	return ctx, space
}

func (ts *Space) Context(ctx context.Context) context.Context {
	if ts == nil {
		return ctx
	}
	return context.WithValue(ctx, taskSpaceKey{}, ts)
}

func WithSpace(ctx context.Context, task, id, label string) (context.Context, *Space) {
	if task == "" {
		return ctx, nil
	}
	ts := &Space{task: task, id: id, label: label}
	return ts.Context(ctx), ts
}

func SpaceFrom(ctx context.Context) *Space {
	ts, _ := ctx.Value(taskSpaceKey{}).(*Space)
	return ts
}

func Reopen(ctx context.Context) bool { return ctx.Value(reopenWorktreeWorkspaceKey{}) == true }

func (ts *Space) Opened(workspace string) {
	if ts == nil || workspace == "" {
		return
	}
	ts.mu.Lock()
	ts.got = workspace
	ts.mu.Unlock()
}

func (ts *Space) Reply() *inputwire.StartWorkspace {
	if ts == nil {
		return nil
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.got == "" {
		return nil
	}
	return &inputwire.StartWorkspace{Task: ts.task, Workspace: ts.got, Label: ts.label}
}

func (ts *Space) TaskID() assistantwire.TaskID { return assistantwire.TaskID(ts.task) }

func (ts *Space) Current() string {
	if ts == nil {
		return ""
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return cmp.Or(ts.got, ts.id)
}

func (s *Space) Label() string { return s.label }

func (s *Space) ID() string { return s.id }

func (s *Space) SetLabel(label string) { s.label = label }

func (s *Space) Adopt() {
	if s != nil {
		s.adopted = true
	}
}

func (s *Space) Adopted() bool { return s.adopted }
