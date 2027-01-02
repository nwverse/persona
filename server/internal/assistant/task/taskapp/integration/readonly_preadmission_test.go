package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The feed also reads pending plans from the continuation store.
type preAdmissionStore struct{ *autonomousContStore }

func (s *preAdmissionStore) OpenTaskPlans(ctx context.Context) ([]db.TaskPlanRow, error) {
	plans, err := s.TaskPlansMadeSince(ctx, time.Time{})
	return slices.DeleteFunc(plans, func(p db.TaskPlanRow) bool { return p.State != "open" }), err
}

// TestAutomaticAdmissionReadonlyOverlapPreAdmission verifies that a fresh automatic task_plan blocked by the
// strict read-only scope gate (even with distinct_from) is refused before any plan, card, to-do or agent start is
// created (#40773).
func TestAutomaticAdmissionReadonlyOverlapPreAdmission(t *testing.T) {
	// A continuation needs a store for the handoff from the first Agent.
	store := &preAdmissionStore{&autonomousContStore{dispositionTestStore: newDispositionTestStore()}}
	s, h := newReadonlyFollowupServiceStore(t, store)
	t.Cleanup(s.Close)
	const title = "Audit login crash"
	auditID, firstSession := startReadonlyAudit(t, s, h, title, false)

	_, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/task-plans?conversation=conv1", nil)
	var before struct {
		Plans []json.RawMessage `json:"plans"`
	}
	if err := json.Unmarshal(body, &before); err != nil {
		t.Fatal(err)
	}
	planCards := func() []string {
		t.Helper()
		var feed struct {
			Items []assistantwire.FeedItem
			Plans map[string]assistant.TaskPlan
		}
		raw := requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/conv1/feed", nil)
		if err := json.Unmarshal(raw, &feed); err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, item := range feed.Items {
			if item.Kind != "plan" {
				continue
			}
			plan := feed.Plans[item.Ref]
			if plan.State != "started" || len(plan.Tasks) != 1 ||
				plan.Tasks[0].Error != "" || plan.Tasks[0].Skipped || !plan.Tasks[0].Readonly {
				t.Fatalf("unexpected handoff for %s: %+v", item.Ref, plan)
			}
			refs = append(refs, item.Ref)
		}
		return refs
	}
	beforeCards := planCards()
	if len(beforeCards) != 1 {
		t.Fatalf("want one audit card, got %v", beforeCards)
	}
	startsBefore := h.cleanupStarts()

	_, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      title,
		"goal":       "Implement the crash fix",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/app",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box has the repository",
		"prompt":     "Fix the login crash.",
		"done_when":  []string{"Crash fixed and tested"},
		"distinct_from": []map[string]string{{
			"todo_id": auditID,
			"reason":  "Separate writable implementation after the read-only audit",
		}},
	}}})
	if err == nil {
		t.Fatal("expected the read-only scope gate to refuse the automatic plan")
	}
	if !strings.Contains(err.Error(), auditID) || !strings.Contains(err.Error(), "needs_user") {
		t.Fatalf("expected the readonly_overlap refusal naming %s and needs_user: %v", auditID, err)
	}
	if !strings.Contains(err.Error(), "Nothing was dispatched") && !strings.Contains(err.Error(), "未派发任何任务") {
		t.Fatalf("refusal must say nothing was dispatched: %v", err)
	}

	if got := h.cleanupStarts(); got != startsBefore {
		t.Fatalf("refusal launched %d extra agent start(s): %d before", got-startsBefore, startsBefore)
	}
	code, todoBody := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("todos status %d: %s", code, todoBody)
	}
	var todos struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(todoBody, &todos); err != nil {
		t.Fatal(err)
	}
	if len(todos.Todos) != 1 || todos.Todos[0].ID != auditID {
		t.Fatalf("refusal created to-dos: %+v", todos.Todos)
	}

	code, body = resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/task-plans?conversation=conv1", nil)
	if code != http.StatusOK {
		t.Fatalf("plans status %d: %s", code, body)
	}
	var after struct {
		Plans []json.RawMessage `json:"plans"`
	}
	if err := json.Unmarshal(body, &after); err != nil {
		t.Fatal(err)
	}
	if len(after.Plans) != len(before.Plans) {
		t.Fatalf("refusal persisted a plan: %d before, %d after", len(before.Plans), len(after.Plans))
	}

	if got := planCards(); !slices.Equal(got, beforeCards) {
		t.Fatalf("refusal changed plan cards: %v -> %v", beforeCards, got)
	}

	// Correct the request in the same turn by staying within the audit's read-only scope (#21809).
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": title, "role": "worker", "readonly": true,
		"machine": "box", "cwd": "/code/app", "workspace": "none", "why": "box has the repository",
		"goal":      "Identify the cause of the login crash",
		"prompt":    "Trace the login crash and report the cause without editing files.",
		"done_when": []string{"Cause reported"},
		"continues": auditID, "continues_why": "The audit still needs the crash cause",
	}}})
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" || planID == beforeCards[0] {
		t.Fatalf("expected a new read-only continuation: %v (%s)", err, out)
	}
	plan := staleContinuationPlan(t, s, planID)
	if len(plan.Tasks) != 1 || plan.Tasks[0].TodoID != auditID || plan.Tasks[0].Error != "" {
		t.Fatalf("expected the correction on %s, got %s", auditID, out)
	}
	waitWorkspaceCond(t, "the corrected plan to link a new Agent", func() bool {
		id, startErr, _, agents, _ := findTodoByTitle(t, s, title)
		if startErr != "" {
			t.Fatalf("audit failed to start: %s", startErr)
		}
		return id == auditID && slices.ContainsFunc(agents, func(sid string) bool {
			return sid != "" && sid != firstSession
		})
	})
	if got := h.cleanupStarts(); got != startsBefore+1 {
		t.Fatalf("correction launched %d Agents, want one", got-startsBefore)
	}
	if got := planCards(); len(got) != 2 || !slices.Contains(got, beforeCards[0]) || !slices.Contains(got, planID) {
		t.Fatalf("want the audit and only its correction %s, got %v", planID, got)
	}
}

