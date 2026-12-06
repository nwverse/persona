//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var errLogicalIndexTestRead = errors.New("logical index test read failed")

type logicalIndexTestStore struct {
	*fleetMem
	logicalConversationStore
	failNext          atomic.Bool
	fail              atomic.Bool
	failAfterDeadline atomic.Bool
}

func (st *logicalIndexTestStore) LogicalConversations(ctx context.Context) ([]db.LogicalConversation, error) {
	if st.failNext.Swap(false) || st.fail.Load() {
		if _, hasDeadline := ctx.Deadline(); st.failAfterDeadline.Load() && hasDeadline {
			<-ctx.Done()
			// Include the time the store takes to return after the deadline.
			time.Sleep(time.Millisecond)
		}
		return nil, errLogicalIndexTestRead
	}
	return st.logicalConversationStore.LogicalConversations(ctx)
}

func newLogicalIndexFleet(t *testing.T, apart bool) (*fleetTest, *logicalIndexTestStore, *logBuffer) {
	t.Helper()
	backend := &logicalExecutionMemStore{convs: []db.LogicalConversation{{
		MachineID: "mac", SessionID: "logical", Epoch: 2, Revision: 8,
		Segments: []conversationlog.Segment{
			placeholderSegment("old", 1, "mac", "logical", "claude", "retired"),
			placeholderSegment("active", 2, "mac", "segment", "claude", "active"),
		},
	}}}
	st := &logicalIndexTestStore{fleetMem: newFleetMem(), logicalConversationStore: backend}
	f, d, logs := newFakeHub(), newFleetDevs(), new(logBuffer)
	f.hello.ArchivedApart = apart
	d.add("mac", "Mac")
	d.setSessions("mac", []proto.Session{
		{SessionID: "offline", Agent: "claude", Status: proto.StatusOffline},
		{SessionID: "idle", Agent: "claude", Status: proto.StatusIdle},
		{SessionID: "segment", Agent: "claude", Status: proto.StatusIdle},
	})
	s := New(Options{Hub: f, Store: func() Store { return st }, Devices: d, Logf: logs.logf})
	return &fleetTest{t: t, s: s, d: d, f: f, st: st.fleetMem}, st, logs
}

func expireLogicalIndex(s *Service) {
	s.logical.mu.Lock()
	defer s.logical.mu.Unlock()
	s.logical.at = time.Now().Add(-logicalIndexMaxStale)
}

func TestLogicalIndexOutage(t *testing.T) {
	synctest.Test(t, testLogicalIndexOutage)
}

