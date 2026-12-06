package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type logicalSubagentTestStore struct {
	*memLogicalStore
	list []*db.LogicalConversation
}

func newLogicalSubagentTestStore(convs ...*db.LogicalConversation) *logicalSubagentTestStore {
	base := &memLogicalStore{
		Store: newMemHistoryStore(),
		convs: map[[2]string]*db.LogicalConversation{},
	}
	for _, c := range convs {
		base.convs[[2]string{c.MachineID, c.SessionID}] = c
		for _, seg := range c.Segments {
			base.convs[[2]string{seg.MachineID, seg.SessionID}] = c
		}
	}
	return &logicalSubagentTestStore{memLogicalStore: base, list: convs}
}

func (m *logicalSubagentTestStore) LogicalConversations(_ context.Context) ([]db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.LogicalConversation, 0, len(m.list))
	for _, c := range m.list {
		cp := *c
		cp.Segments = append([]conversationlog.Segment(nil), c.Segments...)
		out = append(out, cp)
	}
	return out, nil
}

type subagentTestDevs struct {
	*followTargetDevs
	mu       sync.Mutex
	handlers map[string]func(machine string, raw json.RawMessage) (any, error)
	calls    []struct {
		machine string
		method  string
		raw     string
	}
}

func newSubagentTestDevs() *subagentTestDevs {
	d := &subagentTestDevs{
		followTargetDevs: &followTargetDevs{fleetDevs: newFleetDevs()},
		handlers:         map[string]func(string, json.RawMessage) (any, error){},
	}
	d.add("server", "Server")
	return d
}

func (d *subagentTestDevs) onCall(method string, fn func(machine string, raw json.RawMessage) (any, error)) {
	d.mu.Lock()
	d.handlers[method] = fn
	d.mu.Unlock()
}

func (d *subagentTestDevs) CallNode(_ context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	d.calls = append(d.calls, struct {
		machine string
		method  string
		raw     string
	}{machine: machine, method: method, raw: string(raw)})
	fn := d.handlers[method]
	d.mu.Unlock()
	if fn == nil {
		return nil, fmt.Errorf("unexpected CallNode %s on %s", method, machine)
	}
	res, err := fn(machine, raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func logicalClaudeGeminiClaudeFixture(t *testing.T) (*Service, *fakeHub, *subagentTestDevs, *db.LogicalConversation, *logicalSubagentTestStore) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	f1, f2 := 6, 4
	seg1 := reloadSegment("seg-1", 1, "seg1-claude", "claude", "claude", "retired")
	seg1.SourceHistory = "h1"
	seg1.Offset = 0
	seg1.FrozenEnd = &f1

	seg2 := reloadSegment("seg-2", 2, "seg2-gemini", "agy", "agy", "retired")
	seg2.SourceHistory = "h2"
	seg2.Offset = 6
	seg2.FrozenEnd = &f2

	seg3 := reloadSegment("seg-3", 3, "seg3-claude", "claude", "claude", "active")
	seg3.SourceHistory = "h3"
	seg3.Offset = 10

	segAbandoned := reloadSegment("seg-ab", 4, "seg-abandoned", "claude", "claude", "abandoned")
	segAbandoned.SourceHistory = "h-ab"

	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "seg1-claude",
		Epoch:     3,
		Revision:  300,
		History:   "logical-h3",
		Segments:  []conversationlog.Segment{seg1, seg2, seg3, segAbandoned},
	}

	st := newLogicalSubagentTestStore(conv)
	f := newFakeHub().withMachine()
	rawDevs := newSubagentTestDevs()
	rawDevs.setSessions("server", []proto.Session{
		{
			SessionID: "seg1-claude",
			Assistant: true,
			Agent:     "claude",
			Status:    proto.StatusOffline,
			Subagents: []proto.Subagent{
				{ID: "a1", SessionID: "seg1-claude@a1", ToolUseID: "tu-1", Description: "old sub", Running: false, StartedAt: now.Add(-10 * time.Minute)},
				{ID: "dup", SessionID: "seg1-claude@dup", ToolUseID: "tu-dup-old", Description: "old dup", Running: false, StartedAt: now.Add(-12 * time.Minute)},
			},
		},
		{
			SessionID: "seg2-gemini",
			Assistant: true,
			Agent:     "agy",
			Status:    proto.StatusOffline,
		},
		{
			SessionID: "seg3-claude",
			Assistant: true,
			Agent:     "claude",
			Status:    proto.StatusWorking,
			Subagents: []proto.Subagent{
				{ID: "a3", SessionID: "seg3-claude@a3", ToolUseID: "tu-3", Description: "active sub", Running: true, StartedAt: now.Add(-1 * time.Minute)},
				{ID: "dup", SessionID: "seg3-claude@dup", ToolUseID: "tu-dup-new", Description: "new dup", Running: false, StartedAt: now.Add(-2 * time.Minute)},
			},
		},
		{
			SessionID: "seg-abandoned",
			Assistant: true,
			Agent:     "claude",
			Status:    proto.StatusOffline,
			Subagents: []proto.Subagent{
				{ID: "secret", SessionID: "seg-abandoned@secret", ToolUseID: "tu-secret", Description: "abandoned sub", Running: false, StartedAt: now},
			},
		},
	})

	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	s.devs = &logicalDevices{Devices: rawDevs, s: s}
	s.logicalChanged()
	return s, f, rawDevs, conv, st
}

