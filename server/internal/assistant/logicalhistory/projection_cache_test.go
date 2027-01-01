package logicalhistory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"reflect"
	"testing/synctest"
)

type projCacheDevices struct {
	ports.Devices
	mu          sync.RWMutex
	byMachine   map[string][]proto.Session
	complete    map[string]bool
	versions    map[string]uint64
	ver         atomic.Uint64
	versioned   bool
	snapshotOps atomic.Int64
	onSnapshot  func(m string)
}

func (d *projCacheDevices) Canonical(m string) string { return m }

func (d *projCacheDevices) ConnectedAt(string) time.Time { return time.Time{} }

func (d *projCacheDevices) Has(m string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, ok := d.byMachine[m]
	return ok
}

func (d *projCacheDevices) Summary(m string) (devices.Summary, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, ok := d.byMachine[m]
	return devices.Summary{ID: m, Online: true, Reachable: true}, ok
}

func (d *projCacheDevices) Shown(m string) (devices.Shown, bool) {
	return devices.Shown{Listed: true}, true
}

func (d *projCacheDevices) Sessions(m string) ([]proto.Session, bool) {
	d.snapshotOps.Add(1)
	d.mu.RLock()
	defer d.mu.RUnlock()
	rows, ok := d.byMachine[m]
	return slices.Clone(rows), ok
}

func (d *projCacheDevices) AppendSessions(dst []proto.Session, m string) ([]proto.Session, bool) {
	d.snapshotOps.Add(1)
	d.mu.RLock()
	defer d.mu.RUnlock()
	rows, ok := d.byMachine[m]
	return append(dst, rows...), ok
}

func (d *projCacheDevices) Session(m, id string) (proto.Session, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, s := range d.byMachine[m] {
		if s.SessionID == id {
			return s, true
		}
	}
	return proto.Session{}, false
}

func (d *projCacheDevices) AtomicSessionsSnapshot(dst []proto.Session, m string) ([]proto.Session, bool, bool) {
	d.snapshotOps.Add(1)
	if d.onSnapshot != nil {
		d.onSnapshot(m)
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	rows, ok := d.byMachine[m]
	if dst != nil {
		return append(dst, rows...), ok, d.complete[m]
	}
	return slices.Clone(rows), ok, d.complete[m]
}

func (d *projCacheDevices) AtomicFleetSessionsVersion() uint64 {
	if !d.versioned {
		return 0
	}
	return d.ver.Load() + 1
}

func (d *projCacheDevices) AtomicMachineSessionsVersion(m string) uint64 {
	if !d.versioned {
		return 0
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.versions[m] + 1
}

func (d *projCacheDevices) setRows(m string, rows []proto.Session, complete bool) {
	d.mu.Lock()
	if d.byMachine == nil {
		d.byMachine = map[string][]proto.Session{}
		d.versions = map[string]uint64{}
	}
	if d.complete == nil {
		d.complete = map[string]bool{}
	}
	d.byMachine[m] = rows
	d.complete[m] = complete
	d.versions[m]++
	d.ver.Add(1)
	d.mu.Unlock()
}

type projCacheStore struct {
	ports.LogicalConversationStore
	mu   sync.RWMutex
	rows []db.LogicalConversation
}

func (s *projCacheStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.rows), nil
}

type projCacheServices struct {
	DeviceServices
	HistoryFeedServices
	devs ports.Devices
}

func (w *projCacheServices) HistorySignal(string, string, json.RawMessage)           {}
func (w *projCacheServices) SetSessionsFromNode(string, []proto.Session, Projection) {}
func (w *projCacheServices) HistoryWake()                                            {}

func (w *projCacheServices) PhysicalSameMachine(a, b string) bool { return a == b }
func (w *projCacheServices) PhysicalAliases(m string) []string    { return []string{m} }
func (w *projCacheServices) DeviceLayer() ports.Devices           { return w.devs }
func (w *projCacheServices) ForgetSearchRefusals()                {}

func newProjCacheFixture(tb testing.TB, versioned bool, sessionCount int) (*LogicalDevices, *Component, *projCacheDevices, *projCacheStore) {
	tb.Helper()
	base := platformtest.NewBase(tb)
	st := &projCacheStore{
		rows: []db.LogicalConversation{{
			MachineID: "box-a",
			SessionID: "logical-main",
			History:   "logical:h1",
			Segments: []logwire.Segment{{
				ID:        "seg-1",
				Ordinal:   1,
				MachineID: "box-b",
				SessionID: "phys-live",
				State:     "active",
			}},
		}},
	}
	base.SetStore(&struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), st})
	rowsA := make([]proto.Session, sessionCount)
	for i := range rowsA {
		rowsA[i] = proto.Session{
			MachineID: "box-a",
			SessionID: fmt.Sprintf("sess-%03d", i),
			Title:     fmt.Sprintf("Synthetic session %d", i),
			Status:    proto.StatusIdle,
			State:     proto.StateIdle,
		}
	}
	devs := &projCacheDevices{versioned: versioned}
	devs.setRows("box-a", rowsA, true)
	devs.setRows("box-b", []proto.Session{{
		MachineID: "box-b",
		SessionID: "phys-live",
		Assistant: true,
		Title:     "Active logical segment",
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
	}}, true)
	wp := &projCacheServices{devs: devs}
	c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
	ld := NewLogicalDevices(devs, c)
	wp.devs = ld
	return ld, c, devs, st
}

