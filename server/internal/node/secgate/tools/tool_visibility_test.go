package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type discoverySessions struct{}

func (discoverySessions) Origin(string) string              { return "" }
func (discoverySessions) MCPSessionID(id string) string     { return id }
func (discoverySessions) CanonicalSession(id string) string { return id }
func (discoverySessions) Lookup(string, string, bool) (bool, bool, string, []string, string) {
	return false, false, "", nil, ""
}

type prewarmGuest struct {
	discoverySessions
	lookedUp   bool
	normalized bool
}

func (g *prewarmGuest) Lookup(id, cwd string, disk bool) (bool, bool, string, []string, string) {
	g.lookedUp = id == "room" && cwd == "" && !disk
	return true, true, "", nil, ""
}

func (g *prewarmGuest) Origin(string) string {
	g.normalized = true
	return ""
}

func TestPrewarmStopsAtCachedGuestLookup(t *testing.T) {
	guest := new(prewarmGuest)
	catalog := Catalog{sessions: guest, guests: guest}
	catalog.Prewarm("room", true)
	if !guest.lookedUp || guest.normalized {
		t.Fatalf("cached lookup = %v, normalized a guest query = %v", guest.lookedUp, guest.normalized)
	}
}

type hubConn struct {
	*rpc.Peer
	net.Conn
}

func testCatalog(t *testing.T) (Catalog, hubConn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	peer, hub := rpc.New("n", a), rpc.New("h", b)
	var state State
	peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.NodeMCPVisibilityInvalidate {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		state.Invalidate()
		return struct{}{}, nil
	}
	go func() { _ = peer.Serve(t.Context(), a) }()
	return state.Catalog(peer, new(atomic.Bool), discoverySessions{}, discoverySessions{}, nodeassistant.SessionFlags{}, nil, new(nodeassistant.Owner)), hubConn{hub, b}
}

func answerDiscovery(t *testing.T, hub hubConn, answer func(assistantwire.MCPToolsQuery) (any, error, bool)) {
	t.Helper()
	hub.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.NodeMCPTools {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		var q assistantwire.MCPToolsQuery
		if err := json.Unmarshal(raw, &q); err != nil {
			return nil, err
		}
		res, err, _ := answer(q)
		return res, err
	}
	go func() { _ = hub.Serve(t.Context(), hub.Conn) }()
}

// joined notifies the test once Discover selects on this waiter's cancellation.
// The cache lock has been released and a flight has already been selected.
type joined struct {
	context.Context
	ready chan<- struct{}
	once  sync.Once
}

func (j *joined) Done() <-chan struct{} {
	j.once.Do(func() { j.ready <- struct{}{} })
	return j.Context.Done()
}

