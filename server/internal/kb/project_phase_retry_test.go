package kb

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// The model flips only the next disk admission's deadline. The parent itself
// stays healthy, reproducing an expired phase without waiting on a real timer.
type phaseDeadlineContext struct {
	context.Context
	expired atomic.Bool
}

func (c *phaseDeadlineContext) Deadline() (time.Time, bool) {
	if c.expired.Load() {
		return time.Now().Add(-time.Second), true
	}
	return c.Context.Deadline()
}

type phaseDeadlineModel struct{ parent *phaseDeadlineContext }

func (m phaseDeadlineModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	m.parent.expired.Store(true)
	return json.Unmarshal([]byte(`{"summary":"Synthetic summary"}`), out)
}

func TestProjectDiskDeadlineDoesNotChargeModelBackoff(t *testing.T) {
	e := testEngine(t, nil)
	parent := &phaseDeadlineContext{Context: t.Context()}
	e.Model = phaseDeadlineModel{parent}
	if err := e.Store.PutProject(&Project{Slug: "garden", Name: "Garden", Dirty: true, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	admission, err := heavydisk.New(filepath.Join(e.Store.Dir, heavydisk.FileName)).Begin(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer admission.End()
	ctx := heavydisk.WithPhases(parent, admission)
	if _, err := e.RefreshProjectsWithError(ctx, 1); !errors.Is(err, heavydisk.ErrPhase) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("disk deadline = %v", err)
	}
	if parent.Err() != nil || e.retries().projects.len() != 0 {
		t.Fatal("disk admission timeout charged a model failure")
	}
	p, _ := e.Store.Project("garden")
	if !p.Dirty || e.Store.Summary(KindProject, "garden") != "" {
		t.Fatal("expired disk phase published a result")
	}
}

func TestProjectModelDeadlineStillChargesModelBackoff(t *testing.T) {
	e := testEngine(t, &failingModel{err: context.DeadlineExceeded})
	if err := e.Store.PutProject(&Project{Slug: "garden", Name: "Garden", Dirty: true, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.RefreshProjectsWithError(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if e.retries().projects.len() != 1 {
		t.Fatal("model deadline lost its retry backoff")
	}
}
