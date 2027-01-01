package sessioncache

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type noteStore struct{ data []byte }

func (s *noteStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != "sessions.deleted" || s.data == nil {
		return false, nil
	}
	return true, json.Unmarshal(s.data, out)
}
func (s *noteStore) PutSetting(_ context.Context, key string, v any) error {
	if key != "sessions.deleted" {
		return fmt.Errorf("unexpected key %q", key)
	}
	b, err := json.Marshal(v)
	s.data = b
	return err
}
func testDeletions() Deletions {
	return new(DeletionBook).Bind(&noteStore{}, func(string, ...any) {}, func() {})
}
func visibleIDs(list []proto.Session) string {
	var out []string
	for _, row := range list {
		out = append(out, row.SessionID)
	}
	return strings.Join(out, " ")
}

// An interrupted turn can leave a finished Agent with a paused follow-up.
func TestHideQueuedAgentAndRetry(t *testing.T) {
	store := &noteStore{}
	changes := 0
	d := new(DeletionBook).Bind(store, t.Logf, func() { changes++ })
	row := proto.Session{SessionID: "chat", Status: proto.StatusDone, Queued: []string{"next task"}}
	shown := func() string { return visibleIDs(d.Shown("desk", []proto.Session{row})) }
	status, err := d.Hide(t.Context(), "desk", row, true)
	if status != http.StatusConflict || err != errDeleteHeld || store.data != nil || changes != 0 || shown() != "chat" {
		t.Fatalf("pending input: status=%d err=%v saved=%s changes=%d shown=%q", status, err, store.data, changes, shown())
	}

	row.SetQueue(nil)
	status, err = d.Hide(t.Context(), "desk", row, true)
	if status != http.StatusOK || err != nil || store.data == nil || changes != 1 || shown() != "" {
		t.Fatalf("after clearing: status=%d err=%v saved=%s changes=%d shown=%q", status, err, store.data, changes, shown())
	}
}

func TestHideAgentQueueReceipts(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		row := proto.Session{SessionID: "chat", Status: proto.StatusIdle, Hierarchy: &proto.SessionHierarchy{}}
		waiting := false
		for i, written := range rapid.SliceOfN(rapid.Bool(), 0, 5).Draw(t, "written") {
			row.Queued = append(row.Queued, "follow-up")
			if written {
				row.Hierarchy.QueuedUnconfirmed = append(row.Hierarchy.QueuedUnconfirmed, i)
			} else {
				waiting = true
			}
		}
		hidden := rapid.IntRange(0, 3).Draw(t, "internal")
		written := rapid.IntRange(0, hidden).Draw(t, "internal written")
		row.SetQueuedInternal(hidden)
		row.SetQueuedInternalUnconfirmed(written)
		want := http.StatusOK
		if waiting || hidden > written {
			want = http.StatusConflict
		}
		if status, err := testDeletions().Hide(t.Context(), "desk", row, true); status != want {
			t.Fatalf("delete: %d (%v), want %d", status, err, want)
		}
	})
}

func TestAgyDeleteWithoutKnownConversation(t *testing.T) {
	pane := proto.Session{SessionID: "agy-w1-p1", Agent: "agy", PaneID: "w1:p1", Status: proto.StatusIdle}
	deleted := map[string]time.Time{pane.SessionID: time.Now()}
	if !proto.SessionHiddenByDeletion(pane, deleted) {
		t.Error("a pane without aliases still uses its exact ID")
	}
	pane.SetAliases([]string{"agy-conversation-d"})
	if proto.SessionHiddenByDeletion(pane, deleted) {
		t.Error("a legacy pane deletion cannot identify the conversation now in that pane")
	}
}

