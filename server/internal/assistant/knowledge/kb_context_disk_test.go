//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package knowledge

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

type diskContextKey struct{}

type diskContextBackend struct {
	kb.NoopContextBackend
	started chan context.Context
	first   atomic.Bool
}

type expiringFinishScanHost struct {
	Host
	clock *diskPhaseClockContext
	calls int
}

func (h *expiringFinishScanHost) OpenTodoProjects(context.Context) ([]string, error) {
	h.calls++
	if h.calls == 1 {
		h.clock.expired.Store(true)
	}
	return nil, nil
}

func TestProjectFinishingPhaseTimeoutRespectsScanCadence(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	e.Model = nil
	old := time.Now().Add(-5 * 24 * time.Hour)
	if err := e.Store.PutChat(&kb.Chat{ID: "source", Kind: "pr", State: "merged", StateAt: old, LastAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Chats: []string{"source"}}); err != nil {
		t.Fatal(err)
	}
	clock := &diskPhaseClockContext{Context: t.Context()}
	host := &expiringFinishScanHost{Host: c.host, clock: clock}
	c.host = host
	scans := &kbProjectScans{links: time.Now()}
	c.kbProjectUpkeep(clock, e, scans)
	if clock.Err() != nil || scans.more || scans.due(scans.last.Add(kbScanEvery-time.Nanosecond)) || !scans.due(scans.last.Add(kbScanEvery)) {
		t.Fatalf("failed finish scan bypassed cadence: more=%v last=%v parent=%v", scans.more, scans.last, clock.Err())
	}
	if log.count("step=project_scan_phase action=yield reason=phase_timeout") != 1 {
		t.Fatal("failed finish scan did not emit its phase diagnostic")
	}
	c.kbProjectUpkeep(clock, e, scans)
	if host.calls != 1 {
		t.Fatal("the next kick repeated the failed scan")
	}
	clock.expired.Store(false)
	scans.last = scans.last.Add(-kbScanEvery)
	c.kbProjectUpkeep(clock, e, scans)
	p, _ := e.Store.Project("garden")
	if host.calls != 2 || p.Status != "done" {
		t.Fatalf("normal-interval retry did not recover: calls=%d status=%s", host.calls, p.Status)
	}
	tool.lock()
	tool.unlock()
}

func (b *diskContextBackend) PutEntity(ctx context.Context, _ kb.EntityEnvelope) error {
	if !b.first.CompareAndSwap(false, true) {
		return ctx.Err()
	}
	b.started <- ctx
	<-ctx.Done()
	return ctx.Err()
}

func TestContextBackendCallbacksReleaseDiskAndReceiveCaller(t *testing.T) {
	for _, operation := range []string{"compression", "project", "startup", "retag", "local_step"} {
		t.Run(operation, func(t *testing.T) {
			c, e, _, tool := heavyDiskFixture(t)
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), diskContextKey{}, "caller"))
			defer cancel()
			var run func()
			switch operation {
			case "compression":
				archiveDiskGroup(t, ctx, e)
				if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(context.Context, prompts.KBCompressInput) (kbwire.ChatDigest, error) {
					return kbwire.ChatDigest{Summary: "Synthetic summary"}, nil
				})); err != nil {
					t.Fatal(err)
				}
				run = func() { c.kbCompressionLane(ctx, e, &kbCompressionScans{}) }
			case "project":
				m := diskBlockingModel{make(chan context.Context, 1), make(chan struct{})}
				close(m.release)
				e.Model, e.ModelFor = m, nil
				if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Dirty: true}); err != nil {
					t.Fatal(err)
				}
				run = func() { c.kbProjectUpkeep(ctx, e, &kbProjectScans{links: time.Now()}) }
			case "startup":
				if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Aliases: []string{"Garden"}}); err != nil {
					t.Fatal(err)
				}
				c.kb.passed, c.kb.startupStep = false, 2
				run = func() { c.kbStartupPasses(ctx, e) }
			case "retag":
				if err := e.Store.PutChat(&kb.Chat{ID: "mail", Kind: "mail", CompressedAt: time.Now(), TagRev: 0}); err != nil {
					t.Fatal(err)
				}
				run = func() { c.kbCompressionLane(ctx, e, &kbCompressionScans{}) }
			case "local_step":
				run = func() {
					c.heavyDiskStep(ctx, e, kbSummaryReceipts, false, func(writeCtx context.Context) {
						if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active"}, writeCtx); err != nil {
							t.Error(err)
						}
					})
				}
			}
			backend := &diskContextBackend{started: make(chan context.Context, 1)}
			e.Store.SetContextBackend(backend)
			ended := make(chan struct{})
			go func() { defer close(ended); run() }()
			backendCtx := waitDiskSignal(t, backend.started)
			if backendCtx.Value(diskContextKey{}) != "caller" {
				t.Fatal("SPI callback lost caller context")
			}
			if deadline, ok := backendCtx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
				t.Fatal("SPI callback has no bounded deadline")
			}
			tool.lock()
			tool.unlock()
			if operation == "compression" {
				// Live ingestion must complete while the SPI mirror is still blocked.
				reentered := make(chan error, 1)
				go func() {
					_, err := e.Ingest(ctx, ConnectorSource{id: "example", connector: "example"}, kb.SourceChat{ID: "garden", Name: "Garden", Kind: "group"}, []kb.SourceMessage{{ID: "second", SenderID: "example", SenderName: "Example", Text: "Synthetic live update", Type: "TEXT", At: time.Now()}})
					reentered <- err
				}()
				if err := waitDiskSignal(t, reentered); err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			waitDiskSignal(t, ended)
			if !errors.Is(backendCtx.Err(), context.Canceled) {
				t.Fatalf("SPI cancellation = %v", backendCtx.Err())
			}
			tool.lock()
			tool.unlock()
		})
	}
}

// The busy query is lock-free; a host backup can win before finishing starts.
type finishingHost struct {
	Host
	tool     *hostTool
	acquired atomic.Bool
}

func (h *finishingHost) OpenTodoProjects(context.Context) ([]string, error) {
	if h.acquired.CompareAndSwap(false, true) {
		h.tool.lock()
	}
	return nil, nil
}

func TestProjectFinishingHostDeferralKeepsScanDue(t *testing.T) {
	c, e, log, tool := heavyDiskFixture(t)
	e.Model = nil
	now := time.Now()
	old := now.Add(-5 * 24 * time.Hour)
	if err := e.Store.PutChat(&kb.Chat{ID: "source", Kind: "pr", State: "merged", StateAt: old, Created: old, LastAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Chats: []string{"source"}}); err != nil {
		t.Fatal(err)
	}
	c.host = &finishingHost{Host: c.host, tool: tool}
	scans := &kbProjectScans{links: now}
	c.kbProjectUpkeep(t.Context(), e, scans)
	p, _ := e.Store.Project("garden")
	if p.Status != "active" || !scans.due(time.Now()) || log.count("step=project_scan action=yield reason=lock_held") != 1 {
		t.Fatalf("finishing consumed host deferral: status=%s more=%v", p.Status, scans.more)
	}
	tool.unlock()
	c.kbProjectUpkeep(t.Context(), e, scans)
	p, _ = e.Store.Project("garden")
	if p.Status != "done" {
		t.Fatal("finishing did not resume after host release")
	}
}