func TestProjectionCacheCoalescesAndInvalidates(t *testing.T) {
	ld, c, devs, st := newProjCacheFixture(t, true, 16)

	// First read computes the projection (box-a physical + box-b completeness check = 2 snapshot ops).
	list1, found, complete, srcComplete, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || !found || !complete || !srcComplete || len(list1) != 17 {
		t.Fatalf("first read = (len=%d found=%v complete=%v src=%v err=%v)", len(list1), found, complete, srcComplete, err)
	}
	opsAfterFirst := devs.snapshotOps.Load()

	// Repeated reads (including with segments tracking) hit cache with zero physical snapshot calls.
	for i := range 8 {
		segs := SegmentGenerations{}
		got, ok, comp, srcComp, err := ld.ReadSessionsSnapshot(nil, "box-a", false, segs)
		if err != nil || !ok || !comp || !srcComp || len(got) != 17 {
			t.Fatalf("cached read %d = (len=%d ok=%v comp=%v src=%v err=%v)", i, len(got), ok, comp, srcComp, err)
		}
		if _, hasSeg := segs["box-b"]; !hasSeg {
			t.Fatalf("cached read %d did not populate segments for box-b", i)
		}
		// Mutating caller-owned result must not corrupt cached snapshot.
		got[0].Title = "mutated-by-caller"
	}
	if devs.snapshotOps.Load() != opsAfterFirst {
		t.Fatalf("cache misses on unchanged state: snapshotOps=%d, want %d", devs.snapshotOps.Load(), opsAfterFirst)
	}

	// Verify caller mutation did not leak into cache.
	check, _, _, _, _ := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if check[0].Title != "Synthetic session 0" {
		t.Fatalf("cached slice mutated by caller: got %q", check[0].Title)
	}

	// Physical session mutation immediately invalidates cache.
	updated := slices.Clone(check[:16])
	updated[0].Title = "Updated physical title"
	devs.setRows("box-a", updated, true)
	afterPhys, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || afterPhys[0].Title != "Updated physical title" {
		t.Fatalf("after physical update got title %q (err=%v)", afterPhys[0].Title, err)
	}

	// LogicalChanged immediately invalidates cache.
	st.mu.Lock()
	st.rows = append(st.rows, db.LogicalConversation{
		MachineID: "box-a",
		SessionID: "logical-second",
		History:   "logical:h2",
		Segments: []logwire.Segment{{
			ID:        "seg-2",
			Ordinal:   1,
			MachineID: "box-b",
			SessionID: "phys-live",
			State:     "active",
		}},
	})
	st.mu.Unlock()
	c.LogicalChanged()
	afterLogical, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || len(afterLogical) != 18 {
		t.Fatalf("after LogicalChanged len=%d, want 18 (err=%v)", len(afterLogical), err)
	}

	// RecentStarts mutation immediately invalidates cache.
	c.logical.recentStarts.Record("box-a", proto.Session{
		SessionID: "recent-1",
		Assistant: true,
		Title:     "Brand new chat",
		UpdatedAt: time.Now(),
	}, time.Now())
	afterRecent, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || len(afterRecent) != 19 {
		t.Fatalf("after RecentStarts.Record len=%d, want 19 (err=%v)", len(afterRecent), err)
	}
	c.ForgetRecentStart("box-a", "recent-1")
	afterForget, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || len(afterForget) != 18 {
		t.Fatalf("after ForgetRecentStart len=%d, want 18 (err=%v)", len(afterForget), err)
	}
}

