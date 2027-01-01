//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

type diskBlockingModel struct {
	started chan context.Context
	release chan struct{}
}

func (m diskBlockingModel) JSONMax(ctx context.Context, _, _ string, _ int, out any) error {
	select {
	case m.started <- ctx:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-m.release:
		return json.Unmarshal([]byte(`{"summary":"Synthetic project summary","one_line":"Synthetic overview"}`), out)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func waitDiskSignal[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the synthetic worker")
		var zero T
		return zero
	}
}

func TestProjectModelWaitReleasesDiskAndValidatesWriteback(t *testing.T) {
	for _, scenario := range []string{"success", "concurrent edit", "host takes lock"} {
		t.Run(scenario, func(t *testing.T) {
			c, e, log, tool := heavyDiskFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			m := diskBlockingModel{make(chan context.Context, 1), make(chan struct{})}
			e.Model, e.ModelFor = m, nil
			if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Dirty: true}); err != nil {
				t.Fatal(err)
			}
			scans := &kbProjectScans{links: time.Now()}
			ended := make(chan struct{})
			go func() { defer close(ended); c.kbProjectUpkeep(ctx, e, scans) }()
			modelCtx := waitDiskSignal(t, m.started)
			if deadline, ok := modelCtx.Deadline(); !ok || time.Until(deadline) > 6*time.Minute {
				t.Fatal("project model has no bounded deadline")
			}
			// A separate flock descriptor must succeed before the model is released.
			tool.lock()
			if scenario == "concurrent edit" {
				p, _ := e.Store.Project("garden")
				p.Goal = "A newer owner goal"
				if err := e.Store.PutProject(p); err != nil {
					t.Fatal(err)
				}
			}
			if scenario != "host takes lock" {
				tool.unlock()
			}
			close(m.release)
			waitDiskSignal(t, ended)
			p, _ := e.Store.Project("garden")
			summary := e.Store.Summary(kb.KindProject, "garden")
			if scenario == "success" {
				if p.Dirty || !strings.Contains(summary, "Synthetic project summary") {
					t.Fatalf("successful writeback: dirty=%v summary=%q", p.Dirty, summary)
				}
			} else if !p.Dirty || summary != "" {
				t.Fatalf("stale or deferred result was published: dirty=%v summary=%q", p.Dirty, summary)
			}
			if scenario == "concurrent edit" && p.Goal != "A newer owner goal" {
				t.Fatal("concurrent edit was overwritten")
			}
			if scenario == "host takes lock" {
				if log.count("step=project_scan action=yield reason=lock_held") != 1 {
					t.Fatal("project contention did not log its yield")
				}
				tool.unlock()
				if !scans.due(time.Now()) {
					t.Fatal("deferred publication consumed the scan cadence")
				}
				c.kbProjectUpkeep(ctx, e, scans)
				p, _ = e.Store.Project("garden")
				if p.Dirty {
					t.Fatal("host deferral poisoned the project retry state")
				}
			}
			tool.lock()
			tool.unlock()
		})
	}
}

func TestProjectModelCancellationLeavesDiskFreeAndProjectDirty(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			c, e, _, tool := heavyDiskFixture(t)
			ctx := newStopCtx(t.Context())
			defer ctx.stop(context.Canceled)
			m := diskBlockingModel{make(chan context.Context, 1), make(chan struct{})}
			e.Model, e.ModelFor = m, nil
			if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Dirty: true}); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				c.kbProjectUpkeep(ctx, e, &kbProjectScans{links: time.Now()})
			}()
			modelCtx := waitDiskSignal(t, m.started)
			tool.lock()
			ctx.stop(cause)
			waitDiskSignal(t, ended)
			if !errors.Is(modelCtx.Err(), cause) {
				t.Fatalf("model cancellation = %v, want %v", modelCtx.Err(), cause)
			}
			tool.unlock()
			tool.lock()
			tool.unlock()
			p, _ := e.Store.Project("garden")
			if !p.Dirty || e.Store.Summary(kb.KindProject, "garden") != "" {
				t.Fatal("canceled model published a result")
			}
		})
	}
}