func TestLogicalSessionMapsAndDeduplicatesSubagentsAcrossSegments(t *testing.T) {
	s, _, rawDevs, conv, _ := logicalClaudeGeminiClaudeFixture(t)

	row, ok := s.devs.Session("server", "seg1-claude")
	if !ok {
		t.Fatal("logical Session not found")
	}
	if row.SessionID != "seg1-claude" {
		t.Fatalf("row.SessionID = %q, want seg1-claude", row.SessionID)
	}
	if len(row.Subagents) != 3 {
		t.Fatalf("got %d subagents (%+v), want 3 (a3, dup from seg3, a1 from seg1; excluding abandoned)", len(row.Subagents), row.Subagents)
	}
	byID := map[string]proto.Subagent{}
	for _, sub := range row.Subagents {
		byID[sub.ID] = sub
	}
	// Active segment subagent mapped to logical ID and projected ToolUseID.
	if a3 := byID["a3"]; a3.SessionID != "seg1-claude@a3" || a3.ToolUseID != "segment:seg-3:tu-3" || !a3.Running {
		t.Fatalf("a3 = %+v", a3)
	}
	// Deduplicated subagent keeps newest (seg3) entry.
	if dup := byID["dup"]; dup.SessionID != "seg1-claude@dup" || dup.Description != "new dup" || dup.ToolUseID != "segment:seg-3:tu-dup-new" {
		t.Fatalf("dup = %+v", dup)
	}
	// Historical retired segment subagent kept with ordinal-1 ToolUseID intact.
	if a1 := byID["a1"]; a1.SessionID != "seg1-claude@a1" || a1.ToolUseID != "tu-1" || a1.Description != "old sub" {
		t.Fatalf("a1 = %+v", a1)
	}
	// Running subagent sorted first.
	if row.Subagents[0].ID != "a3" {
		t.Fatalf("expected running subagent a3 first, got %+v", row.Subagents)
	}
	// Abandoned segment subagent must never appear.
	if _, leaked := byID["secret"]; leaked {
		t.Fatalf("abandoned segment subagent leaked: %+v", row.Subagents)
	}
	// Physical device slice must remain unmodified.
	phys3, _ := rawDevs.Session("server", "seg3-claude")
	if phys3.Subagents[0].SessionID != "seg3-claude@a3" || phys3.Subagents[0].ToolUseID != "tu-3" {
		t.Fatalf("physical seg3 subagent mutated in place: %+v", phys3.Subagents[0])
	}

	// nodeSessionNoDB must also project subagents identically.
	s.refreshLogicalIndex()
	noDB, ok := s.nodeSessionNoDB("server", "seg1-claude")
	if !ok || len(noDB.Subagents) != 3 || noDB.Subagents[0].SessionID != "seg1-claude@a3" {
		t.Fatalf("nodeSessionNoDB subagents = %+v", noDB.Subagents)
	}

	// ClearFloorOrdinal=3 excludes pre-clear segment 1 subagents.
	conv.ClearFloorOrdinal = 3
	s.logicalChanged()
	cleared, ok := s.devs.Session("server", "seg1-claude")
	if !ok || len(cleared.Subagents) != 2 {
		t.Fatalf("after ClearFloorOrdinal=3, subagents = %+v, want 2 (a3, dup)", cleared.Subagents)
	}
	for _, sub := range cleared.Subagents {
		if sub.ID == "a1" {
			t.Fatalf("pre-clear subagent a1 leaked after ClearFloorOrdinal=3")
		}
	}
}