// TestSameOwnerTurnReadonlyDisjointScopeAllowedAndOverlapBlocked verifies #53539 end-to-end:
// an open read-only probe in the same owner turn does not block unrelated writable tasks on
// provably disjoint machines or repositories, while same-scope, host-dir same-machine, same-title
// and explicit-reference bypass attempts remain strictly refused (#29999).
func TestSameOwnerTurnReadonlyDisjointScopeAllowedAndOverlapBlocked(t *testing.T) {
	store := &preAdmissionStore{&autonomousContStore{dispositionTestStore: newDispositionTestStore()}}
	h := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{"conv1": {{Role: "user", Kind: proto.KindText, Text: "Proceed"}}},
	}
	h.devices = append(h.devices, assistant.Device{
		ID: "box-b", Name: "Box B", Home: "/home/bob", Online: true, Reachable: true, ClaudeVersion: "2.1.0",
	})
	for i := range h.devices {
		if h.devices[i].ID == "box" {
			h.devices[i].HomeReal = "/data/example/home"
		}
	}
	h.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	s := newService(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]string{"machine_id": "server", "main": "conv1"})

	h.setConvItems("conv1", proto.Item{
		ID: "owner-turn-1", TS: time.Now().UTC(), Role: "user", Kind: proto.KindText,
		Text: "Check box host status and fix unrelated issues on box-b",
	})

	// 1. Start a read-only probe in a host directory on box during owner-turn-1.
	const probeTitle = "Inspect box host status"
	if out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":     probeTitle,
		"goal":      "Inspect host status without modifying files",
		"role":      "worker",
		"machine":   "box",
		"cwd":       "/example/home",
		"workspace": "none",
		"readonly":  true,
		"why":       "box is the target host",
		"prompt":    "Check disk usage and report findings.",
		"done_when": []string{"Status reported"},
	}}}); err != nil {
		t.Fatalf("read-only probe task_plan failed: %v (%s)", err, out)
	}
	var probeID string
	waitWorkspaceCond(t, "read-only probe to link its Agent", func() bool {
		id, startErr, _, agents, _ := findTodoByTitle(t, s, probeTitle)
		if startErr != "" {
			t.Fatalf("probe failed to start: %s", startErr)
		}
		probeID = id
		return id != "" && len(agents) > 0
	})
	startsAfterProbe := h.cleanupStarts()

	// 2. Same owner turn: unrelated writable task on box-b WITH distinct_from must succeed.
	if out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Fix billing parser on box-b",
		"goal":       "Fix billing parser bug",
		"role":       "worker",
		"machine":    "box-b",
		"cwd":        "/code/repo-b",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box-b holds repo-b",
		"prompt":     "Fix the billing parser regression.",
		"done_when":  []string{"Parser fixed and tested"},
		"distinct_from": []map[string]string{{
			"todo_id": probeID,
			"reason":  "Unrelated implementation on box-b",
		}},
	}}}); err != nil {
		t.Fatalf("unrelated cross-machine writable task with distinct_from was refused: %v (%s)", err, out)
	}
	waitWorkspaceCond(t, "cross-machine writable task to start", func() bool {
		return h.cleanupStarts() == startsAfterProbe+1
	})

	// 3. Same owner turn: unrelated writable task on box-b WITHOUT distinct_from must also succeed.
	if out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Fix invoice export on box-b",
		"goal":       "Fix invoice export bug",
		"role":       "worker",
		"machine":    "box-b",
		"cwd":        "/code/repo-c",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box-b holds repo-c",
		"prompt":     "Fix the invoice export regression.",
		"done_when":  []string{"Export fixed and tested"},
	}}}); err != nil {
		t.Fatalf("unrelated cross-machine writable task without distinct_from was refused: %v (%s)", err, out)
	}
	waitWorkspaceCond(t, "second cross-machine writable task to start", func() bool {
		return h.cleanupStarts() == startsAfterProbe+2
	})
	startsBeforeRefusals := h.cleanupStarts()

	// 4. Same owner turn: writable task on SAME machine while host-dir read-only probe is open stays strictly refused.
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Edit repository on box",
		"goal":       "Modify files on box",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/other",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box holds other repo",
		"prompt":     "Edit files on box.",
		"done_when":  []string{"Edits done"},
		"distinct_from": []map[string]string{{
			"todo_id": probeID,
			"reason":  "Attempt bare distinct_from on same machine",
		}},
	}}}); err == nil || !strings.Contains(err.Error(), probeID) {
		t.Fatalf("same-machine writable task against host-dir probe must be refused naming %s, got %v", probeID, err)
	}

	// 5. Same owner turn: same title even on different machine stays strictly refused.
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      probeTitle,
		"goal":       "Attempt same-title bypass on box-b",
		"role":       "worker",
		"machine":    "box-b",
		"cwd":        "/code/repo-d",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box-b holds repo-d",
		"prompt":     "Apply edits.",
		"done_when":  []string{"Edits done"},
		"distinct_from": []map[string]string{{
			"todo_id": probeID,
			"reason":  "Attempt same-title bypass",
		}},
	}}}); err == nil || !strings.Contains(err.Error(), probeID) {
		t.Fatalf("same-title writable task across machines must be refused naming %s, got %v", probeID, err)
	}

	// 6. Explicit todo token in owner turn stays strictly refused even on different machine/repo.
	h.setConvItems("conv1", proto.Item{
		ID: "owner-turn-2", TS: time.Now().UTC(), Role: "user", Kind: proto.KindText,
		Text: "Apply writable follow-up for " + probeID,
	})
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Apply follow-up on box-b",
		"goal":       "Follow up with writes",
		"role":       "worker",
		"machine":    "box-b",
		"cwd":        "/code/repo-e",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box-b holds repo-e",
		"prompt":     "Apply follow-up edits.",
		"done_when":  []string{"Edits done"},
		"distinct_from": []map[string]string{{
			"todo_id": probeID,
			"reason":  "Attempt explicit-token bypass",
		}},
	}}}); err == nil || !strings.Contains(err.Error(), probeID) {
		t.Fatalf("explicit-token writable task across machines must be refused naming %s, got %v", probeID, err)
	}
	if got := h.cleanupStarts(); got != startsBeforeRefusals {
		t.Fatalf("refused bypasses started %d extra Agent(s)", got-startsBeforeRefusals)
	}

	// 7. Same machine, concrete non-host repo: different repo passes while same repo stays strictly refused.
	h.setConvItems("conv1", proto.Item{
		ID: "owner-turn-3", TS: time.Now().UTC(), Role: "user", Kind: proto.KindText,
		Text: "Audit app repo and also fix unrelated repo-f on box",
	})
	const auditTitle = "Audit app repo on box"
	if out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":     auditTitle,
		"goal":      "Read-only audit of /code/app",
		"role":      "worker",
		"machine":   "box",
		"cwd":       "/code/app",
		"workspace": "none",
		"readonly":  true,
		"why":       "box holds /code/app",
		"prompt":    "Audit /code/app without editing files.",
		"done_when": []string{"Audit complete"},
	}}}); err != nil {
		t.Fatalf("same-machine repo audit failed: %v (%s)", err, out)
	}
	var auditID string
	waitWorkspaceCond(t, "repo audit to link its Agent", func() bool {
		id, startErr, _, agents, _ := findTodoByTitle(t, s, auditTitle)
		if startErr != "" {
			t.Fatalf("audit failed to start: %s", startErr)
		}
		auditID = id
		return id != "" && len(agents) > 0
	})
	startsAfterAudit := h.cleanupStarts()

	// Unrelated concrete repo /code/repo-f on the same machine passes.
	if out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Fix repo-f on box",
		"goal":       "Fix repo-f bug",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/repo-f",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box holds /code/repo-f",
		"prompt":     "Fix repo-f.",
		"done_when":  []string{"Fix verified"},
	}}}); err != nil {
		t.Fatalf("same-machine unrelated repo writable task was refused: %v (%s)", err, out)
	}
	waitWorkspaceCond(t, "same-machine unrelated repo task to start", func() bool {
		return h.cleanupStarts() == startsAfterAudit+1
	})

	// Same repo /code/app with a different title and bare distinct_from stays strictly refused.
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Patch app repo on box",
		"goal":       "Patch /code/app",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/app",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box holds /code/app",
		"prompt":     "Patch /code/app.",
		"done_when":  []string{"Patched"},
		"distinct_from": []map[string]string{{
			"todo_id": auditID,
			"reason":  "Attempt same-repo bypass with bare distinct_from",
		}},
	}}}); err == nil || !strings.Contains(err.Error(), auditID) {
		t.Fatalf("same-repo writable bypass must be refused naming %s, got %v", auditID, err)
	}
	if got := h.cleanupStarts(); got != startsAfterAudit+1 {
		t.Fatalf("same-repo refused bypass started extra Agent(s): %d vs %d", got, startsAfterAudit+1)
	}

	// 8. Linked-home alias (Home=/example/home, HomeReal=/data/example/home): a read-only to-do in
	// /data/example/home/notes MUST block a writable task in /example/home/notes in the same turn.
	h.setConvItems("conv1", proto.Item{
		ID: "owner-turn-4", TS: time.Now().UTC(), Role: "user", Kind: proto.KindText,
		Text: "Inspect notes on box",
	})
	const notesTitle = "Inspect notes directory"
	if out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":     notesTitle,
		"goal":      "Read-only check of notes",
		"role":      "worker",
		"machine":   "box",
		"cwd":       "/data/example/home/notes",
		"workspace": "none",
		"readonly":  true,
		"why":       "box holds notes",
		"prompt":    "Read notes without editing.",
		"done_when": []string{"Notes read"},
	}}}); err != nil {
		t.Fatalf("linked-home read-only audit failed: %v (%s)", err, out)
	}
	var notesID string
	waitWorkspaceCond(t, "linked-home audit to link its Agent", func() bool {
		id, startErr, _, agents, _ := findTodoByTitle(t, s, notesTitle)
		if startErr != "" {
			t.Fatalf("linked-home audit failed to start: %s", startErr)
		}
		notesID = id
		return id != "" && len(agents) > 0
	})
	startsAfterNotes := h.cleanupStarts()

	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      "Edit notes via home alias",
		"goal":       "Modify notes via /example/home/notes",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/example/home/notes",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box holds notes",
		"prompt":     "Edit notes.",
		"done_when":  []string{"Notes edited"},
		"distinct_from": []map[string]string{{
			"todo_id": notesID,
			"reason":  "Attempt linked-home alias bypass",
		}},
	}}}); err == nil || !strings.Contains(err.Error(), notesID) {
		t.Fatalf("linked-home alias writable bypass must be refused naming %s, got %v", notesID, err)
	}
	if got := h.cleanupStarts(); got != startsAfterNotes {
		t.Fatalf("linked-home alias refused bypass started extra Agent(s): %d vs %d", got, startsAfterNotes)
	}
}
