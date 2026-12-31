package integration_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// The assistant's own list of agents leaves out an archived session that nobody is given, also while the rules' patterns alone do not say
// that they are about its folder. It has it again once the session is seen to be nobody's.
func TestAgentsListWithoutAnUnknownOwner(t *testing.T) {
	devs, b := ruledLookup(t)
	devs.homeless = true
	list := func() string {
		t.Helper()
		got := b.svc.Tool(b.ctx, assistant.ToolCall{Name: "agents_list", MachineID: "box", SessionID: "main", Arguments: json.RawMessage(`{"state":"archived"}`)})
		raw, _ := json.Marshal(got)
		return string(raw)
	}
	want := func(what string, unknown bool) {
		t.Helper()
		if text := list(); strings.Contains(text, "old-plain") != unknown || !strings.Contains(text, "old-site") {
			t.Errorf("%s: %s", what, text)
		}
	}
	want("no rule", true)
	devs.set(proto.AgentDirBlock)
	want("blocked", false)
	devs.nobodys("old-plain")
	want("seen to be nobody's", true)
}

// A task goes on with an archived session that nobody is given, and does not say what the archive has of its title and words.
func TestTaskOfAnUnknownOwner(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	now := time.Now().UTC()
	if err := database.CreateTodo(t.Context(), db.TodoRow{ID: "todo_1", Title: "A task", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	row := proto.Session{MachineID: "box", SessionID: "old", SourceKind: proto.SourceRuntime, SourceInstanceID: proto.EngineOrca, Agent: "claude", Title: "SECRET title", LastText: "SECRET words",
		Cwd: "/bots/helper", Status: proto.StatusIdle, UpdatedAt: now}
	store := repositorystore.New(database)
	if err := store.PutSetting(t.Context(), "sessions.archived", map[string]archiveread.Record{archiveread.RuntimeListID("box", "old"): {Session: archiveread.KeepSession(row), Archived: true, ChangedAt: now}}); err != nil {
		t.Fatal(err)
	}
	devs := &ruledDevices{lookupTestDevices: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": nil, "remote": nil}}}
	b := fleetLookupPeer(t, store, devs)
	if _, err := database.LinkTodoAgent(t.Context(), "todo_1", "box", "old", "", "/bots/helper", "claude", "", now); err != nil {
		t.Fatal(err)
	}
	told := func(what string, words bool) {
		t.Helper()
		reply, err := buswire.Call(b.ctx, b.peer, assistantwire.HTTPMethod, assistantwire.HTTPRequest{Method: http.MethodGet, Path: "/api/v1/todos/todo_1"})
		if body := string(reply.Body); err != nil || reply.Status != http.StatusOK || !strings.Contains(body, `"session_id":"old"`) || strings.Contains(body, "SECRET") != words {
			t.Errorf("%s: %d, %v: %s", what, reply.Status, err, body)
		}
	}
	told("no rule", true)
	devs.set(proto.AgentDirBlock)
	told("blocked", false)
	devs.nobodys("old")
	told("seen to be nobody's", true)
}
