package mcpdiscovery

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestNilCollaboratorsFailClosed(t *testing.T) {
	tools := twoTools[:1]
	digest := digestOf(t, tools)

	t.Run("omitted_options_do_not_panic_and_fallback_safely", func(t *testing.T) {
		h := newFakeHost(nil, []assistantwire.ToolVisibilityDecision{open}, tools)
		c := New(h, nil)

		if got := c.heartbeat(); got != defaultHeartbeat {
			t.Fatalf("heartbeat without option = %v, want %v", got, defaultHeartbeat)
		}
		if cur, ch := c.toolsSnapshot(); cur != "" || ch != nil {
			t.Fatalf("toolsSnapshot without option = (%q, %v), want (\"\", nil)", cur, ch)
		}
		ctx := t.Context()
		if got := c.captureModules(ctx); got != ctx {
			t.Fatalf("captureModules without option changed context")
		}
		// Must not panic when watchEvent is nil.
		c.noteWatchEvent("wait")

		out := c.Discover(ctx, "mac", "s1", false, false, "")
		wantRev := ":guard:catalog_digest=" + digest
		same(t, "answer", out, map[string]any{
			"revision":        wantRev,
			"catalog_digest":  digest,
			"tools":           tools,
			"tool_language":   "en",
			"tool_visibility": open,
		})

		// A watch on a matching revision with nil changes and nil watchEvent cancels cleanly without busy-looping.
		watchCtx, cancel := context.WithCancel(ctx)
		cancel()
		unchanged := c.Discover(watchCtx, "mac", "s1", false, false, wantRev)
		same(t, "cancelled watch", unchanged, map[string]any{
			"revision":        wantRev,
			"catalog_digest":  digest,
			"tool_visibility": open,
			"unchanged":       true,
		})
	})

	t.Run("non_positive_heartbeat_falls_back_to_default_and_dynamic_updates_apply", func(t *testing.T) {
		h := newFakeHost(nil, []assistantwire.ToolVisibilityDecision{open}, tools)
		hb := time.Duration(0)
		events := make(chan string, 4)
		c := New(h, WithCollaborators(nil, nil, func() time.Duration { return hb }, func(e string) { events <- e }))

		if got := c.heartbeat(); got != defaultHeartbeat {
			t.Fatalf("zero heartbeat = %v, want %v", got, defaultHeartbeat)
		}
		hb = -5 * time.Second
		if got := c.heartbeat(); got != defaultHeartbeat {
			t.Fatalf("negative heartbeat = %v, want %v", got, defaultHeartbeat)
		}

		// Positive override takes effect dynamically on the next watch without rebuilding Component.
		hb = 2 * time.Millisecond
		if got := c.heartbeat(); got != 2*time.Millisecond {
			t.Fatalf("positive heartbeat = %v, want 2ms", got)
		}
		wantRev := ":guard:catalog_digest=" + digest
		out := c.Discover(t.Context(), "mac", "s1", false, false, wantRev)
		same(t, "heartbeat watch", out, map[string]any{
			"revision":        wantRev,
			"catalog_digest":  digest,
			"tool_visibility": open,
			"unchanged":       true,
		})
		if got := <-events; got != "wait" {
			t.Fatalf("first watch event = %q, want wait", got)
		}
		if got := <-events; got != "heartbeat" {
			t.Fatalf("second watch event = %q, want heartbeat", got)
		}
	})

	t.Run("nil_component_helpers_are_safe", func(t *testing.T) {
		var c *Component
		if cur, ch := c.toolsSnapshot(); cur != "" || ch != nil {
			t.Fatalf("nil Component toolsSnapshot = (%q, %v), want (\"\", nil)", cur, ch)
		}
		ctx := t.Context()
		if got := c.captureModules(ctx); got != ctx {
			t.Fatalf("nil Component captureModules altered ctx")
		}
		if got := c.heartbeat(); got != defaultHeartbeat {
			t.Fatalf("nil Component heartbeat = %v, want %v", got, defaultHeartbeat)
		}
		c.noteWatchEvent("heartbeat")
	})
}
