package kbtools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestPendingQueueFreshnessModel drives the pending queue through a bounded,
// seeded sequence of foreground incarnations before classification succeeds.
// The invariant is that a stale queued payload is never applied over a newer
// edit: an unchanged queue is published, while any incarnation transition is
// held for review and the queued marker stays out of the project.
func TestPendingQueueFreshnessModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := newHost(t)
		const marker = "QueuedSyntheticMarker"
		ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
		if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"leaf","note":"`+marker+`"}`); err != nil {
			rt.Fatal(err)
		}

		actions := rapid.IntRange(0, 4).Draw(rt, "actions")
		actionKinds := make([]string, actions)
		for i := 0; i < actions; i++ {
			actionKinds[i] = rapid.SampledFrom([]string{"note", "log", "recreate"}).Draw(rt, "action")
		}
		for i, kind := range actionKinds {
			switch kind {
			case "note":
				args := `{"kind":"projects","id":"leaf","note":"Foreground note ` + string(rune('A'+i)) + `"}`
				if _, err := callKBUpdate(h, relationToolContext(), args); err != nil {
					rt.Fatal(err)
				}
			case "log":
				args := `{"kind":"projects","id":"leaf","log":"Foreground log line ` + string(rune('A'+i)) + `"}`
				if _, err := callKBUpdate(h, relationToolContext(), args); err != nil {
					rt.Fatal(err)
				}
			case "recreate":
				// Ensure an incarnation exists, then delete and recreate it.
				if _, err := callKBUpdate(h, relationToolContext(), `{"kind":"projects","id":"leaf","note":"Pre-delete note"}`); err != nil {
					rt.Fatal(err)
				}
				if _, err := h.e.DeleteProject("leaf", time.Now()); err != nil {
					rt.Fatal(err)
				}
				args := `{"kind":"projects","id":"leaf","note":"Recreated note ` + string(rune('A'+i)) + `"}`
				if _, err := callKBUpdate(h, relationToolContext(), args); err != nil {
					rt.Fatal(err)
				}
			}
		}

		RetryPendingWrites(t.Context(), h.e, pendingTables, writableTrack,
			func(context.Context, string, string, time.Duration) ([]string, error) { return nil, nil },
			time.Second)

		paths, err := filepath.Glob(filepath.Join(h.e.Store.Dir, pendingDir, "*"))
		if err != nil {
			rt.Fatal(err)
		}
		if actions == 0 {
			if len(paths) != 0 {
				rt.Fatalf("unchanged queue was not published: %v", paths)
			}
			project := h.e.FindProject("leaf")
			if project == nil || !strings.Contains(project.Note, marker) {
				rt.Fatalf("queued note missing after publication: %+v", project)
			}
			return
		}
		if len(paths) != 1 || !strings.HasSuffix(paths[0], ".held") {
			rt.Fatalf("conflicting incarnation was not held: %v", paths)
		}
		if project := h.e.FindProject("leaf"); project != nil {
			if strings.Contains(project.Note, marker) {
				rt.Fatalf("stale queued note overwrote a newer incarnation: %+v", project)
			}
		}
		if lines := strings.Join(h.e.Store.Log("leaf", 20), ""); strings.Contains(lines, marker) {
			rt.Fatal("stale queued text reached the project log after an incarnation change")
		}
	})
}

func TestPendingCancellationKeepsTheClaim(t *testing.T) {
	h := newHost(t)
	ctx := failedInspection(relationToolContext(), context.DeadlineExceeded)
	if _, err := callKBUpdate(h, ctx, `{"kind":"projects","id":"leaf","note":"Synthetic cancellation note"}`); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RetryPendingWrites(runCtx, h.e, pendingTables, writableTrack,
			func(ctx context.Context, _, _ string, _ time.Duration) ([]string, error) {
				close(entered)
				select {
				case <-release:
					return nil, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}, time.Second)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("classifier was not entered")
	}
	cancel()
	<-done
	paths := pendingFiles(t, h.e, 1)
	if strings.HasSuffix(paths[0], ".held") {
		t.Fatal("cancelled retry claimed the file")
	}
}