func TestProjectionCacheSkipsPutOnConcurrentRecentStartMutation(t *testing.T) {
	ld, c, devs, _ := newProjCacheFixture(t, true, 4)

	// Simulate a recentStarts mutation occurring mid-projection (after cacheKey was
	// captured, before projCache.put). The stale projection must not be cached under
	// the old recentVer.
	var injected atomic.Bool
	devs.onSnapshot = func(m string) {
		if m == "box-a" && injected.CompareAndSwap(false, true) {
			c.logical.recentStarts.Record("box-a", proto.Session{
				SessionID: "concurrent-recent",
				Assistant: true,
				Title:     "Concurrent start",
				UpdatedAt: time.Now(),
			}, time.Now())
		}
	}
	_, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil {
		t.Fatalf("first read err=%v", err)
	}
	devs.onSnapshot = nil
	opsBefore := devs.snapshotOps.Load()
	got, _, _, _, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil {
		t.Fatalf("second read err=%v", err)
	}
	if devs.snapshotOps.Load() == opsBefore {
		t.Fatal("stale projection was cached across concurrent recentStarts mutation")
	}
	if !slices.ContainsFunc(got, func(s proto.Session) bool { return s.SessionID == "concurrent-recent" }) {
		t.Fatal("second read missing concurrent recent start")
	}
}