func testLogicalIndexOutage(t *testing.T) {
	ft, store, logs := newLogicalIndexFleet(t, false)
	s := ft.s
	const failurePrefix = "logical conversation index read failed"
	checkLogs := func(failed, recovered int) {
		t.Helper()
		got := logs.String()
		if strings.Count(got, failurePrefix) != failed ||
			strings.Count(got, "logical conversation index reads recovered") != recovered {
			t.Fatalf("want %d failure and %d recovery logs, got %s", failed, recovered, got)
		}
	}
	checkLastFailure := func(timing, fallback string) {
		t.Helper()
		got := logs.String()
		want := failurePrefix + " after " + timing + ": " + errLogicalIndexTestRead.Error() + "; " + fallback + "\n"
		if i := strings.LastIndex(got, failurePrefix); i < 0 || !strings.HasPrefix(got[i:], want) {
			t.Fatalf("want last failure log %q, got %s", want, got)
		}
	}
	// Force cold-cache behavior even if service initialization warmed the index.
	s.logical.mu.Lock()
	s.logical.rows, s.logical.index, s.logical.at = nil, nil, time.Time{}
	s.logical.mu.Unlock()
	store.fail.Store(true)
	for range 2 {
		if _, _, err := s.logicalIndex(); !errors.Is(err, errLogicalIndexTestRead) {
			t.Fatalf("cold cache read returned %v", err)
		}
	}
	checkLogs(1, 0)
	checkLastFailure("0s (deadline: false)", "no index to show")

	store.fail.Store(false)
	_, first, err := s.logicalIndex()
	root, segment := [2]string{"mac", "logical"}, [2]string{"mac", "segment"}
	if err != nil || first[root] == nil || first[root] != first[segment] {
		t.Fatalf("first good index = %v, %v", first, err)
	}
	checkLogs(1, 1)
	s.logical.mu.Lock()
	lastRead := s.logical.at
	s.logical.mu.Unlock()

	time.Sleep(250 * time.Millisecond) // give the still-fresh index an age distinct from the read duration
	store.fail.Store(true)
	store.failAfterDeadline.Store(true)
	s.logicalChanged() // the fresh index must be reread, and its age must survive invalidation
	for range 2 {
		rows, index, err := s.logicalIndex()
		if err != nil || len(rows) != 1 || index[root] != first[root] || index[segment] != first[segment] {
			t.Fatalf("last good index = %v, %v, %v", rows, index, err)
		}
	}
	store.failAfterDeadline.Store(false)
	if _, _, err := s.readLogicalIndex(false); !errors.Is(err, errLogicalIndexTestRead) {
		t.Fatalf("strict read returned %v", err)
	}
	if _, ok := s.devs.Session("mac", "logical"); ok {
		t.Fatal("single-session read used the last good index")
	}
	s.logical.mu.Lock()
	afterFailure := s.logical.at
	s.logical.mu.Unlock()
	if !afterFailure.Equal(lastRead) {
		t.Fatalf("a failed read changed the age of the last good index: %v → %v", lastRead, afterFailure)
	}
	checkLogs(2, 1)
	checkLastFailure("2.001s (deadline: true)", "showing the last index read 2.251s ago")
	expireLogicalIndex(s)
	for range 2 {
		if _, _, err := s.logicalIndex(); !errors.Is(err, errLogicalIndexTestRead) {
			t.Fatalf("expired index read returned %v", err)
		}
	}
	_, cached := s.logicalIndexCached()
	if cached[root] != first[root] {
		t.Fatal("read error discarded the index used by memory-only callers")
	}
	checkLogs(2, 1)

	store.fail.Store(false)
	_, recovered, err := s.logicalIndex()
	if err != nil || recovered[root] == nil || recovered[root] == first[root] {
		t.Fatalf("recovery did not load a new index: %v, %v", recovered, err)
	}
	s.logicalChanged()
	if _, _, err := s.logicalIndex(); err != nil {
		t.Fatal(err)
	}
	checkLogs(2, 2)

	expireLogicalIndex(s)
	store.fail.Store(true)
	if _, _, err := s.logicalIndex(); !errors.Is(err, errLogicalIndexTestRead) {
		t.Fatalf("first failed read with an expired index returned %v", err)
	}
	checkLogs(3, 2)
	checkLastFailure("0s (deadline: false)", "no index to show")
}

func TestFleetLogicalIndexTransientRead(t *testing.T) {
	for _, mode := range []struct {
		name  string
		apart bool
	}{{"whole", false}, {"archived_apart", true}} {
		t.Run(mode.name, func(t *testing.T) {
			ft, store, _ := newLogicalIndexFleet(t, mode.apart)
			s := ft.s
			before := s.publishList("mac")
			assertLogicalIndexFleetRows(t, before)
			published := ft.lastList("mac")
			assertLogicalIndexFleetRows(t, published)
			sent, archived := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived))

			s.logicalChanged()
			store.failNext.Store(true)
			sameRowsJSON(t, "publish during failed read", s.publishList("mac"), before)
			if store.failNext.Load() {
				t.Fatal("publish did not attempt an index read")
			}
			sameRowsJSON(t, "publish after recovery", s.publishList("mac"), before)

			live := s.decoratedInto("mac", nil)
			assertLogicalIndexFleetRows(t, live)
			s.logicalChanged()
			store.failNext.Store(true)
			got := s.decoratedInto("mac", slices.Clone(live))
			sameRowsJSON(t, "live round during failed read", got, live)
			if store.failNext.Load() {
				t.Fatal("live round did not attempt an index read")
			}
			sameRowsJSON(t, "live round after recovery", s.decoratedInto("mac", got), live)
			sameRowsJSON(t, "publish after live round", s.publishList("mac"), before)
			sameRowsJSON(t, "list at the hub", ft.lastList("mac"), published)
			if n, a := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived)); n != sent || a != archived {
				t.Fatalf("a transient read changed the publication counts: sessions %d → %d, archived %d → %d", sent, n, archived, a)
			}
		})
	}
}