func TestLogicalSubagentCallsRouteAndRespectPrivateSegmentBoundary(t *testing.T) {
	s, _, rawDevs, conv, _ := logicalClaudeGeminiClaudeFixture(t)
	ctx := t.Context()

	rawDevs.onCall(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		sid, _ := p["session_id"].(string)
		switch sid {
		case "seg3-claude@a3":
			return map[string]any{
				"session_id": sid,
				"history":    "sub-h3",
				"items":      []proto.Item{{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "from seg3 a3"}},
			}, nil
		case "seg1-claude@a1":
			return map[string]any{
				"session_id": sid,
				"history":    "sub-h1",
				"items":      []proto.Item{{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "from seg1 a1"}},
			}, nil
		case "seg1-claude@older24h":
			return map[string]any{
				"session_id": sid,
				"history":    "sub-h-old",
				"items":      []proto.Item{{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "from old unlisted subagent"}},
			}, nil
		case "seg-abandoned@secret":
			t.Fatalf("must never probe abandoned segment: %s", sid)
		}
		return nil, fmt.Errorf("subagent %s not found", sid)
	})
	rawDevs.onCall("session.item", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		if sid, _ := p["session_id"].(string); sid == "seg3-claude@a3" {
			return proto.Item{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "full item from seg3"}, nil
		}
		return nil, errors.New("subagent not found")
	})
	var watchLog []string
	for _, m := range []string{"session.watch", "session.unwatch"} {
		method := m
		rawDevs.onCall(method, func(_ string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			sid, _ := p["session_id"].(string)
			watchLog = append(watchLog, method+":"+sid)
			return map[string]any{"ok": true, "session_id": sid}, nil
		})
	}

	// 1. Active segment subagent read routes <logical>@a3 -> seg3-claude@a3 and rewrites reply session_id.
	out, err := s.devs.CallNode(ctx, "server", DeviceSessionItems, json.RawMessage(`{"session_id":"seg1-claude@a3"}`))
	if err != nil {
		t.Fatalf("items seg1-claude@a3: %v", err)
	}
	var got struct {
		SessionID string       `json:"session_id"`
		History   string       `json:"history"`
		Items     []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(out, &got); err != nil || got.SessionID != "seg1-claude@a3" || got.History != "sub-h3" || len(got.Items) != 1 || got.Items[0].Text != "from seg3 a3" {
		t.Fatalf("unexpected items reply: %s", out)
	}

	// 2. session.item routes <logical>@a3 -> seg3-claude@a3.
	itemOut, err := s.devs.CallNode(ctx, "server", "session.item", json.RawMessage(`{"session_id":"seg1-claude@a3","item_id":"i1"}`))
	if err != nil {
		t.Fatalf("session.item seg1-claude@a3: %v", err)
	}
	var full proto.Item
	if err := json.Unmarshal(itemOut, &full); err != nil || full.Text != "full item from seg3" {
		t.Fatalf("unexpected session.item reply: %s", itemOut)
	}

	// 3. Historical retired segment subagent routes <logical>@a1 -> seg1-claude@a1.
	histOut, err := s.devs.CallNode(ctx, "server", DeviceSessionItems, json.RawMessage(`{"session_id":"seg1-claude@a1"}`))
	if err != nil {
		t.Fatalf("items seg1-claude@a1: %v", err)
	}
	if err := json.Unmarshal(histOut, &got); err != nil || got.Items[0].Text != "from seg1 a1" {
		t.Fatalf("unexpected historical subagent reply: %s", histOut)
	}

	// 4. Unlisted older-than-24h subagent probes visible segments newest-to-oldest and finds seg1 without touching abandoned.
	oldOut, err := s.devs.CallNode(ctx, "server", DeviceSessionItems, json.RawMessage(`{"session_id":"seg1-claude@older24h"}`))
	if err != nil {
		t.Fatalf("items seg1-claude@older24h: %v", err)
	}
	if err := json.Unmarshal(oldOut, &got); err != nil || got.Items[0].Text != "from old unlisted subagent" {
		t.Fatalf("unexpected unlisted subagent reply: %s", oldOut)
	}

	// 5. Subagent only on an abandoned segment is never probed and returns not found.
	if _, err := s.devs.CallNode(ctx, "server", DeviceSessionItems, json.RawMessage(`{"session_id":"seg1-claude@secret"}`)); err == nil {
		t.Fatal("expected error for abandoned-only subagent")
	}

	// 6. session.watch / session.unwatch route <logical>@a3 -> seg3-claude@a3 and track Watched().
	wOut, err := s.devs.CallNode(ctx, "server", "session.watch", json.RawMessage(`{"session_id":"seg1-claude@a3","since_seq":2}`))
	if err != nil {
		t.Fatalf("watch seg1-claude@a3: %v", err)
	}
	if !s.devs.Watched("server", "seg1-claude@a3") {
		t.Fatal("expected Watched(server, seg1-claude@a3) == true")
	}
	var wResp map[string]any
	if json.Unmarshal(wOut, &wResp) != nil || wResp["session_id"] != "seg1-claude@a3" {
		t.Fatalf("watch reply leaked physical id: %s", wOut)
	}
	if _, err := s.devs.CallNode(ctx, "server", "session.unwatch", json.RawMessage(`{"session_id":"seg1-claude@a3"}`)); err != nil {
		t.Fatalf("unwatch seg1-claude@a3: %v", err)
	}
	if s.devs.Watched("server", "seg1-claude@a3") {
		t.Fatal("expected Watched(server, seg1-claude@a3) == false after unwatch")
	}
	if len(watchLog) != 2 || watchLog[0] != "session.watch:seg3-claude@a3" || watchLog[1] != "session.unwatch:seg3-claude@a3" {
		t.Fatalf("watchLog = %v", watchLog)
	}

	// 7. Follow on <logical>@a3 routes to seg3-claude@a3; Follow on <physical>@a3 is refused as private_segment.
	if err := s.devs.Follow(ctx, "server", "seg1-claude@a3", true); err != nil {
		t.Fatalf("follow logical subagent: %v", err)
	}
	if err := s.devs.Follow(ctx, "server", "seg1-claude@a3", false); err != nil {
		t.Fatalf("unfollow logical subagent: %v", err)
	}
	if err := s.devs.Follow(ctx, "server", "seg3-claude@a3", true); !isLogicalRefusal(err, "private_segment") {
		t.Fatalf("follow physical subagent err = %v, want private_segment", err)
	}

	// 8. Private segment boundary: direct calls to <physical>@<agent> MUST be refused as private_segment.
	for _, tc := range []struct {
		method string
		body   string
	}{
		{DeviceSessionItems, `{"session_id":"seg3-claude@a3"}`},
		{"session.item", `{"session_id":"seg3-claude@a3","item_id":"i1"}`},
		{"session.watch", `{"session_id":"seg3-claude@a3"}`},
		{"session.unwatch", `{"session_id":"seg3-claude@a3"}`},
		{DeviceSessionItems, `{"session_id":"seg-abandoned@secret"}`},
	} {
		if _, err := s.devs.CallNode(ctx, "server", tc.method, json.RawMessage(tc.body)); !isLogicalRefusal(err, "private_segment") {
			t.Fatalf("%s %s: err = %v, want private_segment", tc.method, tc.body, err)
		}
	}

	// 9. Deleted logical conversation refuses subagent reads with ErrConversationDeleted.
	conv.Deleted = true
	if _, err := s.devs.CallNode(ctx, "server", DeviceSessionItems, json.RawMessage(`{"session_id":"seg1-claude@a3"}`)); !errors.Is(err, db.ErrConversationDeleted) {
		t.Fatalf("deleted conversation subagent err = %v, want ErrConversationDeleted", err)
	}
	conv.Deleted = false

	// 10. Non-logical session subagent passes through unhandled by logicalCall.
	if _, handled, err := s.logicalCall(ctx, "server", DeviceSessionItems, json.RawMessage(`{"session_id":"ordinary-session@a1"}`)); handled || err != nil {
		t.Fatalf("non-logical subagent: handled=%v err=%v, want false, nil", handled, err)
	}
}