func TestToolVisibilityInvalidationRejectsInFlightDiscovery(t *testing.T) {
	n, hub := testCatalog(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	answerDiscovery(t, hub, func(query assistantwire.MCPToolsQuery) (any, error, bool) {
		if query.Revision == "old" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return assistantwire.MCPToolsReply{ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}}, nil, true
		}
		return assistantwire.MCPToolsReply{ToolVisibility: &assistantwire.ToolVisibilityDecision{
			Mode: assistantwire.ToolVisibilityCheck, Denylist: []string{"example_api"},
		}}, nil, true
	})
	old := make(chan error, 1)
	go func() {
		_, err := n.Discover(ctx, assistantwire.MCPToolsQuery{SessionID: "session", Revision: "old", WithVisibility: true})
		old <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("discovery did not start")
	}
	if err := hub.Call(ctx, assistantwire.NodeMCPVisibilityInvalidate, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n.Visible(ctx, "session", "example_api") {
		t.Fatal("missing decision allowed a call after invalidation")
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-old; err == nil {
		t.Fatal("accepted an earlier discovery response")
	}
	if n.Visible(ctx, "session", "example_api") {
		t.Fatal("stale discovery restored an already revoked grant")
	}
}

func TestDiscoverMCPSnapshotCacheHitIsolationAndGateClone(t *testing.T) {
	n, hub := testCatalog(t)

	var calls atomic.Int32
	answerDiscovery(t, hub, func(q assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		toolName := fmt.Sprintf("tool_%s_%t_%s_%s", q.SessionID, q.Assistant, q.ToolSet, q.CallerCwd)
		return assistantwire.MCPToolsReply{
			Revision: "rev-1",
			Tools: []proto.Tool{{
				Name:        toolName,
				Description: "base",
				InputSchema: json.RawMessage(`{"type":"object"}`),
				Shell:       []string{"cmd"},
			}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{
				Mode:     assistantwire.ToolVisibilityCheck,
				Denylist: []string{"blocked_tool"},
			},
		}, nil, true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	base := assistantwire.MCPToolsQuery{
		SessionID:      "sess-1",
		Assistant:      true,
		CallerCwd:      "/work/a",
		WithVisibility: true,
	}
	r1, err := n.Discover(ctx, base)
	if err != nil {
		t.Fatalf("first discoverMCP: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls after first miss = %d, want 1", calls.Load())
	}

	// Mutate every slice and pointer returned by the first read to verify deep-clone isolation.
	r1.Tools[0].Name = "mutated"
	r1.Tools[0].InputSchema[0] = 'X'
	r1.Tools[0].Shell[0] = "mutated-cmd"
	r1.Tools = append(r1.Tools, proto.Tool{Name: "extra_gate"})
	r1.ToolVisibility.Mode = assistantwire.ToolVisibilityFailClosed
	r1.ToolVisibility.Denylist[0] = "mutated_deny"

	r2, err := n.Discover(ctx, base)
	if err != nil {
		t.Fatalf("second discoverMCP: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("second discoverMCP missed cache: calls = %d", calls.Load())
	}
	if len(r2.Tools) != 1 || r2.Tools[0].Name != "tool_sess-1_true__/work/a" || string(r2.Tools[0].InputSchema) != `{"type":"object"}` || r2.Tools[0].Shell[0] != "cmd" {
		t.Fatalf("cached snapshot was mutated by prior caller: %+v", r2.Tools)
	}
	if r2.ToolVisibility == nil || r2.ToolVisibility.Mode != assistantwire.ToolVisibilityCheck || r2.ToolVisibility.Denylist[0] != "blocked_tool" {
		t.Fatalf("cached ToolVisibility was mutated: %+v", r2.ToolVisibility)
	}

	// Distinct key dimensions (session, assistant, toolSet, callerCwd) must miss independently.
	variants := []assistantwire.MCPToolsQuery{
		{SessionID: "sess-2", Assistant: true, CallerCwd: "/work/a", WithVisibility: true},
		{SessionID: "sess-1", Assistant: false, CallerCwd: "/work/a", WithVisibility: true},
		{SessionID: "sess-1", Assistant: true, ToolSet: "narrow", CallerCwd: "/work/a", WithVisibility: true},
		{SessionID: "sess-1", Assistant: true, CallerCwd: "/work/b", WithVisibility: true},
	}
	for i, q := range variants {
		if _, err := n.Discover(ctx, q); err != nil {
			t.Fatalf("variant %d: %v", i, err)
		}
	}
	if got := calls.Load(); got != 1+int32(len(variants)) {
		t.Fatalf("distinct key variants calls = %d, want %d", got, 1+len(variants))
	}

}

func TestDiscoverMCPSingleflightDedupAndDetachedRetry(t *testing.T) {
	n, hub := testCatalog(t)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var calls atomic.Int32
	answerDiscovery(t, hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return assistantwire.MCPToolsReply{
			Revision: "rev-sf",
			Tools:    []proto.Tool{{Name: "phone_contacts", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{
				Mode: assistantwire.ToolVisibilityOpen,
			},
		}, nil, true
	})

	q := assistantwire.MCPToolsQuery{SessionID: "sf-session", Assistant: true, WithVisibility: true}

	// Caller 1 starts the flight and cancels before completion (modeling agy killing mcp-proxy at 5s).
	c1Ctx, c1Cancel := context.WithCancel(t.Context())
	c1Err := make(chan error, 1)
	go func() {
		_, err := n.Discover(c1Ctx, q)
		c1Err <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("singleflight RPC did not start")
	}

	// Concurrent callers 2 & 3 join the same in-flight RPC; caller 1 cancels and unblocks immediately.
	c1Cancel()
	select {
	case err := <-c1Err:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled caller did not unblock promptly")
	}

	var wg sync.WaitGroup
	replies := make([]assistantwire.MCPToolsReply, 2)
	errs := make([]error, 2)
	ready := make(chan struct{}, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			replies[idx], errs[idx] = n.Discover(&joined{Context: t.Context(), ready: ready}, q)
		}(i)
	}
	for range 2 {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Fatal("discovery waiter did not join")
		}
	}
	releaseOnce.Do(func() { close(release) })
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("singleflight triggered %d hub RPCs, want 1", calls.Load())
	}
	for i := range 2 {
		if errs[i] != nil || len(replies[i].Tools) != 1 || replies[i].Tools[0].Name != "phone_contacts" {
			t.Fatalf("waiter %d got (%+v, %v)", i, replies[i], errs[i])
		}
	}
	// Verify waiters received independent slices.
	replies[0].Tools[0].Name = "mutated"
	if replies[1].Tools[0].Name != "phone_contacts" {
		t.Fatalf("concurrent singleflight waiters shared backing slice: %+v", replies[1].Tools)
	}
}

func TestDiscoverMCPSnapshotBypassAndNonCacheableReplies(t *testing.T) {
	n, hub := testCatalog(t)
	var calls atomic.Int32
	var mode atomic.Value
	mode.Store("normal")
	answerDiscovery(t, hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		reply := assistantwire.MCPToolsReply{Revision: "r-ok", Tools: []proto.Tool{{Name: "a"}}, ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}}
		switch mode.Load().(string) {
		case "rpc_err":
			return nil, errors.New("transient hub error"), true
		case "reply_err":
			reply.Error = "unavailable"
		case "empty_rev":
			reply.Revision = ""
		case "empty_catalog":
			reply.Tools = []proto.Tool{}
		case "fail_closed":
			reply.ToolVisibility.Mode = assistantwire.ToolVisibilityFailClosed
		}
		return reply, nil, true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Non-cacheable query shapes must always bypass the cache.
	bypassQueries := []struct {
		name string
		q    assistantwire.MCPToolsQuery
	}{
		{"empty_session", assistantwire.MCPToolsQuery{Assistant: true, WithVisibility: true}},
		{"revision_watch", assistantwire.MCPToolsQuery{SessionID: "s1", Revision: "r-ok", WithVisibility: true}},
		{"catalog_only", assistantwire.MCPToolsQuery{SessionID: "s1", CatalogOnly: true, WithVisibility: true}},
		{"visibility_only", assistantwire.MCPToolsQuery{SessionID: "s1", VisibilityOnly: true, WithVisibility: true}},
		{"leader_only", assistantwire.MCPToolsQuery{SessionID: "s1", LeaderOnly: true, WithVisibility: true}},
		{"guest", assistantwire.MCPToolsQuery{SessionID: "s1", Guest: true, WithVisibility: true}},
	}
	for _, tc := range bypassQueries {
		before := calls.Load()
		for range 2 {
			if _, err := n.Discover(ctx, tc.q); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}
		if got := calls.Load() - before; got != 2 {
			t.Fatalf("%s: calls = %d, want 2 (must bypass cache)", tc.name, got)
		}
	}

	// Non-cacheable replies must never be stored in the cache.
	q := assistantwire.MCPToolsQuery{SessionID: "s-bad", Assistant: true, WithVisibility: true}
	for _, m := range []string{"rpc_err", "reply_err", "empty_rev", "fail_closed", "empty_catalog"} {
		mode.Store(m)
		before := calls.Load()
		for range 2 {
			_, _ = n.Discover(ctx, q)
		}
		if got := calls.Load() - before; got != 2 {
			t.Fatalf("reply mode %s was cached: calls = %d, want 2", m, got)
		}
	}
}

func TestDiscoverMCPSnapshotInvalidationWatchAndBounds(t *testing.T) {
	n, hub := testCatalog(t)
	var now atomic.Int64
	now.Store(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC).UnixNano())
	n.state.cache.Now = func() time.Time { return time.Unix(0, now.Load()) }
	advance := func(d time.Duration) { now.Add(int64(d)) }

	var calls atomic.Int32
	var rev atomic.Value
	rev.Store("r1")
	var watchReply atomic.Value
	answerDiscovery(t, hub, func(q assistantwire.MCPToolsQuery) (any, error, bool) {
		calls.Add(1)
		if q.Revision != "" {
			if custom, ok := watchReply.Load().(assistantwire.MCPToolsReply); ok {
				return custom, nil, true
			}
		}
		r := rev.Load().(string)
		return assistantwire.MCPToolsReply{
			Revision:       r,
			Tools:          []proto.Tool{{Name: "tool_" + r}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
		}, nil, true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	q := assistantwire.MCPToolsQuery{SessionID: "s1", Assistant: true, WithVisibility: true}
	check := func(query assistantwire.MCPToolsQuery, want string, delta int32) assistantwire.MCPToolsReply {
		t.Helper()
		before := calls.Load()
		got, err := n.Discover(ctx, query)
		if err != nil || got.Revision != want || calls.Load()-before != delta {
			t.Fatalf("query %+v: got %+v (%v), calls +%d, want %s +%d", query, got, err, calls.Load()-before, want, delta)
		}
		return got
	}
	check(q, "r1", 1)
	rev.Store("r2")
	invalidateDiscovery(t, ctx, hub)
	check(q, "r2", 1)
	watch := q
	watch.Revision = "r2"
	open := &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}
	watchReply.Store(assistantwire.MCPToolsReply{Revision: "r2", Unchanged: true, ToolVisibility: open})
	check(watch, "r2", 1)
	check(q, "r2", 0)
	// A new list refreshes its variant and evicts sibling variants.
	sibling := q
	sibling.Assistant = false
	check(sibling, "r2", 1)
	watchReply.Store(assistantwire.MCPToolsReply{Revision: "r3", Tools: []proto.Tool{{Name: "tool_r3"}}, ToolVisibility: open})
	check(watch, "r3", 1)
	if got := check(q, "r3", 0); len(got.Tools) != 1 || got.Tools[0].Name != "tool_r3" {
		t.Fatalf("stale tools: %+v", got)
	}
	rev.Store("r3")
	check(sibling, "r3", 1)
	// A failed decision evicts without caching the failure.
	watch.Revision = "r3"
	watchReply.Store(assistantwire.MCPToolsReply{Revision: "r4", ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityFailClosed}})
	check(watch, "r4", 1)
	check(q, "r3", 1)
	advance(localext.TTL + time.Second)
	check(q, "r3", 1)
}

func TestDiscoverMCPCacheableInFlightInvalidationRejected(t *testing.T) {
	n, hub := testCatalog(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var calls atomic.Int32
	answerDiscovery(t, hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return assistantwire.MCPToolsReply{
				Revision:       "stale-rev",
				Tools:          []proto.Tool{{Name: "stale_tool"}},
				ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
			}, nil, true
		}
		return assistantwire.MCPToolsReply{
			Revision:       "fresh-rev",
			Tools:          []proto.Tool{{Name: "fresh_tool"}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck, Denylist: []string{"example_api"}},
		}, nil, true
	})

	q := assistantwire.MCPToolsQuery{SessionID: "inflight-sess", Assistant: true, WithVisibility: true}
	oldErr := make(chan error, 1)
	go func() {
		_, err := n.Discover(ctx, q)
		oldErr <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("initial flight did not start")
	}

	invalidateDiscovery(t, ctx, hub)

	// Post-invalidation caller must not join the stale flight and must fetch fresh tools.
	fresh, err := n.Discover(ctx, q)
	if err != nil || fresh.Revision != "fresh-rev" {
		t.Fatalf("post-invalidation discoverMCP = (%+v, %v), want fresh-rev", fresh, err)
	}

	// Unblocking the old flight must reject its response and must not overwrite the fresh cache entry.
	releaseOnce.Do(func() { close(release) })
	if err := <-oldErr; err == nil {
		t.Fatal("stale in-flight cacheable discovery was accepted after invalidation")
	}
	again, err := n.Discover(ctx, q)
	if err != nil || again.Revision != "fresh-rev" || calls.Load() != 2 {
		t.Fatalf("stale flight overwrote cache: (%+v, %v, calls=%d)", again, err, calls.Load())
	}
}

func TestDiscoverMCPCompactWatchRetiresAnOlderCatalogFlight(t *testing.T) {
	n, hub := testCatalog(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var calls atomic.Int32
	answerDiscovery(t, hub, func(_ assistantwire.MCPToolsQuery) (any, error, bool) {
		res := assistantwire.MCPToolsReply{Revision: "disabled", Tools: []proto.Tool{{Name: "legacy_tool"}},
			ToolVisibility: &assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}}
		if calls.Add(1) == 1 {
			close(started)
			<-release
			res.Revision, res.SOTASurface, res.Folding = "enabled", true, true
		}
		return res, nil, true
	})
	q := assistantwire.MCPToolsQuery{SessionID: "s1", Assistant: true, WithVisibility: true, WithSOTASurface: true,
		SOTAClient: &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetAntigravity, BudgetBytes: 26_000}}
	oldResult := make(chan assistantwire.MCPToolsReply, 1)
	go func() {
		res, _ := n.Discover(ctx, q)
		oldResult <- res
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("initial short discovery did not start")
	}
	watch := q
	watch.Revision = "enabled"
	if res, err := n.Discover(ctx, watch); err != nil || res.Revision != "disabled" {
		t.Fatalf("revision-aware watch did not receive the rollback: %v, %v", res.Revision, err)
	}
	releaseOnce.Do(func() { close(release) })
	if res := <-oldResult; res.Revision != "disabled" || res.SOTASurface {
		t.Fatalf("an older flight returned the retired directory: %+v", res)
	}
	if res, err := n.Discover(ctx, q); err != nil || res.Revision != "disabled" || res.SOTASurface || calls.Load() != 2 {
		t.Fatalf("the retired flight overwrote the watch cache: %+v, %v, calls=%d", res, err, calls.Load())
	}
}

func invalidateDiscovery(t *testing.T, ctx context.Context, hub hubConn) {
	t.Helper()
	if err := hub.Call(ctx, assistantwire.NodeMCPVisibilityInvalidate, struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestNegotiatedVisibilityRequiresDecision(t *testing.T) {
	n, hub := testCatalog(t)
	n.managerToolVisibility.Store(true)
	answerDiscovery(t, hub, func(assistantwire.MCPToolsQuery) (any, error, bool) {
		return assistantwire.MCPToolsReply{Revision: "current", Tools: []proto.Tool{{Name: "example_api"}}}, nil, true
	})
	for _, q := range []assistantwire.MCPToolsQuery{
		{SessionID: "session", WithVisibility: true},
		{SessionID: "session", Revision: "prior", WithVisibility: true},
		{VisibilityOnly: true},
	} {
		if reply, err := n.Discover(t.Context(), q); err == nil || len(reply.Tools) != 0 {
			t.Fatalf("missing decision returned tools for %+v: %+v %v", q, reply, err)
		}
	}
	if n.state.SnapshotCount() != 0 || n.Visible(t.Context(), "session", "example_api") {
		t.Fatal("a missing visibility decision supplied a reusable grant")
	}
}
