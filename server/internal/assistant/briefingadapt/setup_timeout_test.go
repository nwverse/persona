package briefingadapt

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

type setupTimeoutTasks struct {
	*fakeTasks
	setupFn func(ctx context.Context) *modapi.BriefSetup
}

func (f *setupTimeoutTasks) SetupFor(ctx context.Context, _ time.Time, _ *time.Location, _, _ string) *modapi.BriefSetup {
	if f.setupFn != nil {
		return f.setupFn(ctx)
	}
	return f.fakeTasks.setup
}

func TestPrepareSetupTimeoutDegradesWithoutCancelingBriefing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFakeHost(t)
		h.tasks.fleetReady = true

		var (
			setupDeadline time.Time
			hasDeadline   bool
			setupCtxErr   error
			prepareCtxErr error
			prepareCalled bool
		)
		r := newRunner(h)
		r.resolve = func(context.Context) Call {
			return func(ctx context.Context, _ json.RawMessage, out any) error {
				prepareCalled = true
				prepareCtxErr = ctx.Err()
				return json.Unmarshal([]byte(`{"quiet":false,"checkpoint":true}`), out)
			}
		}
		r.tasks = &setupTimeoutTasks{
			fakeTasks: h.tasks,
			setupFn: func(ctx context.Context) *modapi.BriefSetup {
				setupDeadline, hasDeadline = ctx.Deadline()
				<-ctx.Done()
				setupCtxErr = ctx.Err()
				// Even if an implementation returns a partial block after expiry, Prepare must degrade to nil.
				return &modapi.BriefSetup{
					Week:        "2026-W52",
					Suggestions: []modapi.BriefSetupSuggestion{{ID: "delegate", Text: "partial"}},
				}
			},
		}

		parentCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		now := time.Now().UTC()
		task := modapi.BriefTaskInfo{ID: "morning", Label: "Morning", Facts: true}

		_, skipped, prepared := r.Prepare(parentCtx, task, now, nil)
		if skipped || !prepared {
			t.Fatalf("Prepare() = (skipped=%v, prepared=%v), want (false, true)", skipped, prepared)
		}
		if !hasDeadline {
			t.Fatal("SetupFor received a context without a deadline")
		}
		if got := setupDeadline.Sub(now); got < setupTimeout-time.Second || got > setupTimeout+time.Second {
			t.Fatalf("SetupFor timeout = %v, want ~%v", got, setupTimeout)
		}
		if setupCtxErr != context.DeadlineExceeded {
			t.Fatalf("SetupFor ctx.Err() = %v, want context.DeadlineExceeded", setupCtxErr)
		}
		if parentCtx.Err() != nil {
			t.Fatalf("parent ctx was canceled after SetupFor timeout: %v", parentCtx.Err())
		}
		if !prepareCalled || prepareCtxErr != nil {
			t.Fatalf("call.prepare called=%v ctxErr=%v, want true and nil", prepareCalled, prepareCtxErr)
		}
		run := r.ofTask(task.ID)
		if run == nil || run.Facts == nil {
			t.Fatal("briefing run was not recorded after SetupFor timeout")
		}
		if run.Facts.Setup != nil {
			t.Fatalf("run.Facts.Setup = %+v, want nil on timeout degradation", run.Facts.Setup)
		}
	})
}

func TestPrepareKeepsSetupWhenCompletedWithinBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFakeHost(t)
		h.tasks.fleetReady = true
		want := &modapi.BriefSetup{
			Week:        "2026-W52",
			Suggestions: []modapi.BriefSetupSuggestion{{ID: "delegate", Count: 4, Text: "Enable delegate"}},
		}
		h.tasks.setup = want

		r := newRunner(h)
		r.resolve = func(context.Context) Call {
			return func(_ context.Context, _ json.RawMessage, out any) error {
				return json.Unmarshal([]byte(`{"quiet":false,"checkpoint":true}`), out)
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		now := time.Now().UTC()
		task := modapi.BriefTaskInfo{ID: "morning", Label: "Morning", Facts: true}

		_, skipped, prepared := r.Prepare(ctx, task, now, nil)
		if skipped || !prepared {
			t.Fatalf("Prepare() = (skipped=%v, prepared=%v), want (false, true)", skipped, prepared)
		}
		run := r.ofTask(task.ID)
		if run == nil || run.Facts == nil || run.Facts.Setup != want {
			t.Fatalf("run.Facts.Setup = %+v, want %+v", run.Facts.Setup, want)
		}
	})
}
