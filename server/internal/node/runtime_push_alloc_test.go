//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/proto"
)

// runtimePushBudget is what a push of 300 sessions may allocate (TestRuntimeSessionsPushAllocatesOneList).
// 627,526 measured (666,020 before the rows' extras were read into a slice of their size, #4495); not checked with -race,
// whose instrumentation allocates.
const runtimePushBudget = 646_000

// runtimePush is a runtime.sessions push of rows sessions as the runtime SDK sends them (the fleet soak's machines: a
// title, a directory, a status, the last 200 characters said, a model), and a host with that runtime connected and no
// hub: what the push costs on its own.
func runtimePush(tb testing.TB, rows int) (*runtimehost.Host, *runtimeowner.Conn, json.RawMessage) {
	tb.Helper()
	rh := testRuntimeHost(tb, "test", "")
	rh.Logger().SetOutput(io.Discard)
	hello := runtimewire.Hello{Runtime: "load", Name: "Load"}
	hello.Caps.Send = true
	h := linkRuntime(tb, rh.Directory(), nil, 0, hello)
	text := strings.Repeat("the quick brown fox jumps over the lazy dog. ", 5)[:200]
	list := make([]map[string]any, rows)
	for i := range list {
		list[i] = map[string]any{"session_id": listID(i), "title": fmt.Sprintf("Task %d", i), "cwd": fmt.Sprintf("/work/project-%d", i%12),
			"status": "done", "updated_at": listT0.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano), "rev": 40 + i,
			"space_id": fmt.Sprintf("/work/project-%d", i%12), "space_name": fmt.Sprintf("project-%d", i%12), "last_text": text, "model": "load-model"}
	}
	params, err := json.Marshal(map[string]any{"sessions": list})
	if err != nil {
		tb.Fatal(err)
	}
	return rh, h, params
}

// BenchmarkRuntimeSessionsPush is one runtime.sessions push of 50 and of 300 sessions, its list replacing the last.
func BenchmarkRuntimeSessionsPush(b *testing.B) {
	for _, rows := range []int{50, 300} {
		b.Run(fmt.Sprint(rows), func(b *testing.B) {
			rh, h, params := runtimePush(b, rows)
			rh.Event(h, "runtime.sessions", params)
			if got := len(rh.Directory().AppendSessions(nil)); got != rows {
				b.Fatalf("kept %d sessions, want %d", got, rows)
			}
			b.ReportAllocs()
			for b.Loop() {
				rh.Event(h, "runtime.sessions", params)
			}
		})
	}
}

// A push of 300 sessions is decoded into one slice the size of the last list and kept in it (#2950, after #2826): it was
// the rows grown from nil while decoding, then copied by normalizeRuntimeSessions, 2,238,500 bytes. The bound is the
// cost measured with the change, plus 3%.
func TestRuntimeSessionsPushAllocatesOneList(t *testing.T) {
	rh, h, params := runtimePush(t, 300)
	rh.Event(h, "runtime.sessions", params)
	if raceEnabled {
		t.Skip("race instrumentation allocates")
	}
	if per := bytesPerRun(20, func() { rh.Event(h, "runtime.sessions", params) }); per > runtimePushBudget {
		t.Errorf("a push of 300 sessions allocates %.0f bytes, want at most %d", per, runtimePushBudget)
	}
}

// The list a push replaces is left as it was: the next push is decoded into an array of its own, so rows read before
// it (appendSessions, row) are never written under their reader.
func TestRuntimeSessionsPushKeepsTheLastList(t *testing.T) {
	rh, h, params := runtimePush(t, 3)
	rh.Event(h, "runtime.sessions", params)
	last := h.Rows()
	want := slices.Clone(last)
	rh.Event(h, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"other-1","title":"x"},{"session_id":"bad id"}]}`))
	if !reflect.DeepEqual(last, want) {
		t.Errorf("the list replaced was written over: %+v", last[0])
	}
	cur := h.Rows()
	if len(cur) != 1 || cur[0].SessionID != "other-1" || cap(cur) > 2*len(cur)+8 {
		t.Errorf("kept %d sessions (capacity %d), want other-1 alone", len(cur), cap(cur))
	}
	// Concurrent noteRuntimeWorking and markClosed must copy-on-write so callers reading list after takeSessionList never race.
	n := &Node{runtimes: rh.Directory()}
	for _, mutate := range []func(){func() { n.noteRuntimeWorking(h, "s-1", nil) }, func() { rh.Directory().MarkClosed(h, "s-1") }} {
		list := []proto.Session{{SessionID: "s-1", Status: proto.StatusDone}, {SessionID: "s-2", Status: proto.StatusIdle}}
		rh.Directory().TakeSessionList(h, runtimeowner.NewListPush(list), nil)
		var wg sync.WaitGroup
		wg.Go(mutate)
		wg.Go(func() {
			for i := range list {
				_, _, _ = list[i].SessionID, list[i].Status, list[i].UpdatedAt
			}
		})
		wg.Wait()
	}
}
