//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPublishedStateMarksIgnoreReads(t *testing.T) {
	const machine = "mac"
	reads := []struct {
		name string
		read func(*testing.T, *Service) []proto.Session
	}{
		{"decoratedInto", func(_ *testing.T, s *Service) []proto.Session {
			kept := map[string][]proto.Session{machine: make([]proto.Session, 0, 2)}
			s.fleetInputsInto(kept)
			return kept[machine]
		}},
		{"decorated", func(_ *testing.T, s *Service) []proto.Session {
			return s.decorated(machine)
		}},
		{"decoratedApart", func(_ *testing.T, s *Service) []proto.Session {
			shown, _ := s.decoratedApart(machine, s.archiveMark())
			return shown
		}},
		{"listedSessions", func(t *testing.T, s *Service) []proto.Session {
			rows, err := s.listedSessions(context.Background(), machine)
			if err != nil {
				t.Fatal(err)
			}
			return rows
		}},
		{"listedSession", func(t *testing.T, s *Service) []proto.Session {
			var rows []proto.Session
			for _, id := range []string{"changed", "new"} {
				row, ok := s.listedSession(machine, id)
				if !ok {
					t.Fatalf("missing %s", id)
				}
				rows = append(rows, row)
			}
			return rows
		}},
		{"todoRunSessions", func(t *testing.T, s *Service) []proto.Session {
			rows, err := s.todoRunSessions(context.Background(), machine, map[string]bool{"changed": true, "new": true, "absent": true})
			if err != nil {
				t.Fatal(err)
			}
			return rows
		}},
		{"foldSeedMachine", func(t *testing.T, s *Service) []proto.Session {
			entries := s.foldSeedMachine(machine)
			if len(entries) != 2 || entries[0].sessionID != "changed" || entries[0].state != proto.StateWorking || entries[1].sessionID != "new" {
				t.Fatalf("fold seed did not see the transient rows: %+v", entries)
			}
			return nil // fold entries do not keep StateSince
		}},
		{"incompleteWithPublishOption", func(_ *testing.T, s *Service) []proto.Session {
			return s.decorateInventory(machine, s.nodeSessions(machine), false, markPublishedStates)
		}},
	}
	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			s := ft.s
			stable := []proto.Session{{SessionID: "changed", Status: proto.StatusIdle}, {SessionID: "absent", Status: proto.StatusOffline}}
			ft.d.setSessions(machine, stable)
			s.publishListAtArchiveMark(machine)
			first := ft.lastList(machine)
			if len(first) != len(stable) {
				t.Fatalf("first publish told %d rows, want %d", len(first), len(stable))
			}
			marks := maps.Clone(s.fleet.stateSince)
			if len(marks) != len(stable) {
				t.Fatalf("first publish kept %d marks, want %d", len(marks), len(stable))
			}
			s.fleet.hooked = map[[2]string]bool{{machine, "absent"}: true}
			ft.d.setSessions(machine, []proto.Session{{SessionID: "changed", Status: proto.StatusWorking}, {SessionID: "new", Status: proto.StatusIdle}})
			before := time.Now()
			rows := tc.read(t, s)
			after := time.Now()
			if tc.name != "foldSeedMachine" {
				if len(rows) != 2 || rows[0].SessionID != "changed" || rows[0].State != proto.StateWorking || rows[1].SessionID != "new" {
					t.Fatalf("read did not see the transient rows: %+v", rows)
				}
				if !rows[0].StateSince.Equal(first[0].StateSince) {
					t.Fatalf("read used %v for a marked row, want published %v", rows[0].StateSince, first[0].StateSince)
				}
				if got := rows[1].StateSince; got.Before(before) || got.After(after) {
					t.Fatalf("unmarked row's read time %v is outside [%v, %v]", got, before, after)
				}
			}
			if !maps.Equal(s.fleet.stateSince, marks) || !s.hasHooks(machine, stable[1]) {
				t.Errorf("read altered published marks or lost a hook flag: %v / %v", s.fleet.stateSince, s.fleet.hooked)
			}
			if got := len(ft.toldOf(assistantwire.EventFleetSessions)); got != 1 {
				t.Fatalf("read sent a session list: %d publishes, want 1", got)
			}
			ft.d.setSessions(machine, stable)
			again := s.publishListAtArchiveMark(machine)
			if len(again) != len(first) {
				t.Fatalf("next publish has %d rows, want %d", len(again), len(first))
			}
			for i, row := range again {
				if row.SessionID != first[i].SessionID || row.State != first[i].State || !row.StateSince.Equal(first[i].StateSince) {
					t.Errorf("row %s after read: %s at %v, want %s %s at %v", row.SessionID, row.State, row.StateSince,
						first[i].SessionID, first[i].State, first[i].StateSince)
				}
			}
			if got := len(ft.toldOf(assistantwire.EventFleetSessions)); got != 1 {
				t.Errorf("unchanged list was sent again: %d publishes, want 1", got)
			}
		})
	}
}

