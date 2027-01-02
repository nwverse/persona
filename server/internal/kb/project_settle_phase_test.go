package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

type settlePhaseModel struct {
	started chan context.Context
	release chan struct{}
}

func (m settlePhaseModel) JSONMax(ctx context.Context, _, _ string, _ int, out any) error {
	m.started <- ctx
	select {
	case <-m.release:
		return json.Unmarshal([]byte(`{"summary":"Synthetic summary"}`), out)
	case <-ctx.Done():
		return ctx.Err()
	}
}

type settlePhaseCodec struct {
	IdentityBlobCodec
	aad     []byte
	started chan struct{}
	release chan struct{}
	first   atomic.Bool
}

func (c *settlePhaseCodec) Open(ctx context.Context, scope KeyScope, aad, raw []byte) ([]byte, error) {
	if bytes.Equal(aad, c.aad) && c.first.CompareAndSwap(false, true) {
		c.started <- struct{}{}
		<-c.release
	}
	return c.IdentityBlobCodec.Open(ctx, scope, aad, raw)
}

func projectSettleFixture(t *testing.T) (*Engine, *Project, *heavydisk.Lock, context.Context, string, []byte) {
	t.Helper()
	e := testEngine(t, nil)
	if _, err := e.Store.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	p := &Project{Slug: "garden", Name: "Garden", Status: "active", Dirty: true}
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	path := e.Store.path(KindProject, p.Slug, "log.md")
	raw := []byte(logHeader(time.FixedZone("Etc/GMT+7", -7*60*60)) + "- 2027-01-01 08:00 \u00b7 example \u00b7 Synthetic activity\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	lock := heavydisk.New(filepath.Join(e.Store.Dir, heavydisk.FileName))
	admission, err := lock.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admission.End)
	return e, p, lock, heavydisk.WithPhases(t.Context(), admission), path, raw
}

func TestProjectSettlingDefersBeforeReadingWhenHostOwnsDisk(t *testing.T) {
	e, p, lock, ctx, path, raw := projectSettleFixture(t)
	m := settlePhaseModel{make(chan context.Context, 1), make(chan struct{})}
	close(m.release)
	e.Model = m
	host, err := heavydisk.New(lock.Path()).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer host.End()
	called, err := e.refreshProjectCall(ctx, p)
	if called || !errors.Is(err, heavydisk.ErrBusy) || !errors.Is(err, heavydisk.ErrPhase) {
		t.Fatalf("settling bypassed host admission: called=%v error=%v", called, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("host-held timeline was rewritten: error=%v", err)
	}
	select {
	case <-m.started:
		t.Fatal("host deferral invoked the model")
	default:
	}
}

func TestProjectSettlingOwnsDiskOnlyUntilLocalReadFinishes(t *testing.T) {
	for _, outcome := range []string{"success", "cancel_settle", "cancel_model"} {
		t.Run(outcome, func(t *testing.T) {
			e, p, lock, ctx, path, _ := projectSettleFixture(t)
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			wait, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			codec := &settlePhaseCodec{aad: blobAAD(KindProject, p.Slug, "meta.json"), started: make(chan struct{}, 1), release: make(chan struct{})}
			unblockCodec := sync.OnceFunc(func() { close(codec.release) })
			defer unblockCodec()
			e.Store.SetBlobCodec(codec, nil)
			m := settlePhaseModel{make(chan context.Context, 1), make(chan struct{})}
			unblockModel := sync.OnceFunc(func() { close(m.release) })
			defer unblockModel()
			e.Model = m
			ended := make(chan error, 1)
			go func() { _, err := e.refreshProjectCall(ctx, p); ended <- err }()
			select {
			case <-codec.started: // rezoneProjectCoverage reads metadata before replacing the timeline.
			case <-wait.Done():
				t.Fatal("timeline settling did not reach its local read")
			}
			if host, err := heavydisk.New(lock.Path()).Begin(t.Context()); !errors.Is(err, heavydisk.ErrBusy) {
				host.End()
				t.Fatalf("settling did not hold the disk phase: %v", err)
			}
			if outcome == "cancel_settle" {
				cancel()
			}
			unblockCodec()
			if outcome != "cancel_settle" {
				select {
				case modelCtx := <-m.started:
					if deadline, ok := modelCtx.Deadline(); !ok || time.Until(deadline) <= heavydisk.PhaseTimeout {
						t.Fatal("model inherited the settling phase deadline")
					}
				case <-wait.Done():
					t.Fatal("model was not reached after settling")
				}
				host, err := heavydisk.New(lock.Path()).Begin(t.Context())
				if err != nil {
					t.Fatalf("model retained the settling disk claim: %v", err)
				}
				host.End()
				if outcome == "cancel_model" {
					cancel()
				} else {
					unblockModel()
				}
			}
			select {
			case err := <-ended:
				if outcome == "success" && err != nil || outcome != "success" && !errors.Is(err, context.Canceled) {
					t.Fatalf("refresh outcome=%s error=%v", outcome, err)
				}
				if outcome == "cancel_settle" && !errors.Is(err, heavydisk.ErrPhase) {
					t.Fatal("settling cancellation lost its phase classification")
				}
			case <-wait.Done():
				t.Fatal("project refresh did not finish")
			}
			host, err := heavydisk.New(lock.Path()).Begin(t.Context())
			if err != nil {
				t.Fatalf("refresh leaked the disk claim: %v", err)
			}
			host.End()
			got, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(got), "2027-01-01 15:00") {
				t.Fatalf("timeline was not settled into the store zone: error=%v", err)
			}
		})
	}
}
