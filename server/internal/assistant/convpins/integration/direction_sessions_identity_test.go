package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const sessionsKey = "assistant.direction_sessions"

func sessionPGService(t *testing.T, store *repositorystore.Store, rows ...proto.Session) (*assistant.Service, *handoffNode) {
	t.Helper()
	hn := &handoffNode{Node: g.Inventory("mac")}
	hn.Rows = rows
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return store },
		Hub:     hn,
		Devices: &handoffDevices{node: hn},
		Modules: []modapi.Module{},
	})
	return svc, hn
}

func fileSession(t *testing.T, svc *assistant.Service, sid, direction string) map[string]any {
	t.Helper()
	reply, ok, err := svc.NodeRequest(context.Background(), "mac", "direction.file",
		json.RawMessage(`{"session_id":"`+sid+`","direction":`+jsonString(direction)+`}`))
	if err != nil || !ok {
		t.Fatalf("direction.file %s: ok=%v err=%v reply=%v", sid, ok, err, reply)
	}
	raw, _ := json.Marshal(reply)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out["status"] != "ok" {
		t.Fatalf("file %s -> %v", sid, out)
	}
	return out
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }

func readDirectionSessions(t *testing.T, svc *assistant.Service, id string) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/directions/"+id, nil)
	req.Header.Set(w.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("read direction %s: %d %s", id, rec.Code, rec.Body.String())
	}
	var got struct {
		Sessions []struct {
			ID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, s := range got.Sessions {
		ids = append(ids, s.ID)
	}
	return ids
}

func storedSessionDirections(t *testing.T, store *repositorystore.Store) map[string]string {
	t.Helper()
	var raw map[string]json.RawMessage
	found, err := store.Setting(context.Background(), sessionsKey, &raw)
	if err != nil || !found {
		t.Fatalf("read book: found=%v err=%v", found, err)
	}
	out := map[string]string{}
	for key, entry := range raw {
		var v struct {
			Direction string `json:"direction"`
		}
		if err := json.Unmarshal(entry, &v); err != nil {
			t.Fatalf("entry %s: %v", key, err)
		}
		out[key] = v.Direction
	}
	return out
}

func seedSessionProfile(t *testing.T, store *repositorystore.Store, leaders ...string) {
	t.Helper()
	seedProfileRaw(t, store, "main-0001", leaders)
	now := time.Now().UTC()
	dirs := map[string]any{}
	for _, id := range leaders {
		dirs[id] = map[string]any{"name": id, "by": "user", "machine_id": "mac", "at": now}
	}
	g.Put(t, store, settings.DirectionsKey, dirs)
}

// ensureSeat adds an active direction seat only when the manager did not create one from the profile.
func ensureSeat(t *testing.T, observer *pgx.Conn, conversation string) {
	t.Helper()
	if _, err := observer.Exec(context.Background(), `INSERT INTO assistant_supervisors(conversation_id,scope)
		SELECT $1,'direction' WHERE NOT EXISTS (
			SELECT 1 FROM assistant_supervisors WHERE conversation_id=$1 AND ended_at IS NULL)`, conversation); err != nil {
		t.Fatal(err)
	}
}

// handOverExisting ends from's active seat, begins to's and records the succession naming direction.
func handOverExisting(t *testing.T, observer *pgx.Conn, from, to, direction string, newLead ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := observer.Exec(ctx, `WITH ended AS (
			UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id=$1 AND ended_at IS NULL RETURNING seat_id
		), began AS (
			INSERT INTO assistant_supervisors(conversation_id,scope) VALUES($2,'direction') RETURNING seat_id
		)
		INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id)
		SELECT began.seat_id, ended.seat_id, $3 FROM began, ended`, from, to, direction); err != nil {
		t.Fatal(err)
	}
	for _, c := range newLead {
		if _, err := observer.Exec(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope) VALUES($1,'direction')`, c); err != nil {
			t.Fatal(err)
		}
	}
}

// Class 1: before any handoff the stored direction and the answer are the same conversation id.
func TestDirectionSessionsStableBeforeTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	svc, _ := sessionPGService(t, store, idleAssistant("sess-1"))
	ensureSeat(t, observer, "x")

	out := fileSession(t, svc, "sess-1", "x")
	if out["direction"] != "x" {
		t.Fatalf("reply direction = %v, want x", out["direction"])
	}
	book := storedSessionDirections(t, store)
	var got string
	for key, d := range book {
		if key == `["mac","sess-1"]` {
			got = d
		}
	}
	if got != "x" {
		t.Fatalf("stored direction = %q, want x; book=%v", got, book)
	}
	if ids := readDirectionSessions(t, svc, "x"); !containsID(ids, "sess-1") {
		t.Fatalf("x sessions = %v, want sess-1", ids)
	}
}

// Class 2: x hands the direction to y. The history filed under the fixed id x keeps working for y, and y's new filing
// is stored under x but answered as y.
func TestDirectionSessionsFollowTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	svc, _ := sessionPGService(t, store, idleAssistant("sess-old"), idleAssistant("sess-new"))
	ensureSeat(t, observer, "x")
	fileSession(t, svc, "sess-old", "x")

	handOverExisting(t, observer, "x", "y", "x")
	// The new lead's profile and direction record are what the next manager sync writes; seats stay authoritative.
	seedSessionProfile(t, store, "y")
	svc, _ = sessionPGService(t, store, idleAssistant("sess-old"), idleAssistant("sess-new"))

	out := fileSession(t, svc, "sess-new", "y")
	if out["direction"] != "y" {
		t.Fatalf("reply direction = %v, want y", out["direction"])
	}
	book := storedSessionDirections(t, store)
	for key, d := range book {
		if key == `["mac","sess-old"]` || key == `["mac","sess-new"]` {
			if d != "x" {
				t.Fatalf("%s stored under %q, want fixed x (book=%v)", key, d, book)
			}
		}
	}
	ids := readDirectionSessions(t, svc, "y")
	for _, want := range []string{"sess-old", "sess-new"} {
		if !containsID(ids, want) {
			t.Fatalf("y sessions %v missing %s", ids, want)
		}
	}
}

// A legacy conversation-spelling row that is no longer the current lead must not collapse onto the new lead's bucket;
// fixed-id rows (what current releases store) and the current lead's own row are kept.
func TestDirectionSessionsDropStaleLeadSpelling(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	svc, _ := sessionPGService(t, store, idleAssistant("keep-fixed"), idleAssistant("keep-current"), idleAssistant("drop-old"))
	ensureSeat(t, observer, "x")
	book := map[string]any{
		`["mac","keep-fixed"]`:   map[string]any{"direction": "x", "at": time.Now().UTC()},
		`["mac","keep-current"]`: map[string]any{"direction": "y", "at": time.Now().UTC()},
		`["mac","drop-old"]`:     map[string]any{"direction": "x-old-lead", "at": time.Now().UTC()},
	}
	if err := store.PutSetting(context.Background(), "assistant.direction_sessions", book); err != nil {
		t.Fatal(err)
	}
	handOverExisting(t, observer, "x", "y", "x")
	seedSessionProfile(t, store, "y")
	svc, _ = sessionPGService(t, store, idleAssistant("keep-fixed"), idleAssistant("keep-current"), idleAssistant("drop-old"))

	ids := readDirectionSessions(t, svc, "y")
	for _, want := range []string{"keep-fixed", "keep-current"} {
		if !containsID(ids, want) {
			t.Fatalf("y sessions %v missing %s", ids, want)
		}
	}
	if containsID(ids, "drop-old") {
		t.Fatalf("stale lead row leaked into y: %v", ids)
	}
}

// Class 3: x leads a new direction after handing x to y. Filing as x writes the new fixed id; y's history stays on y.
func TestDirectionSessionsSameNameDifferentDirection(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	svc, _ := sessionPGService(t, store, idleAssistant("sess-y"), idleAssistant("sess-x"))
	ensureSeat(t, observer, "x")
	fileSession(t, svc, "sess-y", "x")

	handOverExisting(t, observer, "x", "y", "x", "x") // bare x seat begins x's new direction
	seedSessionProfile(t, store, "y", "x")
	svc, _ = sessionPGService(t, store, idleAssistant("sess-y"), idleAssistant("sess-x"))

	out := fileSession(t, svc, "sess-x", "x")
	if out["direction"] != "x" {
		t.Fatalf("reply direction = %v, want the current lead x", out["direction"])
	}
	book := storedSessionDirections(t, store)
	var yKey, xKey string
	for key, d := range book {
		switch key {
		case `["mac","sess-y"]`:
			yKey = d
		case `["mac","sess-x"]`:
			xKey = d
		}
	}
	if yKey != "x" || xKey == "" || xKey == yKey {
		t.Fatalf("two directions collapsed: y=%q x=%q book=%v", yKey, xKey, book)
	}
	if ids := readDirectionSessions(t, svc, "y"); !containsID(ids, "sess-y") || containsID(ids, "sess-x") {
		t.Fatalf("y sessions %v must hold only sess-y", ids)
	}
	if ids := readDirectionSessions(t, svc, "x"); !containsID(ids, "sess-x") || containsID(ids, "sess-y") {
		t.Fatalf("x new-direction sessions %v must hold only sess-x", ids)
	}
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
