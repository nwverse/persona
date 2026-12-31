package httpauth

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestPreparedSettingHandleIsOwnerBoundAndAppliedOnce(t *testing.T) {
	h := &PreparedSettings{}
	var applies atomic.Int32
	if _, err := h.retain("manager-a", proto.Interaction{ID: "ix_hub_once"}, func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "applied", nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.apply(context.Background(), "manager-b", "ix_hub_once", proto.Resolution{}, false, nil); err == nil {
		t.Fatal("another manager consumed the retained handle")
	}
	if text, err := h.apply(context.Background(), "manager-a", "ix_hub_once", proto.Resolution{}, false, nil); err != nil || text != "applied" {
		t.Fatalf("owner apply = %q, %v", text, err)
	}
	if _, err := h.apply(context.Background(), "manager-a", "ix_hub_once", proto.Resolution{}, false, nil); err == nil {
		t.Fatal("a duplicate apply consumed the handle twice")
	}
	if applies.Load() != 1 {
		t.Fatalf("apply count = %d, want one", applies.Load())
	}
}

func TestPreparedSettingOneShotAdapterStillAppliesAndCleansUp(t *testing.T) {
	h := &PreparedSettings{}
	allow := true
	ask := func(context.Context, proto.Interaction) (proto.Resolution, error) {
		return proto.Resolution{Allow: &allow}, nil
	}
	var applies atomic.Int32
	out, err := h.Coordinate(ask, nil, nil).Wait(context.Background(), "manager-a", proto.Interaction{ID: "ix_hub_legacy"}, "", func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "applied", nil
	}, nil)
	if err != nil || out.Text != "applied" || applies.Load() != 1 {
		t.Fatalf("one-shot prepared setting = %+v, %v, applies=%d", out, err, applies.Load())
	}
	h.mu.Lock()
	left := len(h.byID)
	h.mu.Unlock()
	if left != 0 {
		t.Fatalf("one-shot approval retained %d handles", left)
	}
}

func TestPreparedSettingHandleOutlivesPauseBudgetButNotItsGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &PreparedSettings{}
		start := time.Now()
		var applies atomic.Int32
		ix := proto.Interaction{ID: "ix_hub_deadline", ExpiresAt: start.Add(15 * time.Minute)}
		if _, err := h.retain("manager-a", ix, func(context.Context, proto.Resolution) (string, error) {
			applies.Add(1)
			return "unexpected", nil
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15*time.Minute + SettingPauseBudget) // sleep-ok: virtual synctest time advances the bounded handle lifetime
		h.mu.Lock()
		_, kept := h.byID[ix.ID]
		h.mu.Unlock()
		if !kept {
			t.Fatal("the handle expired before the cumulative clarification budget plus decision time")
		}
		time.Sleep(CardAnswerGrace) // sleep-ok: virtual synctest time crosses the answer grace
		synctest.Wait()
		h.mu.Lock()
		_, kept = h.byID[ix.ID]
		h.mu.Unlock()
		if kept {
			t.Fatal("the handle survived its bounded clarification lifetime")
		}
		allow := true
		raw, err := h.Apply(t.Context(), "manager-a", assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID(ix.ID), Resolution: proto.Resolution{Allow: &allow}})
		if err != nil || !raw.Stale || applies.Load() != 0 {
			t.Fatalf("expired handle apply = %#v, %v, applies=%d; want definite not applied", raw, err, applies.Load())
		}
	})
}

func TestPreparedSettingTimerCannotDropReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p PreparedSettings
		ix := proto.Interaction{ID: "again", ExpiresAt: time.Now()}
		apply := func(context.Context, proto.Resolution) (string, error) { return "new", nil }
		old, err := p.retain("a", ix, apply)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.retain("b", ix, apply); err == nil {
			t.Fatal("duplicate interaction retained")
		}
		// Admit the expired callback behind the lock before reusing its ID.
		p.mu.Lock()
		time.Sleep(SettingPauseBudget + CardAnswerGrace) // sleep-ok: virtual synctest clock
		p.remove(ix.ID, old)
		next := &preparedSetting{manager: "a", apply: apply}
		p.byID[ix.ID] = next
		p.mu.Unlock()
		synctest.Wait()
		if text, err := p.apply(t.Context(), "a", ix.ID, proto.Resolution{}, false, nil); err != nil || text != "new" {
			t.Fatalf("replacement lost: %q %v", text, err)
		}
	})
}

func TestConcurrentSettingApplyRunsOutsideLock(t *testing.T) {
	var p PreparedSettings
	entered, release := make(chan struct{}), make(chan struct{})
	_, err := p.retain("a", proto.Interaction{ID: "once"}, func(context.Context, proto.Resolution) (string, error) {
		close(entered)
		<-release
		return "done", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := p.apply(t.Context(), "a", "once", proto.Resolution{}, false, nil); done <- err }()
	<-entered
	if _, err := p.apply(t.Context(), "a", "once", proto.Resolution{}, false, nil); !errors.Is(err, approval.ErrStale) {
		t.Error("second call was not stale")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