func TestCompressionModelWaitReleasesDiskAndPreservesNewMessages(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	at := time.Now().Add(-time.Hour).Truncate(time.Minute)
	src := ConnectorSource{id: "example", connector: "example"}
	chat := kb.SourceChat{ID: "garden", Name: "Garden", Kind: "pr"}
	ingest := func(id string, at time.Time) {
		t.Helper()
		if _, err := e.Ingest(ctx, src, chat, []kb.SourceMessage{{ID: id, SenderID: "example", SenderName: "Example", Type: "TEXT", Text: "Synthetic project update", At: at}}); err != nil {
			t.Fatal(err)
		}
	}
	ingest("first", at)
	started, release := make(chan context.Context, 1), make(chan struct{})
	if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(ctx context.Context, _ prompts.KBCompressInput) (kbwire.ChatDigest, error) {
		started <- ctx
		select {
		case <-release:
			return kbwire.ChatDigest{Summary: "Synthetic chat summary"}, nil
		case <-ctx.Done():
			return kbwire.ChatDigest{}, ctx.Err()
		}
	})); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { defer close(ended); c.kbCompressionLane(ctx, e, &kbCompressionScans{}) }()
	modelCtx := waitDiskSignal(t, started)
	if deadline, ok := modelCtx.Deadline(); !ok || time.Until(deadline) > 3*time.Minute {
		t.Fatal("compressor has no bounded deadline")
	}
	tool.lock()
	ingest("second", at.Add(time.Minute))
	tool.unlock()
	close(release)
	waitDiskSignal(t, ended)
	current, _ := e.Store.Chat(kb.ChatID("example", "garden"))
	if current.Pending == 0 || !current.CoveredUntil.IsZero() {
		t.Fatalf("concurrent messages lost: pending=%d covered=%v", current.Pending, current.CoveredUntil)
	}
	if !strings.Contains(e.Store.Summary(kb.KindChat, current.ID), "Synthetic chat summary") {
		t.Fatal("compression result was not committed")
	}
	tool.lock()
	tool.unlock()
}

func TestProjectIndexCallbackRunsAfterDiskRelease(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := diskBlockingModel{make(chan context.Context, 1), make(chan struct{})}
	close(m.release)
	e.Model, e.ModelFor = m, nil
	if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Dirty: true}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	e.IndexContext = nil
	e.Index = func(_, _, _ string, _ kb.Tagging, _ string, _ time.Time) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		c.kbProjectUpkeep(ctx, e, &kbProjectScans{links: time.Now()})
	}()
	waitDiskSignal(t, started)
	tool.lock()
	tool.unlock()
	close(release)
	waitDiskSignal(t, ended)
}

func TestMixedMaintenanceAdmissionDoesNotHoldDiskForCallbacks(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	called := false
	if !c.admittedDiskStep(t.Context(), e, kbHeavyRecPrune, false, func() {
		called = true
		tool.lock()
		tool.unlock()
	}) || !called {
		t.Fatal("mixed maintenance did not run")
	}
	tool.lock()
	if c.admittedDiskStep(t.Context(), e, kbHeavyPrune, false, func() {
		t.Error("host exclusion did not defer maintenance admission")
	}) {
		t.Fatal("maintenance started while the host held the disk")
	}
	tool.unlock()
}

type diskBusyHost struct {
	Host
	started chan context.Context
}

func (h diskBusyHost) OpenTodoProjects(ctx context.Context) ([]string, error) {
	h.started <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestProjectBusyQueryDoesNotHoldDiskAndReceivesCancellation(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	e.Model = nil
	h := diskBusyHost{Host: c.host, started: make(chan context.Context, 1)}
	c.host = h
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan struct{})
	scans := &kbProjectScans{links: time.Now()}
	go func() {
		defer close(ended)
		c.kbProjectUpkeep(ctx, e, scans)
	}()
	queryCtx := waitDiskSignal(t, h.started)
	if deadline, ok := queryCtx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
		t.Fatal("project busy query has no bounded deadline")
	}
	tool.lock()
	cancel()
	waitDiskSignal(t, ended)
	if !errors.Is(queryCtx.Err(), context.Canceled) {
		t.Fatalf("project busy query cancellation = %v", queryCtx.Err())
	}
	if !scans.due(time.Now()) {
		t.Fatal("canceled busy query consumed the scan cadence")
	}
	tool.unlock()
}