func TestLogicalSubagentNodeEventsRemapAndFilter(t *testing.T) {
	s, f, _, _, _ := logicalClaudeGeminiClaudeFixture(t)

	eventsOf := func() []devicewire.NodeEvent {
		f.mu.Lock()
		defer f.mu.Unlock()
		var out []devicewire.NodeEvent
		for _, ev := range f.told {
			if ev.event != devicewire.EventNode {
				continue
			}
			var ne devicewire.NodeEvent
			if json.Unmarshal(ev.params, &ne) == nil {
				out = append(out, ne)
			}
		}
		return out
	}

	// Active segment subagent event: remapped to <logical>@a3, keeping subagent seq/history intact.
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"seg3-claude@a3","history":"sub-h3","from_seq":0,"to_seq":2,"items":[{"id":"x1","seq":1,"role":"assistant","kind":"text","text":"step"}]}`))
	// Historical visible segment subagent event: remapped to <logical>@a1.
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"seg1-claude@a1","history":"sub-h1","from_seq":0,"to_seq":1,"items":[{"id":"x2","seq":1,"role":"assistant","kind":"text","text":"old step"}]}`))
	// Abandoned segment subagent event: dropped.
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"seg-abandoned@secret","history":"sub-ab","items":[]}`))
	// Older duplicate subagent event while seg3 owns "dup": dropped.
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"seg1-claude@dup","history":"sub-dup-old","items":[]}`))

	evs := eventsOf()
	if len(evs) != 2 {
		t.Fatalf("forwarded %d node events (%+v), want 2", len(evs), evs)
	}
	var p0, p1 map[string]any
	_ = json.Unmarshal(evs[0].Params, &p0)
	_ = json.Unmarshal(evs[1].Params, &p1)
	if p0["session_id"] != "seg1-claude@a3" || p0["history"] != "sub-h3" || p0["to_seq"] != float64(2) {
		t.Fatalf("event 0 = %s, want session_id=seg1-claude@a3 with subagent history/seq intact", evs[0].Params)
	}
	if p1["session_id"] != "seg1-claude@a1" || p1["history"] != "sub-h1" {
		t.Fatalf("event 1 = %s, want session_id=seg1-claude@a1", evs[1].Params)
	}
}