func TestFleetLogicalIndexUnknownRead(t *testing.T) {
	for _, mode := range []struct {
		name  string
		apart bool
	}{{"whole", false}, {"archived_apart", true}} {
		t.Run(mode.name, func(t *testing.T) {
			ft, store, _ := newLogicalIndexFleet(t, mode.apart)
			s := ft.s
			if mode.apart {
				old := proto.Session{MachineID: "mac", SessionID: "archived", Agent: "claude"}
				if err := store.PutSetting(context.Background(), agentArchivesKey, map[string]agentArchive{
					runtimeListID("mac", "archived"): {Session: archiveSnapshot(old), Archived: true},
				}); err != nil {
					t.Fatal(err)
				}
			}
			before := s.publishList("mac")
			assertLogicalIndexFleetRows(t, before)
			live := s.decoratedInto("mac", nil)
			sent, archived := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived))

			expireLogicalIndex(s)
			store.fail.Store(true)
			checkMarks := func(step string) {
				t.Helper()
				s.fleet.mu.Lock()
				defer s.fleet.mu.Unlock()
				for _, row := range before {
					mark := s.fleet.stateSince[[2]string{"mac", row.SessionID}]
					if mark.state != row.State || !mark.at.Equal(row.StateSince) {
						t.Fatalf("%s changed %s's mark to %+v", step, row.SessionID, mark)
					}
				}
			}
			if list, known := s.publishListAtArchiveMark("mac"); known || len(list) != 0 {
				t.Fatalf("publication treated an unknown read as known: %t, %v", known, list)
			}
			checkMarks("publish")
			if got := s.decoratedInto("mac", live); len(got) != 0 {
				t.Fatalf("live round used expired rows: %v", got)
			}
			checkMarks("live round")
			if _, err := s.listedSessions(context.Background(), "mac"); !errors.Is(err, errUnknownSessionList) {
				t.Fatalf("listedSessions returned %v for an unknown list", err)
			}
			checkMarks("listedSessions")
			if _, _, err := s.archivedInventory(context.Background(), "mac"); !errors.Is(err, errUnknownSessionList) {
				t.Fatalf("archivedInventory returned %v for an unknown list", err)
			}
			checkMarks("archivedInventory")
			s.fleet.mu.Lock()
			s.fleet.screenAnswered = map[string]answeredScreen{"screen": {machine: "mac", session: "idle"}}
			s.fleet.mu.Unlock()
			s.sessionsChanged("mac")
			s.fleet.mu.Lock()
			_, keptScreen := s.fleet.screenAnswered["screen"]
			s.fleet.mu.Unlock()
			if !keptScreen {
				t.Fatal("an unknown list cleared the screen answer guard")
			}
			if n, a := len(ft.toldOf(assistantwire.EventFleetSessions)), len(ft.toldOf(assistantwire.EventFleetArchived)); n != sent || a != archived {
				t.Fatalf("published an unknown list: sessions %d → %d, archived %d → %d", sent, n, archived, a)
			}

			store.fail.Store(false)
			ft.d.setSessions("mac", []proto.Session{
				{SessionID: "idle", Agent: "claude", Status: proto.StatusWorking},
				{SessionID: "segment", Agent: "claude", Status: proto.StatusIdle},
			})
			after := s.publishList("mac")
			if len(after) != 2 || len(ft.toldOf(assistantwire.EventFleetSessions)) != sent+1 {
				t.Fatal("the first good changed list was not published")
			}
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			if _, ok := s.fleet.stateSince[[2]string{"mac", "offline"}]; ok {
				t.Fatal("successful removal kept the removed session's mark")
			}
			for _, row := range before {
				mark := s.fleet.stateSince[[2]string{"mac", row.SessionID}]
				switch row.SessionID {
				case "idle":
					if mark.state != proto.StateWorking || !mark.at.After(row.StateSince) {
						t.Fatalf("a real state change did not advance the mark: %+v", mark)
					}
				case "logical":
					if mark.state != row.State || !mark.at.Equal(row.StateSince) {
						t.Fatalf("recovery changed a surviving row's mark: %+v", mark)
					}
				}
			}
		})
	}
}