func TestProjectionCacheConcurrentRace(t *testing.T) {
	ld, c, devs, _ := newProjCacheFixture(t, true, 32)
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 80 {
				switch {
				case id == 0 && i%10 == 0:
					c.LogicalChanged()
				case id == 1 && i%10 == 0:
					devs.setRows("box-a", []proto.Session{{SessionID: "updated", Rev: int64(i)}}, true)
				case id%2 == 0:
					rows, _ := ld.SessionsWhere("box-a", func(row *proto.Session) bool { return row.SessionID != "" })
					if len(rows) > 0 {
						rows[0].Title = "Caller edit"
					}
				default:
					_, _, _, _, _ = ld.ReadSessionsSnapshot(nil, "box-a", true, SegmentGenerations{})
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkProjectSessionsCoalesced(b *testing.B) {
	for _, tc := range []struct {
		name      string
		versioned bool
	}{
		{"uncached", false},
		{"coalesced", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ld, c, _, _ := newProjCacheFixture(b, tc.versioned, 100)
			rows, index, err := c.ReadLogicalIndex(false)
			if err != nil {
				b.Fatal(err)
			}
			// Warm once.
			_, _, _, _ = ld.projectSessions(nil, "box-a", rows, index, nil)
			var dst []proto.Session
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				dst, _, _, _ = ld.projectSessions(dst[:0], "box-a", rows, index, nil)
			}
		})
	}
}

func TestProjectionCacheMachineIsolation(t *testing.T) {
	ld, c, devs, st := newProjCacheFixture(t, true, 8)
	devs.setRows("box-c", []proto.Session{{SessionID: "independent"}}, true)
	for _, machine := range []string{"box-a", "box-c"} {
		if _, ok := ld.Sessions(machine); !ok {
			t.Fatalf("missing initial list on %s", machine)
		}
	}

	// Warm the updated machine too. A put must not evict an unrelated root.
	devs.setRows("box-c", []proto.Session{{SessionID: "replacement"}}, true)
	c.NodeEvent("box-c", "sessions.changed", nil)
	c.WaitSessionLists()
	if list, ok := ld.Sessions("box-c"); !ok || len(list) != 1 || list[0].SessionID != "replacement" {
		t.Fatal("stale local projection")
	}
	ops := devs.snapshotOps.Load()
	if list, ok := ld.Sessions("box-a"); !ok || len(list) != 9 || devs.snapshotOps.Load() != ops {
		t.Fatal("an unrelated machine update discarded the cached projection")
	}

	// In contrast, the root on A depends on the active segment on B.
	devs.setRows("box-b", []proto.Session{{SessionID: "phys-live", Title: "New segment title"}}, false)
	list, found, complete, source, err := ld.ReadSessionsSnapshot(nil, "box-a", false, nil)
	if err != nil || !found || complete || !source || len(list) != 9 || list[8].Title != "New segment title" {
		t.Fatalf("cross-machine update lost rows or completeness: %v, %v, %v, %v", found, complete, source, err)
	}
	st.mu.Lock()
	st.rows[0].SessionID = "renamed-root"
	st.mu.Unlock()
	c.logical.index.InvalidateCoalesced()
	list, found = ld.Sessions("box-a")
	if !found || len(list) != 9 || list[8].SessionID != "renamed-root" {
		t.Fatal("a changed logical index must replace the old public identity")
	}
}

func TestProjectionCacheTracksRetiredSubagents(t *testing.T) {
	ld, _, devs, st := newProjCacheFixture(t, true, 0)
	st.rows[0].Segments = append(st.rows[0].Segments, logwire.Segment{
		ID: "previous", MachineID: "box-c", SessionID: "past", State: "retired",
	})
	for _, id := range []string{"first", "second"} {
		devs.setRows("box-c", []proto.Session{{SessionID: "past", Subagents: []proto.Subagent{{ID: id}}}}, true)
		rows, ok := ld.Sessions("box-a")
		if !ok || len(rows) != 1 || len(rows[0].Subagents) != 1 || rows[0].Subagents[0].ID != id {
			t.Fatalf("missing retired subagent %q", id)
		}
	}
}

func TestSessionsWhereProjectsBeforeFiltering(t *testing.T) {
	for _, versioned := range []bool{false, true} {
		ld, c, devs, st := newProjCacheFixture(t, versioned, 0)
		st.rows[0].Segments = append(st.rows[0].Segments, logwire.Segment{
			ID: "old", MachineID: "box-a", SessionID: "private", State: "retired",
		})
		ordinary := proto.Session{SessionID: "ordinary", Title: "Original"}
		ordinary.SetAliases([]string{"old-name"})
		ordinary.SetParentAgentID("private")
		devs.setRows("box-a", []proto.Session{ordinary, {SessionID: "private"}, {SessionID: "skip"}}, true)
		for _, id := range []string{"old-name", "recent"} {
			c.logical.recentStarts.Record("box-a", proto.Session{SessionID: id, Assistant: true}, time.Now())
		}
		all, ok := ld.Sessions("box-a")
		if !ok || len(all) != 4 || all[0].ParentAgentID() != "logical-main" || all[2].SessionID != "logical-main" || all[3].SessionID != "recent" {
			t.Fatal("expected remapped parent, hidden private segment and deduplicated recent start")
		}
		want := []proto.Session{all[0], all[2], all[3]}
		for i := range 3 {
			var seen []proto.Session
			got, found := ld.SessionsWhere("box-a", func(row *proto.Session) bool {
				seen = append(seen, *row)
				return row.SessionID != "skip"
			})
			if !found || !reflect.DeepEqual(seen, all) || !reflect.DeepEqual(got, want) || cap(got) != len(want) {
				t.Fatalf("versioned=%v read=%d: unexpected visit order or matches", versioned, i)
			}
			got[0].Title = "Caller edit"
			got[0].SetAliases([]string{"edited"})
			got[1] = proto.Session{}
		}
		none := func(*proto.Session) bool { return false }
		if got, found := ld.SessionsWhere("box-a", none); !found || len(got) != 0 || cap(got) != 0 {
			t.Fatal("no matches should retain neither rows nor spare capacity")
		}
		if got, found := ld.SessionsWhere("missing", none); found || len(got) != 0 {
			t.Fatal("missing machine reported as known")
		}
	}
}

func BenchmarkLogicalDevicesSessionsWhere(b *testing.B) {
	for _, tc := range []struct {
		name             string
		copyFirst, churn bool
	}{
		{"CopyThenFilter", true, false},
		{"FilterThenCopy", false, false},
		{"FleetInvalidation", true, true},
		{"MachineInvalidation", false, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ld, c, devs, _ := newProjCacheFixture(b, true, 999)
			if rows, ok := ld.Sessions("box-a"); !ok || len(rows) != 1000 {
				b.Fatal("expected one thousand projected sessions")
			}
			keep := func(s *proto.Session) bool {
				return s.SessionID == "sess-000" || s.SessionID == "sess-500" || s.SessionID == "logical-main"
			}
			b.ReportAllocs()
			for b.Loop() {
				if tc.churn {
					devs.setRows("box-c", nil, true)
					c.logical.index.InvalidateCoalesced()
				}
				var got []proto.Session
				if tc.copyFirst {
					if tc.churn {
						// Model the former fleet-wide invalidation on every update.
						c.logical.projCache.Invalidate()
					}
					list, _ := ld.Sessions("box-a")
					got = list[:0]
					for i := range list {
						if keep(&list[i]) {
							got = append(got, list[i])
						}
					}
				} else {
					got, _ = ld.SessionsWhere("box-a", keep)
				}
				if len(got) != 3 {
					b.Fatal("expected three matches")
				}
			}
		})
	}
}

