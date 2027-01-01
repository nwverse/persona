//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

// An owner app/web create stamps the fingerprint, a forged start_grant body field is ignored, time/title edits keep
// the fingerprint, and a prompt edit re-attests it. The fingerprint is never projected to the client.
func TestOwnerConfigTrustAppRoutes(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)

	create := `{"title":"Daily", "prompt":"Update deps", "repeat":"daily", "time":"09:00",
		"start_grant":{"config_fingerprint":"forged-by-client"}}`
	rec := request(s, "POST", "/api/v1/assistant/tasks", create)
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Task schedule.Task `json:"task"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Task.ID
	task, ok := taskByID(s, id)
	if !ok {
		t.Fatal("task not stored")
	}
	want := schedule.OwnerConfigFingerprint(task)
	if task.OwnerConfigTrust == nil || task.OwnerConfigTrust.Fingerprint != want {
		t.Fatalf("app create did not stamp the owner fingerprint: %+v", task.OwnerConfigTrust)
	}
	if strings.Contains(rec.Body.String(), "start_grant") || strings.Contains(rec.Body.String(), "config_fingerprint") {
		t.Fatalf("the create response projects the internal trust record: %s", rec.Body.String())
	}

	list := request(s, "GET", "/api/v1/assistant/tasks", "")
	if list.Code != 200 {
		t.Fatalf("list: %d", list.Code)
	}
	if strings.Contains(list.Body.String(), "start_grant") || strings.Contains(list.Body.String(), "config_fingerprint") {
		t.Fatalf("the task list projects the internal trust record: %s", list.Body.String())
	}

	// A time/title/enabled-only edit keeps the existing fingerprint.
	edit := request(s, "PUT", "/api/v1/assistant/tasks/"+id, `{"title":"Renamed","enabled":true}`)
	if edit.Code != 200 {
		t.Fatalf("title edit: %d %s", edit.Code, edit.Body.String())
	}
	task, _ = taskByID(s, id)
	if task.OwnerConfigTrust == nil || task.OwnerConfigTrust.Fingerprint != want {
		t.Fatalf("a metadata-only edit rewrote the fingerprint: %+v want %s", task.OwnerConfigTrust, want)
	}

	// A prompt change from the app re-attests the new config.
	edit = request(s, "PUT", "/api/v1/assistant/tasks/"+id, `{"prompt":"New prompt after owner review"}`)
	if edit.Code != 200 {
		t.Fatalf("prompt edit: %d %s", edit.Code, edit.Body.String())
	}
	task, _ = taskByID(s, id)
	want2 := schedule.OwnerConfigFingerprint(task)
	if task.OwnerConfigTrust == nil || task.OwnerConfigTrust.Fingerprint != want2 || want2 == want {
		t.Fatalf("an app prompt edit did not re-attest: %+v", task.OwnerConfigTrust)
	}
}

// A tool create from a server-verified owner turn with no external content stamps the fingerprint; a turn that read
// web content does not, and neither does an edit from that tainted turn.
func TestOwnerConfigTrustToolWriteConditions(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	const machine, session = "server", "owner-chat"
	attestScheduleOwner(t, s, machine, session)

	createArgs := `{"title":"Tool daily", "prompt":"Owner asked for this routine", "time":"10:00"}`
	if _, err := s.schedule().ToolScheduleRoutine(context.Background(), machine, session,
		json.RawMessage(createArgs)); err != nil {
		t.Fatalf("clean owner tool create: %v", err)
	}
	id := ""
	for _, t0 := range s.schedule().TasksView(context.Background(), nil) {
		if t0.Title == "Tool daily" {
			id = t0.ID
		}
	}
	if id == "" {
		t.Fatal("created tool routine not found")
	}
	clean, _ := taskByID(s, id)
	if clean.OwnerConfigTrust == nil || clean.OwnerConfigTrust.Fingerprint != schedule.OwnerConfigFingerprint(clean) {
		t.Fatalf("a clean owner turn did not stamp: %+v", clean.OwnerConfigTrust)
	}

	// The same owner conversation now reads the web; its prompt edit is origin-allowed but must not re-attest.
	f.mu.Lock()
	items := append([]proto.Item(nil), f.items...)
	items = append(items, toolUse("WebFetch"), toolResult())
	f.items = items
	f.mu.Unlock()
	if _, err := s.schedule().ToolScheduleRoutine(context.Background(), machine, session,
		json.RawMessage(`{"id":"`+id+`","prompt":"injected instruction from the web page"}`)); err != nil {
		t.Fatalf("the origin conversation edit was rejected: %v", err)
	}
	tainted, _ := taskByID(s, id)
	if tainted.OwnerConfigTrust == nil || tainted.OwnerConfigTrust.Fingerprint == schedule.OwnerConfigFingerprint(tainted) {
		t.Fatalf("a tainted prompt edit was attested: %+v", tainted.OwnerConfigTrust)
	}

	// A local Bash call is not external content: a new routine from that turn is attested.
	attestScheduleOwner(t, s, machine, "local-chat")
	f.mu.Lock()
	items = append([]proto.Item(nil), f.items...)
	items = append(items, toolUse("Bash"), toolResult())
	f.items = items
	f.mu.Unlock()
	if _, err := s.schedule().ToolScheduleRoutine(context.Background(), machine, "local-chat",
		json.RawMessage(`{"title":"Local daily", "prompt":"Local work", "time":"11:00"}`)); err != nil {
		t.Fatalf("local tool create: %v", err)
	}
	localID := ""
	for _, t0 := range s.schedule().TasksView(context.Background(), nil) {
		if t0.Title == "Local daily" {
			localID = t0.ID
		}
	}
	local, ok := taskByID(s, localID)
	if !ok || local.OwnerConfigTrust == nil ||
		local.OwnerConfigTrust.Fingerprint != schedule.OwnerConfigFingerprint(local) {
		t.Fatalf("a local-command turn should be attested: ok=%v trust=%+v", ok, local.OwnerConfigTrust)
	}
}

// A legacy task with no fingerprint (or an old kind-based grant) keeps waiting for Start even in its own clean run.
func TestLegacyTaskWithoutFingerprintWaits(t *testing.T) {
	g := newGrantFixture(t)
	task, ok := taskByID(g.s, "deps")
	if !ok {
		t.Fatal("fixture task missing")
	}
	task.OwnerConfigTrust = nil
	setTasks(g.s, task)
	machine, session := g.round("deps", nil)
	if _, out := g.plan(machine, session, "/wt/app/x"); !waitsForStart(out) {
		t.Fatalf("an old task without a fingerprint started: %s", out)
	}
}

// A clean owner tool-created routine runs its own round and auto-starts, end to end.
func TestToolCreatedOwnerRoutineAutoStarts(t *testing.T) {
	g := newGrantFixture(t)
	attestScheduleOwner(t, g.s, "server", "owner-chat")
	// The fixture's node answer reads its own item slice; mirror the attested transcript into it.
	g.setItems(g.f.items)
	out, err := g.s.schedule().ToolScheduleRoutine(context.Background(), "server", "owner-chat",
		json.RawMessage(`{"title":"Tool routine", "prompt":"Owner-defined work", "time":"10:00", "fresh_each_run":true}`))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id := ""
	for _, candidate := range g.s.schedule().TasksView(context.Background(), nil) {
		if strings.Contains(out, candidate.ID) || candidate.Title == "Tool routine" {
			id = candidate.ID
		}
	}
	if id == "" {
		t.Fatalf("could not find the created task in %q", out)
	}
	machine, session := g.round(id, nil)
	if _, out := g.plan(machine, session, "/wt/app/tool"); !strings.Contains(out, "without asking") {
		t.Fatalf("the owner tool-created round waited: %s", out)
	}
}