func TestCompressionIndexCallbacksReleaseDiskAndPropagateCancellation(t *testing.T) {
	for _, kind := range []string{kb.KindPerson, kb.KindChat} {
		t.Run(kind, func(t *testing.T) {
			c, e, _, tool := heavyDiskFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			archiveDiskGroup(t, ctx, e)
			if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(context.Context, prompts.KBCompressInput) (kbwire.ChatDigest, error) {
				return kbwire.ChatDigest{Summary: "Synthetic summary", People: []kbwire.ChatPersonNote{{Name: "Example", Note: "A new synthetic note"}}}, nil
			})); err != nil {
				t.Fatal(err)
			}
			started := make(chan context.Context, 1)
			e.Index = func(_, _, _ string, _ kb.Tagging, _ string, _ time.Time) {
				t.Error("compression used the uncancelable index callback")
			}
			e.IndexContext = func(indexCtx context.Context, indexedKind, _, _ string, _ kb.Tagging, _ string, _ time.Time) {
				if indexedKind != kind {
					return
				}
				started <- indexCtx
				<-indexCtx.Done()
			}
			ended := make(chan struct{})
			go func() { defer close(ended); c.kbCompressionLane(ctx, e, &kbCompressionScans{}) }()
			indexCtx := waitDiskSignal(t, started)
			if got, ok := indexCtx.Deadline(); ok {
				t.Fatalf("index callback inherited a disk-phase deadline: %v", got)
			}
			tool.lock() // Independent nonblocking flock while the callback is still blocked.
			cancel()
			waitDiskSignal(t, ended)
			if !errors.Is(indexCtx.Err(), context.Canceled) {
				t.Fatalf("index cancellation = %v", indexCtx.Err())
			}
			tool.unlock()
			person, ok := e.Store.Person(kb.PersonID("example", "example"))
			if !ok || person.Note != "A new synthetic note" {
				t.Fatalf("person note was not committed: %+v", person)
			}
		})
	}
}

func TestCompressionHostContentionLogsYieldAndKeepsWorkDue(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	ctx := t.Context()
	archiveDiskGroup(t, ctx, e)
	started, release := make(chan struct{}, 1), make(chan struct{})
	if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(ctx context.Context, _ prompts.KBCompressInput) (kbwire.ChatDigest, error) {
		started <- struct{}{}
		select {
		case <-release:
			return kbwire.ChatDigest{Summary: "Synthetic summary"}, nil
		case <-ctx.Done():
			return kbwire.ChatDigest{}, ctx.Err()
		}
	})); err != nil {
		t.Fatal(err)
	}
	scans := &kbCompressionScans{}
	ended := make(chan struct{})
	go func() { defer close(ended); c.kbCompressionLane(ctx, e, scans) }()
	waitDiskSignal(t, started)
	tool.lock()
	close(release)
	waitDiskSignal(t, ended)
	if !scans.due(time.Now()) || log.count("step=archive_scan action=yield reason=lock_held") != 1 {
		t.Fatal("host contention did not remain due with a yield log")
	}
	chat, _ := e.Store.Chat(kb.ChatID("example", "garden"))
	if chat.Pending != 1 || chat.CompressFailures != 0 || !chat.CompressRetryAt.IsZero() {
		t.Fatalf("host deferral changed pending or backoff: %+v", chat)
	}
	tool.unlock()
	c.kbCompressionLane(ctx, e, scans)
	chat, _ = e.Store.Chat(chat.ID)
	if chat.Pending != 0 || chat.CompressFailures != 0 || !chat.CompressRetryAt.IsZero() || e.Store.Summary(kb.KindChat, chat.ID) == "" {
		t.Fatalf("unlocked compression did not recover: %+v", chat)
	}
}