type projectionHub struct{}

func (projectionHub) Notify(string, any) error                     { return nil }
func (projectionHub) Call(context.Context, string, any, any) error { return context.Canceled }

// Load an in-memory handover so the concrete device registry owns the rows,
// with no node connection or database. Run inside a synctest bubble.
func physicalProjection(t *testing.T) (*LogicalDevices, *devices.Devices, devicewire.Config) {
	t.Helper()
	ld, _, _, st := newProjCacheFixture(t, true, 0)
	st.rows = nil
	store := &platformtest.MemStore{}
	rows := []proto.Session{
		{SessionID: "first", Title: "Original"},
		{SessionID: "middle"},
		{SessionID: "last"},
	}
	if err := store.PutSetting(t.Context(), "hub.warm_machines", map[string]any{
		"saved_at": time.Now(),
		"machines": map[string]any{"box-a": map[string]any{"sessions": rows}},
	}); err != nil {
		t.Fatal(err)
	}
	d := devices.New(devices.Options{Hub: projectionHub{}, Store: store, MachineAliases: map[string]string{"legacy": "box-a"}})
	ld.Devices = d
	cfg := devicewire.Config{Machines: []json.RawMessage{json.RawMessage(`{"id":"box-a","kind":"link"}`)}}
	d.Configure(cfg)
	go func() { _ = d.Run(t.Context()) }()
	synctest.Wait()
	return ld, d, cfg
}

func TestSessionsWhereColdPhysicalRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ld, d, _ := physicalProjection(t)
		rows, known := d.Sessions("box-a")
		if !known || len(rows) != 3 {
			t.Fatal("missing physical snapshot")
		}
		visits := 0
		got, known := ld.SessionsWhere("box-a", func(row *proto.Session) bool {
			visits++
			return row.SessionID != "middle"
		})
		if !known || visits != len(rows) || !reflect.DeepEqual(got, []proto.Session{rows[0], rows[2]}) {
			t.Fatalf("unexpected physical result after %d visits", visits)
		}
		got[0].Title = "Caller edit"
		again, _ := d.Sessions("box-a")
		if !reflect.DeepEqual(again, rows) {
			t.Fatal("editing a match changed the physical snapshot")
		}
		none := func(*proto.Session) bool { return false }
		allocs := testing.AllocsPerRun(50, func() {
			if matches, ok := ld.SessionsWhere("box-a", none); !ok || len(matches) != 0 {
				t.Fatal("unexpected zero-match result")
			}
		})
		if allocs != 0 || len(ld.s.logical.projCache.entries) != 0 {
			t.Fatalf("cold reads allocated %v times or populated the projection cache", allocs)
		}
	})
}

func TestProjectionCacheAliasTargetRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ld, d, cfg := physicalProjection(t)
		check := func(wantKnown bool) {
			t.Helper()
			_, known := ld.Sessions("legacy")
			entry, ok := ld.s.logical.projCache.entries["legacy"]
			if !ok || known != wantKnown || entry.known != wantKnown || entry.key.machineVer != d.MachineSessionsVersion("box-a") {
				t.Fatalf("alias projection not refreshed: known=%v cached=%v version=%d", known, entry.known, entry.key.machineVer)
			}
		}
		check(true)
		d.Configure(devicewire.Config{})
		check(false)
		d.Configure(cfg)
		check(true)
	})
}

func TestProjectionCacheIgnoresEmptySegmentMachine(t *testing.T) {
	ld, _, devs, st := newProjCacheFixture(t, true, 1)
	st.rows[0].Segments = append(st.rows[0].Segments, logwire.Segment{ID: "incomplete", SessionID: "old", State: "retired"})
	_, _ = ld.Sessions("box-a")
	ops := devs.snapshotOps.Load()
	_, _ = ld.Sessions("box-a")
	entry, ok := ld.s.logical.projCache.entries["box-a"]
	if _, empty := entry.dependencies[""]; !ok || empty || devs.snapshotOps.Load() != ops {
		t.Fatal("an empty segment machine disabled projection caching")
	}
}
