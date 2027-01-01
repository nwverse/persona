package integration_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// BenchmarkScale2400_Tasks304_InterleavedPartialRecount reproduces the production failure mode
// at 104 open + 2,308 closed todos:
//   - Open parent todo_open_0000 (with an active run on "mac") has a resident >7d closed child
//     (todo_res_old_child) whose terminal header makes it historical (folded into v.listed[""] on
//     whole-list reads) as well as a cold-evicted closed child (todo_closed_0001).
//   - On every iteration, a real partial ViewRecheckBatch runs for machine "mac" (which includes
//     todo_res_old_child via AroundIDs with p.historical(i) == true). Before the fix, ClassifyViews
//     and revision.View.commitSeen inserted todo_res_old_child by ID alongside v.listed[""], flipping
//     /api/v1/tasks/revision and forcing a full 2,412-row list build on every /api/v1/tasks poll.
//     After the fix, both endpoints stay on the early 304 fast path with 0 heavy queries and 0 flips.
func BenchmarkScale2400_Tasks304_InterleavedPartialRecount(b *testing.B) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	st := newScale2400Store(104, 2308, now)
	oldDone := now.Add(-30 * 24 * time.Hour)

	st.mu.Lock()
	coldChild := st.todos["todo_closed_0001"]
	coldChild.PartOf = "todo_open_0000"
	coldChild.DoneAt = &oldDone
	coldChild.UpdatedAt = oldDone
	st.todos["todo_closed_0001"] = coldChild

	resChildID := "todo_res_old_child"
	st.todos[resChildID] = db.TodoRow{
		ID:            resChildID,
		Title:         "Resident old closed child",
		Origin:        "conv_main",
		PartOf:        "todo_open_0000",
		CreatedAt:     oldDone.Add(-time.Hour),
		UpdatedAt:     oldDone,
		DoneAt:        &oldDone,
		StateRevision: 2,
		Terminal: &db.TodoTerminalHeader{
			Lifecycle:      "closed",
			CloseReason:    "user_done",
			ExecutionState: "idle",
		},
	}
	st.allIDs = append(st.allIDs, resChildID)
	st.residentIDs = append(st.residentIDs, resChildID)
	slices.Sort(st.residentIDs)
	st.states[resChildID] = db.TodoStateRow{
		State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"},
	}
	st.stateVer[resChildID] = "2"
	st.mu.Unlock()

	var cfg assistant.Settings
	cfg.Main = "conv_main"
	_ = st.PutSetting(ctx, "assistant", cfg)

	devs := newScale2400Devices(now)
	working := []proto.Session{{
		SessionID:  "run_linked",
		Title:      "Linked worker",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: now.Add(-time.Minute),
		UpdatedAt:  now,
		Activity:   "running tests",
	}}
	devs.setSessions("mac", working)

	svc := newService(assistant.Options{
		ID:      "assistant",
		Hub:     cardsNode{},
		Store:   func() assistant.Store { return st },
		Devices: devs,
		Logf:    func(string, ...any) {},
	})
	b.Cleanup(svc.Close)

	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		b.Fatalf("cold GET /api/v1/tasks = %d %s", cold.Code, cold.Body)
	}
	etag := cold.Header().Get("ETag")
	rev := cold.Header().Get(w.TaskRevisionHeader)

	svc.SessionsChanged(ctx, w.DeviceSessions{MachineID: "mac", Sessions: working})
	svc.ViewSettle()
	if warm := doScaleReq(svc, "/api/v1/tasks", etag); warm.Code == http.StatusOK {
		etag = warm.Header().Get("ETag")
		rev = warm.Header().Get(w.TaskRevisionHeader)
	}

	var reqHeavy, rev200, fullBuilds int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		svc.ViewRecheckBatch(map[string]bool{"mac": true}, 0, 0)
		st.resetCounts()
		b.StartTimer()

		if revRes := doScaleReq(svc, "/api/v1/tasks/revision", rev); revRes.Code != http.StatusNotModified {
			rev200++
		}
		res := doScaleReq(svc, "/api/v1/tasks", etag)
		if res.Code != http.StatusNotModified && res.Code != http.StatusOK {
			b.Fatalf("status = %d", res.Code)
		}
		hq := st.totalHeavyQueries()
		reqHeavy += hq
		if hq > 0 {
			fullBuilds++
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(reqHeavy)/float64(b.N), "heavy_q/op")
	b.ReportMetric(float64(fullBuilds)/float64(b.N), "builds/op")
	b.ReportMetric(float64(rev200)/float64(b.N), "rev_flips/op")
}