// A plain group is opt-in. Select it explicitly so these publication tests
// exercise a real pending chat rather than silently ingesting zero messages.
func archiveDiskGroup(t *testing.T, ctx context.Context, e *kb.Engine) {
	t.Helper()
	selection := kb.Defaults()
	group := selection.Messages.Rules[kb.RuleGroup]
	group.On = true
	selection.Messages.Rules[kb.RuleGroup] = group
	e.Selection = func() *kb.Selection { return &selection }
	src := ConnectorSource{id: "example", connector: "example"}
	if n, err := e.Ingest(ctx, src, kb.SourceChat{ID: "garden", Name: "Garden", Kind: "group"}, []kb.SourceMessage{{
		ID: "first", SenderID: "example", SenderName: "Example", Type: "TEXT", Text: "Synthetic update", At: time.Now().Add(-time.Hour),
	}}); err != nil || n != 1 {
		t.Fatalf("selected group ingest: messages=%d error=%v", n, err)
	}
	due := e.DueForCompression(time.Now())
	if len(due) != 1 || due[0].ID != kb.ChatID("example", "garden") || due[0].Pending != 1 {
		t.Fatalf("selected group is not pending compression: %+v", due)
	}
}

// The clock can expire before a parent's cancellation callback is scheduled.
type diskPhaseClockContext struct {
	context.Context
	expired atomic.Bool
}

func (c *diskPhaseClockContext) Deadline() (time.Time, bool) {
	if c.expired.Load() {
		return time.Now().Add(-time.Second), true
	}
	return c.Context.Deadline()
}

func TestCompressionDiskPhaseFailureStopsFurtherModels(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	ctx := &diskPhaseClockContext{Context: t.Context()}
	archiveDiskGroup(t, ctx, e)
	if n, err := e.Ingest(ctx, ConnectorSource{id: "example", connector: "example"},
		kb.SourceChat{ID: "second", Name: "Second", Kind: "group"}, []kb.SourceMessage{{
			ID: "first", SenderID: "example", SenderName: "Example", Type: "TEXT", Text: "Another synthetic update", At: time.Now().Add(-time.Hour),
		}}); n != 1 || err != nil {
		t.Fatalf("second chat ingest: %d, %v", n, err)
	}
	calls := 0
	if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(context.Context, prompts.KBCompressInput) (kbwire.ChatDigest, error) {
		calls++
		ctx.expired.Store(true)
		return kbwire.ChatDigest{Summary: "Synthetic summary"}, nil
	})); err != nil {
		t.Fatal(err)
	}
	scans := &kbCompressionScans{}
	c.kbCompressionLane(ctx, e, scans)
	if calls != 1 || !scans.due(time.Now()) || ctx.Err() != nil {
		t.Fatalf("phase failure continued models or consumed cadence: calls=%d more=%v err=%v", calls, scans.more, ctx.Err())
	}
	if log.count("step=archive_scan_phase action=yield reason=phase_timeout") != 1 {
		t.Fatal("phase deadline did not emit its diagnostic")
	}
	for _, id := range []string{"garden", "second"} {
		chat, _ := e.Store.Chat(kb.ChatID("example", id))
		if chat.Pending != 1 || chat.CompressFailures != 0 || !chat.CompressRetryAt.IsZero() {
			t.Fatalf("phase failure changed pending work: %+v", chat)
		}
	}
	tool.lock()
	tool.unlock()
}

func TestScanPhaseFailuresAreLoggedDeduplicatedAndPaced(t *testing.T) {
	c, _, log, _ := heavyDiskFixture(t)
	for _, step := range []string{kbHeavyScan, kbHeavyProjects} {
		for range 2 {
			err := errors.Join(heavydisk.ErrPhase, context.DeadlineExceeded)
			if c.diskRetryImmediately(t.Context(), step, err) {
				t.Fatal("failed full scan requested immediate retry")
			}
		}
		if log.count("step="+step+"_phase action=yield reason=phase_timeout") != 1 {
			t.Fatal("repeated scan failure was silent or not deduplicated")
		}
	}
}