// subagentWatchLog records session.watch / session.unwatch calls; watch fails with not-found for the given ids.
func subagentWatchLog(rawDevs *subagentTestDevs, missing ...string) func() []string {
	var mu sync.Mutex
	var log []string
	for _, m := range []string{"session.watch", "session.unwatch"} {
		method := m
		rawDevs.onCall(method, func(_ string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			sid, _ := p["session_id"].(string)
			mu.Lock()
			log = append(log, method+":"+sid)
			mu.Unlock()
			for _, id := range missing {
				if method == "session.watch" && sid == id {
					return nil, fmt.Errorf("subagent %s not found", sid)
				}
			}
			return map[string]any{"ok": true, "session_id": sid}, nil
		})
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), log...)
	}
}

func hasString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func subagentFollowCalls(rawDevs *subagentTestDevs) []followTargetCall {
	rawDevs.followTargetDevs.mu.Lock()
	defer rawDevs.followTargetDevs.mu.Unlock()
	return append([]followTargetCall(nil), rawDevs.followTargetDevs.calls...)
}

func hasFollow(calls []followTargetCall, session string, on bool) bool {
	for _, c := range calls {
		if c.machine == "server" && c.session == session && c.on == on {
			return true
		}
	}
	return false
}

func TestLogicalSubagentWatchAndFollowReleaseSupersededTarget(t *testing.T) {
	s, _, rawDevs, _, _ := logicalClaudeGeminiClaudeFixture(t)
	ctx := t.Context()
	watchLog := subagentWatchLog(rawDevs)

	// a1 is listed only by retired seg1, so the first watch and follow bind there.
	if _, err := s.devs.CallNode(ctx, "server", "session.watch", json.RawMessage(`{"session_id":"seg1-claude@a1"}`)); err != nil {
		t.Fatalf("watch seg1-claude@a1: %v", err)
	}
	if err := s.devs.Follow(ctx, "server", "seg1-claude@a1", true); err != nil {
		t.Fatalf("follow seg1-claude@a1: %v", err)
	}

	// The active segment now lists a1 too, so the next watch and follow bind to seg3 and release seg1.
	rows, _ := rawDevs.Sessions("server")
	for i := range rows {
		if rows[i].SessionID == "seg3-claude" {
			rows[i].Subagents = append(rows[i].Subagents, proto.Subagent{ID: "a1", SessionID: "seg3-claude@a1", Running: true})
		}
	}
	rawDevs.setSessions("server", rows)
	if _, err := s.devs.CallNode(ctx, "server", "session.watch", json.RawMessage(`{"session_id":"seg1-claude@a1"}`)); err != nil {
		t.Fatalf("rewatch seg1-claude@a1: %v", err)
	}
	if err := s.devs.Follow(ctx, "server", "seg1-claude@a1", true); err != nil {
		t.Fatalf("refollow seg1-claude@a1: %v", err)
	}

	want := []string{"session.watch:seg1-claude@a1", "session.watch:seg3-claude@a1", "session.unwatch:seg1-claude@a1"}
	if got := watchLog(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("watch log = %v, want %v", got, want)
	}
	follows := subagentFollowCalls(rawDevs)
	if !hasFollow(follows, "seg3-claude@a1", true) || !hasFollow(follows, "seg1-claude@a1", false) {
		t.Fatalf("follow calls = %+v, want seg3 followed and superseded seg1 unfollowed", follows)
	}
}

