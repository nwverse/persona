package archive

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentSessionArchivesPersistAndRestore(t *testing.T) {
	ft, _ := archiveFixture(t)
	for _, agent := range []string{"claude", "codex"} {
		for range 2 {
			if w := archiveRequest(ft.o, "mac", agent+"-session", "full", true); w.Code != 200 {
				t.Fatalf("%s: %d %s", agent, w.Code, w.Body)
			}
		}
	}
	if got := archiveRows(t, ft.o); len(got) != 2 || !got[0].Archived || !got[1].Archived {
		t.Fatalf("archives: %+v", got)
	}
	for _, row := range inventory(t, ft.o) {
		if !row.Archived {
			t.Fatalf("inventory missing archive projection: %+v", row)
		}
	}
	restarted, _ := archiveFixture(t)
	restarted.h.SetStore(ft.st)
	restarted.list(nil)
	rows := archiveRows(t, restarted.o)
	if len(rows) != 2 {
		t.Fatalf("lost snapshots after source inventory expired: %+v", rows)
	}
	for _, row := range rows {
		if row.Status != proto.StatusOffline || row.Capabilities == nil || !row.Capabilities.Read || row.Capabilities.Send {
			t.Fatalf("unsafe fallback: %+v", row)
		}
		for range 2 {
			if w := archiveRequest(restarted.o, "mac", row.SessionID, "full", false); w.Code != 200 {
				t.Fatalf("restore: %d %s", w.Code, w.Body)
			}
		}
	}
	if got := archiveRows(t, restarted.o); len(got) != 0 {
		t.Fatalf("restore stayed archived: %+v", got)
	}
	again, _ := archiveFixture(t)
	again.h.SetStore(ft.st)
	again.list(nil)
	restored := inventory(t, again.o)
	if len(restored) != 2 {
		t.Fatalf("restores lost on restart: %+v", restored)
	}
	for _, row := range restored {
		if row.Archived {
			t.Fatalf("restored row archived again: %+v", row)
		}
	}
}

func TestAgentSessionArchiveActivityPermanentlyRestores(t *testing.T) {
	for _, activity := range []string{"timestamp", "busy"} {
		t.Run(activity, func(t *testing.T) {
			ft, rows := archiveFixture(t)
			if w := archiveRequest(ft.o, "mac", "codex-session", "full", true); w.Code != 200 {
				t.Fatal(w.Body)
			}
			if activity == "timestamp" {
				rows[1].UpdatedAt = time.Now()
			} else {
				rows[1].Status = proto.StatusWorking
			}
			ft.list(rows)
			inventory(t, ft.o)
			if len(archiveRows(t, ft.o)) != 0 {
				t.Fatal("new source activity still archived")
			}
			rows[1].Status = proto.StatusOffline
			ft.list(rows)
			for _, row := range inventory(t, ft.o) {
				if row.Archived {
					t.Fatalf("idle disappeared again: %+v", row)
				}
			}
			restarted, _ := archiveFixture(t)
			restarted.h.SetStore(ft.st)
			restarted.list(nil)
			if got := archiveRows(t, restarted.o); len(got) != 0 {
				t.Fatalf("restore not persisted: %+v", got)
			}
		})
	}
}

// A list read while an agent still waited on the user does not undo the archive written after it (#4372): a reader
// (a list publish, the archived list, another archive) that read its list before the agent was closed and archived,
// and got the archive's lock only after, must not take that old busy row for new activity. Activity read after the
// archive still restores it.
func TestAgentSessionArchiveIgnoresAListReadBeforeIt(t *testing.T) {
	ft, row := closeFixture(t, func(s *proto.Session) {
		s.Status, s.State = proto.StatusBlocked, proto.StateNeedsYou
	})
	s, ctx := ft.o, context.Background()
	mark := s.Mark()
	stale, _ := ft.h.Unarchived("mac") // the reader reads the list: the agent still waits on the user
	closed := row
	closed.Status, closed.State, closed.PaneID = proto.StatusOffline, proto.StateOffline, ""
	ft.list([]proto.Session{closed}) // its node lists it closed
	if err := s.Record(ctx, closed, true); err != nil {
		t.Fatal(err)
	}
	// Only now does the reader get the archive's lock.
	list, changed, err := s.Sessions(ctx, "mac", stale, mark)
	if err != nil {
		t.Fatal(err)
	}
	if changed || len(list) != 1 || !list[0].Archived {
		t.Fatalf("the old list showed it restored: changed=%v %+v", changed, list)
	}
	if !archivedIDs(t, s)[row.SessionID] {
		t.Fatal("a list read before the archive restored it")
	}
	ft.list([]proto.Session{row}) // asking the user again, read after the archive
	if archivedIDs(t, s)[row.SessionID] {
		t.Fatal("activity after the archive did not restore it")
	}
}

// A conversation archived under an id it went by before (a Paseo agent's transcript, or an earlier fork of it, which
// it was listed under before #6709) is not repeated in Archived or the inventory while a row names that id among its
// aliases (#8131): the row listed under its own id now is the conversation. The record stays: once no row names the
// id, it is listed again. A record under another id, and one on another machine, are not touched.
func TestArchiveUnderAnAliasIsTheListedRow(t *testing.T) {
	const transcript, fork = "5d510000-0000-4000-8000-0000000000e1", "5d510000-0000-4000-8000-0000000000e0"
	ft, rows := archiveFixture(t)
	s, ctx := ft.o, context.Background()
	old := time.Now().Add(-48 * time.Hour)
	for _, sid := range []string{transcript, fork} { // archived while the node listed the conversation under these ids
		if err := s.Record(ctx, proto.Session{MachineID: "mac", SessionID: sid, Agent: "claude", Title: "Fix the build",
			Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: old}, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Record(ctx, rows[1], true); err != nil { // an Agent archived under its own id
		t.Fatal(err)
	}
	if got := archivedIDs(t, s); !got[transcript] || !got[fork] || !got[rows[1].SessionID] {
		t.Fatalf("archived %v", got)
	}

	live := proto.Session{MachineID: "mac", SessionID: "paseo-e1", Agent: "claude", Title: "Fix the build", Status: proto.StatusIdle,
		State: proto.StateIdle, UpdatedAt: time.Now(), SourceKind: proto.SourceRuntime}
	live.SetAliases([]string{transcript, fork})
	ft.list([]proto.Session{rows[0], rows[1], live})
	if got := archivedIDs(t, s); got[transcript] || got[fork] || !got[rows[1].SessionID] || len(got) != 1 {
		t.Fatalf("Archived while a row names the conversation's other ids: %v", got)
	}
	for _, row := range inventory(t, s) {
		if row.SessionID == transcript || row.SessionID == fork {
			t.Fatalf("the inventory repeats the conversation: %+v", row)
		}
	}

	ft.list([]proto.Session{rows[0], rows[1]}) // no row names them any more
	if got := archivedIDs(t, s); !got[transcript] || !got[fork] {
		t.Fatalf("the records went with the row that named them: %v", got)
	}
}
