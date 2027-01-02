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
					c.heavyDiskStep(ctx, e, kbSummaryReceipts, false, func(context.Context) {
						if err := e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active"}); err != nil {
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