func assertLogicalIndexFleetRows(t *testing.T, rows []proto.Session) {
	t.Helper()
	seen := map[string]string{}
	for _, row := range rows {
		if row.StateSince.IsZero() {
			t.Fatalf("no state_since for %s", row.SessionID)
		}
		seen[row.SessionID] = row.State
	}
	if len(rows) != 3 || seen["offline"] != proto.StateOffline || seen["idle"] != proto.StateIdle || seen["logical"] == "" {
		t.Fatalf("want offline, idle and projected logical rows, got %v", seen)
	}
}

func TestFleetLogicalIndexRemovedMachine(t *testing.T) {
	for _, logical := range []bool{false, true} {
		name := "physical"
		if logical {
			name = "logical_projection"
		}
		t.Run(name, func(t *testing.T) {
			var ft *fleetTest
			if logical {
				ft, _, _ = newLogicalIndexFleet(t, true)
			} else {
				ft = newFleetTest(t)
			}
			ft.d.add("gone", "Gone")
			ft.d.setSessions("gone", []proto.Session{{SessionID: "idle", Agent: "claude", Status: proto.StatusIdle}})
			s := ft.s
			if got := s.publishList("gone"); len(got) != 1 {
				t.Fatalf("initial list length = %d", len(got))
			}
			live := s.decoratedInto("gone", nil)
			sent := len(ft.toldOf(assistantwire.EventFleetSessions))
			ft.d.mu.Lock()
			delete(ft.d.machines, "gone")
			ft.d.order = slices.DeleteFunc(ft.d.order, func(id string) bool { return id == "gone" })
			ft.d.mu.Unlock()
			s.decoratedInto("gone", live)
			s.fleet.mu.Lock()
			_, marked := s.fleet.stateSince[[2]string{"gone", "idle"}]
			s.fleet.mu.Unlock()
			if marked {
				t.Fatal("live round kept a mark from a removed machine")
			}
			if got, known := s.publishListAtArchiveMark("gone"); !known || len(got) != 0 {
				t.Fatalf("removed machine list = %v, known = %t", got, known)
			}
			if got := ft.lastList("gone"); len(got) != 0 || len(ft.toldOf(assistantwire.EventFleetSessions)) != sent+1 {
				t.Fatalf("a removed machine's list was not cleared at the hub: %v", got)
			}
		})
	}
}

type unknownSessionListDevices struct {
	*fleetDevs
	unknown atomic.Bool
}

func (d *unknownSessionListDevices) Sessions(machine string) ([]proto.Session, bool) {
	if d.unknown.Load() {
		return nil, false
	}
	return d.fleetDevs.Sessions(machine)
}

func (d *unknownSessionListDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	if d.unknown.Load() {
		return dst, false
	}
	return d.fleetDevs.AppendSessions(dst, machine)
}

func TestFleetUnknownDeviceSessionList(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	d := &unknownSessionListDevices{fleetDevs: ft.d}
	s.devs = d
	ft.d.setSessions("mac", []proto.Session{{SessionID: "idle", Agent: "claude", Status: proto.StatusIdle}})
	before := s.publishList("mac")
	if len(before) != 1 || before[0].StateSince.IsZero() {
		t.Fatalf("initial list = %v", before)
	}
	d.unknown.Store(true)
	if got, known := s.publishListAtArchiveMark("mac"); known || len(got) != 0 {
		t.Fatalf("unknown device list = %v, known = %t", got, known)
	}
	if got := s.decoratedInto("mac", slices.Clone(before)); len(got) != 0 {
		t.Fatalf("unknown append supplied %d rows", len(got))
	}
	d.unknown.Store(false)
	sameRowsJSON(t, "recovered device list", s.publishList("mac"), before)
	if got := len(ft.toldOf(assistantwire.EventFleetSessions)); got != 1 {
		t.Fatalf("told %d lists, want 1", got)
	}
}