func TestPublishedStateMarksTrackPublish(t *testing.T) {
	for _, apart := range []bool{false, true} {
		t.Run(fmt.Sprintf("archivedApart=%t", apart), func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			ft.f.setHello(func(h *Hello) { h.ArchivedApart = apart })
			ft.d.setSessions("mac", []proto.Session{{SessionID: "changed", Status: proto.StatusIdle}, {SessionID: "gone", Status: proto.StatusOffline}})
			ft.s.publishListAtArchiveMark("mac")
			first := ft.lastList("mac")
			if len(first) != 2 || first[0].StateSince.IsZero() {
				t.Fatalf("first publish: %+v", first)
			}
			gone := [2]string{"mac", "gone"}
			ft.s.fleet.hooked = map[[2]string]bool{gone: true}
			if _, ok := ft.s.fleet.stateSince[gone]; !ok {
				t.Fatal("first publish did not mark gone")
			}
			ft.d.setSessions("mac", []proto.Session{{SessionID: "changed", Status: proto.StatusWorking}})
			ft.s.publishListAtArchiveMark("mac")
			latest := ft.lastList("mac")
			if len(latest) != 1 || latest[0].State != proto.StateWorking || !latest[0].StateSince.After(first[0].StateSince) {
				t.Fatalf("state change after %v: %+v", first[0].StateSince, latest)
			}
			if _, ok := ft.s.fleet.stateSince[gone]; ok || ft.s.hasHooks("mac", first[1]) {
				t.Fatal("publish kept a removed session's mark or hook flag")
			}
		})
	}
}

func TestPublishedStateMarkLog(t *testing.T) {
	var logs []string
	s := &Service{logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
	appendRows := func(rows []proto.Session, prefix, state string, count int) []proto.Session {
		for i := range count {
			rows = append(rows, proto.Session{SessionID: fmt.Sprintf("%s%d", prefix, i), State: state})
		}
		return rows
	}
	stable := appendRows(nil, "same", proto.StateIdle, 4)
	base := appendRows(slices.Clone(stable), "move", proto.StateIdle, 7)
	base = appendRows(base, "gone", proto.StateIdle, 8)
	next := appendRows(slices.Clone(stable), "move", proto.StateWorking, 7)
	next = appendRows(next, "new", proto.StateIdle, 5)
	burst := appendRows(nil, "burst", proto.StateIdle, 20)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.markStates("mac", base, at.Add(-time.Second))                // 19 changes are below the threshold
	s.fillStateMarks("mac", burst, at.Add(-time.Second), false)    // a large internal read is silent
	s.markStates("mac", next, at)                                  // exactly 20 changes in total
	s.markStates("mac", base, at.Add(30*time.Second))              // suppressed for this machine
	s.markStates("other", burst, at.Add(30*time.Second))           // rate limit is per machine
	s.markStates("mac", next, at.Add(time.Minute-time.Nanosecond)) // still suppressed
	s.markStates("mac", base, at.Add(time.Minute))                 // exactly one minute since the last log
	s.markStates("other", nil, at.Add(90*time.Second))             // a complete empty list can delete a whole batch
	want := []string{
		"fleet state marks: machine=mac rows=16 moved=7 created=5 deleted=8",
		"fleet state marks: machine=other rows=20 moved=0 created=20 deleted=0",
		"fleet state marks: machine=mac rows=19 moved=7 created=8 deleted=5",
		"fleet state marks: machine=other rows=0 moved=0 created=0 deleted=20",
	}
	if !slices.Equal(logs, want) {
		t.Fatalf("logged %q, want %q", logs, want)
	}
}

func TestWaitKeyUsesPublishedStateMarks(t *testing.T) {
	s := newFleetTestNoStore(t).s
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{MachineID: "mac", SessionID: "run", State: proto.StateNeedsYou, StateSince: at.Add(time.Second)}
	if got := s.waitKey("mac", "run", row); got != "" {
		t.Fatalf("unpublished wait got key %q", got)
	}
	s.fleet.interactions = map[string]*pending{"card": {ix: proto.Interaction{MachineID: "mac", SessionID: "run"}}}
	if got := s.waitKey("mac", "run", row); got != "run|card" {
		t.Fatalf("wait on an unpublished card got key %q, want run|card", got)
	}
	delete(s.fleet.interactions, "card")
	s.markStates("mac", []proto.Session{{SessionID: "run", State: proto.StateWorking}}, at)
	if got := s.waitKey("mac", "run", row); got != "" {
		t.Fatalf("wait read ahead of the published state got key %q", got)
	}
	s.markStates("mac", []proto.Session{row}, at.Add(time.Minute))
	want := "run|" + row.State + "@" + at.Add(time.Minute).Format(time.RFC3339Nano)
	if got := s.waitKey("old-mac", "run", row); got != want {
		t.Fatalf("published wait got key %q, want %q", got, want)
	}
	legacy := &Service{}
	want = "run|" + row.State + "@" + row.StateSince.Format(time.RFC3339Nano)
	if got := legacy.waitKey("mac", "run", row); got != want {
		t.Fatalf("hub wait got key %q, want %q", got, want)
	}
}
