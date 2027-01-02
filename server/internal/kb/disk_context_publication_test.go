package kb

import (
	"context"
	"errors"
	"testing"
	"time"
)

type callbackOriginKey struct{}

type callbackObservation struct {
	op       string
	id       string
	origin   any
	err      error
	deadline time.Time
}

type originContextBackend struct {
	NoopContextBackend
	calls chan callbackObservation
}

func (b originContextBackend) observe(ctx context.Context, op, id string) error {
	deadline, _ := ctx.Deadline()
	b.calls <- callbackObservation{op, id, ctx.Value(callbackOriginKey{}), ctx.Err(), deadline}
	return ctx.Err()
}

func (b originContextBackend) PutEntity(ctx context.Context, env EntityEnvelope) error {
	return b.observe(ctx, "put", string(env.ID))
}

func (b originContextBackend) DeleteEntity(ctx context.Context, ref EntityRef) error {
	return b.observe(ctx, "delete", string(ref.ID))
}

func TestSharedSPIFlushPreservesEachEventContext(t *testing.T) {
	for _, last := range []string{"canceled origin", "healthy origin"} {
		t.Run(last, func(t *testing.T) {
			waitCtx, stopWaiting := context.WithTimeout(t.Context(), 5*time.Second)
			defer stopWaiting()
			e := testEngine(t, nil)
			if err := e.Store.PutProject(&Project{Slug: "foreground", Name: "Foreground", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			backend := originContextBackend{calls: make(chan callbackObservation, 4)}
			e.Store.SetContextBackend(backend)
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), callbackOriginKey{}, "background"))
			defer cancel()
			background := e.Store.DeferContextCallbacks()
			defer background()
			foreground := e.Store.DeferContextCallbacks()
			defer foreground()
			if err := e.Store.PutProject(&Project{Slug: "background", Name: "Background", Status: "active"}, ctx); err != nil {
				t.Fatal(err)
			}
			deleted := make(chan error, 1)
			go func() {
				_, err := e.DeleteProject("foreground", time.Now())
				deleted <- err
			}()
			select {
			case err := <-deleted:
				if err != nil {
					t.Fatal(err)
				}
			case <-waitCtx.Done():
				t.Fatal("foreground deletion did not complete")
			}
			select {
			case event := <-backend.calls:
				t.Fatalf("SPI callback escaped an active deferral: %+v", event)
			default:
			}
			cancel()
			if last == "canceled origin" {
				foreground()
				background()
			} else {
				background()
				foreground()
			}
			seen := map[string]callbackObservation{}
			for range 2 {
				select {
				case event := <-backend.calls:
					seen[event.id] = event
				case <-waitCtx.Done():
					t.Fatal("shared queue lost a committed callback")
				}
			}
			bg, fg := seen["background"], seen["foreground"]
			if bg.op != "put" || bg.origin != "background" || !errors.Is(bg.err, context.Canceled) {
				t.Fatalf("background callback lost its origin cancellation: %+v", bg)
			}
			if fg.op != "delete" || fg.origin != nil || fg.err != nil {
				t.Fatalf("foreground callback borrowed the scan context: %+v", fg)
			}
			if fg.deadline.IsZero() || time.Until(fg.deadline) > 5*time.Second {
				t.Fatalf("deferred foreground callback has no independent budget: %+v", fg)
			}
		})
	}
}