func TestStartupIndexCallbackReleasesDiskAndRechecksNextStep(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	if err := e.Store.PutChat(&kb.Chat{ID: "notice", Kind: "bot"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{Slug: "notice", Name: "Notice", Status: "active", Chats: []string{"notice"}}); err != nil {
		t.Fatal(err)
	}
	c.kb.passed, c.kb.startupStep = false, 1
	started, release := make(chan struct{}), make(chan struct{})
	e.Index = func(_, _, _ string, _ kb.Tagging, _ string, _ time.Time) {
		close(started)
		<-release
	}
	ended := make(chan struct{})
	go func() { defer close(ended); c.kbStartupPasses(t.Context(), e) }()
	waitDiskSignal(t, started)
	tool.lock()
	close(release)
	waitDiskSignal(t, ended)
	if c.kb.startupStep != 2 || c.kb.passed {
		t.Fatalf("startup skipped per-step host admission: step=%d passed=%v", c.kb.startupStep, c.kb.passed)
	}
	tool.unlock()
	c.kbStartupPasses(t.Context(), e)
	if !c.kb.passed {
		t.Fatal("startup did not resume after host release")
	}
}

func TestCompressionIndexWaitDoesNotBlockIngestion(t *testing.T) {
	c, e, _, tool := heavyDiskFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	archiveDiskGroup(t, ctx, e)
	if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(context.Context, prompts.KBCompressInput) (kbwire.ChatDigest, error) {
		return kbwire.ChatDigest{Summary: "Synthetic summary"}, nil
	})); err != nil {
		t.Fatal(err)
	}
	started := make(chan context.Context, 1)
	// Live ingestion has its own legacy mirror; this test blocks compression's
	// context-aware mirror while preserving the strict callback test above.
	e.Index = func(_, _, _ string, _ kb.Tagging, _ string, _ time.Time) {}
	e.IndexContext = func(indexCtx context.Context, kind, _, _ string, _ kb.Tagging, _ string, _ time.Time) {
		if kind == kb.KindChat {
			started <- indexCtx
			<-indexCtx.Done()
		}
	}
	ended := make(chan struct{})
	go func() { defer close(ended); c.kbCompressionLane(ctx, e, &kbCompressionScans{}) }()
	waitDiskSignal(t, started)
	tool.lock()
	tool.unlock()
	ingested := make(chan error, 1)
	go func() {
		_, err := e.Ingest(ctx, ConnectorSource{id: "example", connector: "example"},
			kb.SourceChat{ID: "garden", Name: "Garden", Kind: "group"}, []kb.SourceMessage{{
				ID: "second", SenderID: "example", SenderName: "Example", Type: "TEXT", Text: "New synthetic update", At: time.Now(),
			}})
		ingested <- err
	}()
	if err := waitDiskSignal(t, ingested); err != nil {
		t.Fatal(err)
	}
	chat, _ := e.Store.Chat(kb.ChatID("example", "garden"))
	if chat.Pending != 1 {
		t.Fatalf("live message lost while mirror blocked: %+v", chat)
	}
	cancel()
	waitDiskSignal(t, ended)
}

// Probe deadline consultation without waiting on a wall-clock phase timer.
// A pure local startup pass must use caller cancellation, not create a phase.
type startupDeadlineProbe struct {
	context.Context
	queries atomic.Int32
}

func (c *startupDeadlineProbe) Deadline() (time.Time, bool) {
	c.queries.Add(1)
	return time.Now().Add(-time.Second), true
}

func TestLocalStartupPassesPreserveCallerContextAndAdvance(t *testing.T) {
	for _, step := range []int{0, 2, 3, 4, 6} {
		t.Run(fmt.Sprintf("step_%d", step), func(t *testing.T) {
			c, e, _, tool := heavyDiskFixture(t)
			ctx := &startupDeadlineProbe{Context: t.Context()}
			c.kb.passed, c.kb.startupStep = false, step
			c.kbStartupPasses(ctx, e)
			if !c.kb.passed || c.kb.startupStep != 7 || ctx.Err() != nil {
				t.Fatalf("local startup stalled: step=%d passed=%v caller=%v", c.kb.startupStep, c.kb.passed, ctx.Err())
			}
			if ctx.queries.Load() != 0 {
				t.Fatal("local startup introduced a phase deadline instead of preserving caller cancellation")
			}
			tool.lock()
			tool.unlock()
		})
	}
}