func TestLogicalRebindMovesSubagentWatchesOffRetiredSegment(t *testing.T) {
	s, f, rawDevs, conv, st := logicalClaudeGeminiClaudeFixture(t)
	ctx := t.Context()
	watchLog := subagentWatchLog(rawDevs, "seg5-claude@a1")

	if _, err := s.devs.CallNode(ctx, "server", "session.watch", json.RawMessage(`{"session_id":"seg1-claude@a3","since_seq":7}`)); err != nil {
		t.Fatalf("watch seg1-claude@a3: %v", err)
	}
	if err := s.devs.Follow(ctx, "server", "seg1-claude@a3", true); err != nil {
		t.Fatalf("follow seg1-claude@a3: %v", err)
	}
	if _, err := s.devs.CallNode(ctx, "server", "session.watch", json.RawMessage(`{"session_id":"seg1-claude@a1"}`)); err != nil {
		t.Fatalf("watch seg1-claude@a1: %v", err)
	}

	// Switch: seg3 retires and seg5 becomes the active segment, carrying a3 over.
	f3 := 4
	seg5 := reloadSegment("seg-5", 5, "seg5-claude", "claude", "claude", "active")
	seg5.SourceHistory = "h5"
	seg5.Offset = 14
	st.mu.Lock()
	conv.Segments[2].State = "retired"
	conv.Segments[2].FrozenEnd = &f3
	conv.Segments = append(conv.Segments, seg5)
	conv.Epoch = 5
	st.convs[[2]string{"server", "seg5-claude"}] = conv
	st.mu.Unlock()
	rows, _ := rawDevs.Sessions("server")
	rows = append(rows, proto.Session{
		SessionID: "seg5-claude",
		Assistant: true,
		Agent:     "claude",
		Status:    proto.StatusWorking,
		Subagents: []proto.Subagent{{ID: "a3", SessionID: "seg5-claude@a3", Running: true}},
	})
	rawDevs.setSessions("server", rows)
	s.logicalChanged()

	var replay map[string]any
	rawDevs.onCall("session.watch", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		sid, _ := p["session_id"].(string)
		if sid == "seg5-claude@a3" {
			replay = p
		}
		if sid == "seg5-claude@a1" {
			return nil, fmt.Errorf("subagent %s not found", sid)
		}
		return map[string]any{"ok": true, "session_id": sid}, nil
	})
	s.logicalRebind(ctx, conv)

	got := watchLog()
	for _, want := range []string{"session.unwatch:seg3-claude@a3", "session.unwatch:seg1-claude@a1"} {
		if !hasString(got, want) {
			t.Fatalf("watch log = %v, missing %s", got, want)
		}
	}
	if replay == nil || replay["since_seq"] != float64(0) {
		t.Fatalf("replayed watch on seg5-claude@a3 = %v, want since_seq 0", replay)
	}
	follows := subagentFollowCalls(rawDevs)
	if !hasFollow(follows, "seg3-claude@a3", false) || !hasFollow(follows, "seg5-claude@a3", true) {
		t.Fatalf("follow calls = %+v, want seg3 unfollowed and seg5 followed", follows)
	}
	if !s.devs.Watched("server", "seg1-claude@a3") {
		t.Fatal("rebound subagent watch seg1-claude@a3 lost")
	}
	if s.devs.Watched("server", "seg1-claude@a1") {
		t.Fatal("subagent watch the active segment refused must be dropped")
	}

	// Live events now come from seg5; the retired seg3 copy is dropped.
	f.mu.Lock()
	f.told = nil
	f.mu.Unlock()
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"seg5-claude@a3","history":"sub-h5","from_seq":0,"to_seq":1,"items":[]}`))
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"seg3-claude@a3","history":"sub-h3","from_seq":0,"to_seq":1,"items":[]}`))
	f.mu.Lock()
	defer f.mu.Unlock()
	var forwarded []string
	for _, ev := range f.told {
		var ne devicewire.NodeEvent
		if ev.event == devicewire.EventNode && json.Unmarshal(ev.params, &ne) == nil {
			var p map[string]any
			_ = json.Unmarshal(ne.Params, &p)
			forwarded = append(forwarded, fmt.Sprint(p["session_id"], "/", p["history"]))
		}
	}
	if len(forwarded) != 1 || forwarded[0] != "seg1-claude@a3/sub-h5" {
		t.Fatalf("forwarded subagent events = %v, want only seg5's as seg1-claude@a3", forwarded)
	}
}