// Old notes remain: manager snapshots can outlive the node inventory indefinitely.
func TestDeletedNotesDoNotExpire(t *testing.T) {
	h := testDeletions()
	now := time.Now().UTC()
	if err := h.Note(t.Context(), "server", "a", now.Add(-365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := h.Note(t.Context(), "server", "b", now); err != nil {
		t.Fatal(err)
	}
	got := h.deletedAt("server")
	if _, ok := got["a"]; !ok || len(got) != 2 {
		t.Fatalf("old deletion lost: %v", got)
	}
}

// shown hands back the list itself when it leaves nothing out (most pushes: a copy was ~200 KB for a busy machine), and
// otherwise a new list, the given one untouched.
func TestShownCopiesOnlyToLeaveOut(t *testing.T) {
	h := testDeletions()
	list := []proto.Session{{SessionID: "a"}, {SessionID: "b", Archived: true}, {SessionID: "c"}}
	if got := h.Shown("box", list[:1]); len(got) != 1 || &got[0] != &list[0] {
		t.Fatalf("nothing left out, copied: %v", got)
	}
	if got := h.Shown("box", list); len(got) != 2 || got[1].SessionID != "c" || &got[0] == &list[0] || list[1].SessionID != "b" {
		t.Fatalf("archived row: shown %v, list %v", got, list)
	}
}

// tombstoneHub is a hub whose saved notes hold per deleted sessions on each of the machines m0, m1, ...
func tombstoneHub(t testing.TB, machines, per int) Deletions {
	t.Helper()
	h := testDeletions()
	notes := map[string]time.Time{}
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for m := range machines {
		for i := range per {
			notes[fmt.Sprintf("m%d/gone-%04d", m, i)] = at
		}
	}
	if err := h.store.PutSetting(context.Background(), DeletedSessionsKey, notes); err != nil {
		t.Fatal(err)
	}
	return h
}

// Tombstones never expire, so a push must not go through every machine's notes to find its own.
func TestDeletedAtLooksUpOneMachine(t *testing.T) {
	h := tombstoneHub(t, 3, 1000)
	if got := h.deletedAt("m0"); len(got) != 1000 {
		t.Fatalf("m0 has %d notes, want 1000", len(got))
	}
	if n := testing.AllocsPerRun(100, func() { h.deletedAt("m0") }); n != 0 {
		t.Fatalf("deletedAt allocates %v times a call", n)
	}
}

// The notes by machine are the saved "machine/session id" notes split at the machine: loaded, after a new note
// and reloaded. A map already handed out does not change under its reader.
func TestDeletedAtMatchesTheSavedNotes(t *testing.T) {
	ctx := context.Background()
	h := testDeletions()

	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	// old-entry is a hub.json entry absorbed into m1: its notes stay its own.
	notes := map[string]time.Time{"m1/a": at, "m1/b/c": at, "m10/a": at.Add(time.Minute), "m0/z": at, "old-entry/a": at, "stray": at, "/x": at}
	if err := h.store.PutSetting(ctx, DeletedSessionsKey, notes); err != nil {
		t.Fatal(err)
	}
	// What deletedAt found before: every note whose key starts with "machine/".
	scan := func(machine string) map[string]time.Time {
		out := map[string]time.Time{}
		for k, at := range notes {
			if sid, ok := strings.CutPrefix(k, machine+"/"); ok {
				out[sid] = at
			}
		}
		return out
	}
	same := func(h Deletions, when string) {
		t.Helper()
		for _, machine := range []string{"m0", "m1", "m10", "m2", "old-entry", "elsewhere", "", "m1/b"} {
			if got, want := h.deletedAt(machine), scan(machine); !maps.EqualFunc(got, want, time.Time.Equal) {
				t.Fatalf("%s: deletedAt(%q) = %v, want %v", when, machine, got, want)
			}
		}
	}
	same(h, "loaded")
	list := []proto.Session{
		{SessionID: "a", Status: proto.StatusOffline, UpdatedAt: at.Add(-time.Hour)},
		{SessionID: "d", Status: proto.StatusOffline, UpdatedAt: at.Add(-time.Hour)},
	}
	if got := visibleIDs(h.Shown("m1", list)); got != "d" {
		t.Fatalf("m1 shows %q, want d", got)
	}
	if got := visibleIDs(h.Shown("elsewhere", list)); got != "a d" {
		t.Fatalf("a machine without notes shows %q, want all", got)
	}

	before := h.deletedAt("m1")
	for _, n := range []struct{ machine, id string }{{"m1", "d"}, {"m2", "e"}} {
		if err := h.Note(ctx, n.machine, n.id, at); err != nil {
			t.Fatal(err)
		}
		notes[n.machine+"/"+n.id] = at
	}
	if len(before) != 2 {
		t.Fatalf("a map handed out changed: %v", before)
	}
	same(h, "noted")
	if got := visibleIDs(h.Shown("m1", list)); got != "" {
		t.Fatalf("m1 shows %q after the new note, want none", got)
	}
	h2 := testDeletions()
	h2.store = h.store
	same(h2, "reloaded")
}

// BenchmarkShownWithTombstones is a push of a machine's 150 sessions, none of them deleted, on a hub holding 3,000
// deletion notes over 3 machines.
func BenchmarkShownWithTombstones(b *testing.B) {
	h := tombstoneHub(b, 3, 1000)
	list := make([]proto.Session, 150)
	for i := range list {
		list[i] = proto.Session{SessionID: fmt.Sprintf("live-%04d", i), Status: proto.StatusOffline}
	}
	h.Shown("m0", list) // loads the notes
	b.ReportAllocs()
	for b.Loop() {
		h.Shown("m0", list)
	}
}
