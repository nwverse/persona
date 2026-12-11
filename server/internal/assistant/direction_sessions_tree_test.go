//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type directionFilingTreeDirection struct {
	ID        string                 `json:"id"`
	Name      string                 `json:"name"`
	Secretary bool                   `json:"secretary"`
	Counts    treeCounts             `json:"counts"`
	Running   bool                   `json:"running"`
	Tasks     []treeTask             `json:"tasks"`
	Sessions  []directionSessionView `json:"sessions"`
}

func directionFilingTreeGet(t *testing.T, s *Service) ([]directionFilingTreeDirection, string) {
	t.Helper()
	raw := directionTreeResponse(t, s, "/api/v1/assistant/directions/tree")
	var out struct {
		Directions []directionFilingTreeDirection `json:"directions"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out.Directions, raw
}

func directionTreeResponse(t *testing.T, s *Service, path string) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("tree: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

const conversationHomesTreePath = "/api/v1/assistant/directions/tree?conversation_homes=1"

func directionFilingTreeMaps(t *testing.T, raw string) []map[string]json.RawMessage {
	t.Helper()
	var out struct {
		Directions []map[string]json.RawMessage `json:"directions"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out.Directions
}

func TestDirectionTreeSessionsAreAdditiveActiveOnlyAndCountsUnchanged(t *testing.T) {
	e := directionFilingEnv(t, nil)
	beforeDirections, beforeRaw := directionFilingTreeGet(t, e.s)
	if len(beforeDirections) != 3 {
		t.Fatalf("fixture directions: %+v", beforeDirections)
	}

	directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_a")
	directionFilingMustPut(t, e.s, "server", "chat-b", "conv_lead_a") // quiet: direction read only
	e.s.originSet(context.Background(), "server", "chat-opened", OriginSpawned, "conv_lead_a", "")
	e.f.mu.Lock()
	for i := range e.f.sessions["server"] {
		switch e.f.sessions["server"][i].SessionID {
		case "chat-a":
			e.f.sessions["server"][i].Status, e.f.sessions["server"][i].State = proto.StatusWorking, proto.StateWorking
		case "chat-opened":
			e.f.sessions["server"][i].State = proto.StateNeedsYou
		}
	}
	e.f.mu.Unlock()

	afterDirections, afterRaw := directionFilingTreeGet(t, e.s)
	a := afterDirections[0]
	if got, want := directionSessionIDs(a.Sessions), []string{"chat-a", "chat-opened"}; !slices.Equal(got, want) {
		t.Fatalf("active direction sessions: got %v, want %v; all=%+v", got, want, a.Sessions)
	}
	if a.Counts != beforeDirections[0].Counts || a.Running != beforeDirections[0].Running || !reflect.DeepEqual(a.Tasks, beforeDirections[0].Tasks) {
		t.Fatalf("filings changed legacy counts/running/tasks: before=%+v after=%+v", beforeDirections[0], a)
	}
	if got := directionMustRead(t, e.s, "", "conv_lead_a"); !slices.Contains(directionSessionIDs(got.Sessions), "chat-b") {
		t.Fatalf("quiet session disappeared from the direction read: %+v", got.Sessions)
	}
	var legacyTree directionTree
	if err := json.Unmarshal([]byte(afterRaw), &legacyTree); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(legacyTree.Directions[0].Sessions, func(row directionSession) bool { return row.Assistant || row.Agent != "" }) {
		t.Fatalf("legacy sessions should omit sidebar navigation fields: %+v", legacyTree.Directions[0].Sessions)
	}

	// Every original direction field retains its wire value, and known-key decoders still accept the response.
	beforeMaps, afterMaps := directionFilingTreeMaps(t, beforeRaw), directionFilingTreeMaps(t, afterRaw)
	if len(beforeMaps) != len(afterMaps) {
		t.Fatalf("direction count changed: %d then %d", len(beforeMaps), len(afterMaps))
	}
	type legacyDirection struct {
		ID        string     `json:"id"`
		Name      string     `json:"name"`
		Secretary bool       `json:"secretary"`
		Counts    treeCounts `json:"counts"`
		Running   bool       `json:"running"`
		Tasks     []treeTask `json:"tasks"`
	}
	for i := range beforeMaps {
		additiveRaw, _ := json.Marshal(afterMaps[i])
		delete(beforeMaps[i], "sessions")
		delete(afterMaps[i], "sessions")
		if !reflect.DeepEqual(beforeMaps[i], afterMaps[i]) {
			t.Fatalf("old fields changed at %d:\nbefore=%v\nafter=%v", i, beforeMaps[i], afterMaps[i])
		}
		var legacy legacyDirection
		if err := json.Unmarshal(additiveRaw, &legacy); err != nil || legacy.ID != afterDirections[i].ID {
			t.Fatalf("known-key decoder rejected additive sessions at %d: %+v, %v", i, legacy, err)
		}
	}
}

func TestDirectionTreePlacesTasksWithTheirLiveConversation(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		name := "legacy task projection"
		if v2 {
			name = "current task projection"
		}
		t.Run(name, func(t *testing.T) {
			e := directionFilingEnv(t, nil)
			setTodosV2Enabled(t, e.s, v2)
			ctx := t.Context()
			directionFilingSetSessions(e,
				proto.Session{SessionID: "chat-archived", Assistant: true, Title: "Old garden ideas"},
				proto.Session{SessionID: "chat-deleted", Assistant: true, Title: "Old art supplies"},
				proto.Session{SessionID: "coding-session", Title: "Standalone work"},
			)
			empty := directionTreeResponse(t, e.s, conversationHomesTreePath)
			var emptyTree map[string]json.RawMessage
			if err := json.Unmarshal([]byte(empty), &emptyTree); err != nil || emptyTree["conversations"] != nil {
				t.Fatalf("empty conversations must be omitted: %v %s", err, empty)
			}
			if _, err := e.s.setArchived(ctx, "server", "chat-archived", true, titleByUser); err != nil {
				t.Fatalf("archive fixture: %v", err)
			}
			if code, _ := doRoute(t, e.s, http.MethodDelete, "/api/v1/assistant/conversations/chat-deleted", `{"machine_id":"server"}`, roleFull); code != http.StatusOK {
				t.Fatalf("delete fixture: %d", code)
			}
			ended := e.task("Finish the reading list", func(td *Todo) {
				supervisedBy("conv_lead_a")(td)
				td.Origin = "conv_lead_a"
			})
			if code, _ := doRoute(t, e.s, http.MethodPost, "/api/v1/assistant/directions/conv_lead_a/end", "", roleFull); code != http.StatusOK {
				t.Fatalf("end fixture: %d", code)
			}
			e.syncLeaders()
			linked := e.task("Compare seed packets", func(td *Todo) {
				td.ConversationID, td.Origin = "chat-a", "chat-b"
				td.Supervision = &Supervision{Supervisor: treeMain}
			})
			legacy := e.task("Look up painting classes", func(td *Todo) { td.Origin = "chat-b" })
			pinned := e.task("Draft the newsletter", supervisedBy("conv_lead_b"))
			fallback := []string{ended, e.task("Handwritten reminder", nil)}
			for _, id := range []string{treeMain, "chat-archived", "chat-deleted", "chat-missing", "coding-session"} {
				fallback = append(fallback, e.task("Sort the supplies", func(td *Todo) { td.ConversationID = id }))
			}
			legacyDirs, rawLegacy := directionFilingTreeGet(t, e.s)
			var legacyTree map[string]json.RawMessage
			if err := json.Unmarshal([]byte(rawLegacy), &legacyTree); err != nil || legacyTree["conversations"] != nil {
				t.Fatalf("legacy response must omit conversations: %v %s", err, rawLegacy)
			}
			allSecretaryTasks := sortedIDs(append(slices.Clone(fallback), linked, legacy)...)
			if sec := legacyDirs[len(legacyDirs)-1]; !sec.Secretary || !slices.Equal(sortedIDs(taskIDs(treeDirection{Tasks: sec.Tasks})...), allSecretaryTasks) ||
				sec.Counts.Planned != len(allSecretaryTasks) {
				t.Fatalf("legacy secretary must keep the compatible fallback: %+v", sec)
			}
			raw := directionTreeResponse(t, e.s, conversationHomesTreePath)
			var tree directionTree
			if err := json.Unmarshal([]byte(raw), &tree); err != nil {
				t.Fatal(err)
			}
			if len(tree.Directions) != 2 || len(tree.Conversations) != 2 {
				t.Fatalf("direction and conversation groups: %+v", tree)
			}
			if d := tree.Directions[0]; d.ID != "conv_lead_b" || !slices.Equal(taskIDs(d), []string{pinned}) {
				t.Fatalf("pinned work: %+v", d)
			}
			sec := tree.Directions[1]
			if !sec.Secretary || !slices.Equal(sortedIDs(taskIDs(sec)...), sortedIDs(fallback...)) {
				t.Fatalf("secretary fallback: got %+v, want %v", sec, fallback)
			}
			for i, want := range []struct{ id, name, task string }{
				{"chat-a", "Original chat title", linked}, {"chat-b", "Second chat", legacy},
			} {
				got := tree.Conversations[i]
				if got.ID != want.id || got.Name != want.name || !slices.Equal(taskIDs(got), []string{want.task}) || got.Counts.Planned != 1 {
					t.Fatalf("conversation %d: %+v, want %+v", i, got, want)
				}
			}
			if todo, _ := e.s.todoNow(linked); todo.Supervision.Supervisor != treeMain {
				t.Fatalf("display placement changed supervision: %+v", todo.Supervision)
			}
		})
	}
}

func TestDirectionTreeConversationSessionsFollowTheirSingleHome(t *testing.T) {
	e := directionFilingEnv(t, nil)
	ctx := t.Context()
	session := func(id, title, state string) proto.Session {
		return proto.Session{SessionID: id, Title: title, Agent: "codex", State: state}
	}
	assistantChild := session("ordinary-direct", "Find botanical gardens", proto.StateWorking)
	assistantChild.Assistant = true
	directionFilingSetSessions(e,
		session("task-agent", "Check morning opening hours", proto.StateWorking),
		session("main-agent", "Plan the walking route", proto.StateWorking),
		session("main-direct", "Check weekend transit", proto.StateWorking),
		assistantChild,
		session("ordinary-waits", "Pick an art museum", proto.StateNeedsYou),
		session("ordinary-idle", "Compare picnic spots", proto.StateIdle),
		session("unknown-direct", "Look up a landmark", proto.StateWorking),
	)
	for sid, parent := range map[string]string{
		"task-agent": "chat-b", "main-direct": treeMain, "ordinary-direct": "chat-a", "ordinary-waits": "chat-a",
		"ordinary-idle": "chat-a", "unknown-direct": "chat-missing",
	} {
		e.s.originSet(ctx, "server", sid, OriginSpawned, parent, "")
	}
	ordinaryTask := e.task("Plan the morning", func(td *Todo) {
		td.ConversationID = "chat-b"
		td.Agents = []TodoAgent{{MachineID: "server", SessionID: "task-agent"}}
	})
	mainTask := e.task("Sketch the itinerary", func(td *Todo) {
		td.Origin = treeMain
		td.Agents = []TodoAgent{{MachineID: "server", SessionID: "main-agent"}}
	})
	var got directionTree
	if err := json.Unmarshal([]byte(directionTreeResponse(t, e.s, conversationHomesTreePath)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Conversations) != 2 {
		t.Fatalf("conversation groups: %+v", got.Conversations)
	}
	a, b := got.Conversations[0], got.Conversations[1]
	if a.ID != "chat-a" || !a.Running || len(a.Tasks) != 0 || a.Counts != (treeCounts{}) || len(a.Sessions) != 2 ||
		a.Sessions[0].SessionID != "ordinary-direct" || a.Sessions[0].Agent != "codex" || !a.Sessions[0].Assistant ||
		a.Sessions[1].SessionID != "ordinary-waits" || a.Sessions[1].Assistant {
		t.Fatalf("direct sessions: %+v", a)
	}
	if b.ID != "chat-b" || !b.Running || !slices.Equal(taskIDs(b), []string{ordinaryTask}) || len(b.Sessions) != 0 {
		t.Fatalf("task Agent should only be under its task: %+v", b)
	}
	sec := got.Directions[len(got.Directions)-1]
	if !sec.Secretary || !sec.Running || !slices.Equal(taskIDs(sec), []string{mainTask}) || len(sec.Sessions) != 1 || sec.Sessions[0].SessionID != "main-direct" {
		t.Fatalf("main chat: %+v", sec)
	}
	for _, d := range slices.Concat(got.Directions, got.Conversations) {
		if slices.ContainsFunc(d.Sessions, func(row directionSession) bool { return row.SessionID == "unknown-direct" }) {
			t.Fatalf("session with an unknown opener: %+v", d)
		}
	}
	scoped := e.s.directionTree(e.s.withExtensionReader(ctx, ""), time.Now())
	if len(scoped.Conversations) != 0 || len(scoped.Directions[len(scoped.Directions)-1].Sessions) != 0 {
		t.Fatalf("extension tree exposed conversation data: %+v", scoped)
	}
}

func TestDirectionTreeUsesRecordedConversationHostWithoutDeviceProbe(t *testing.T) {
	e := directionFilingEnv(t, nil)
	e.leaders()
	e.syncLeaders()
	e.f.setSessions("box", proto.Session{SessionID: "chat-herbs", Assistant: true, Title: "Kitchen garden"})
	e.s.originSet(t.Context(), "box", "chat-herbs", OriginUser, "", "")
	id := e.task("Compare herbs for shade", func(td *Todo) { td.ConversationID = "chat-herbs" })
	var calls []DeviceCall
	ctx := context.WithValue(t.Context(), deviceCallsForTest{}, &calls)
	tree := e.s.directionTree(ctx, time.Now())
	if len(tree.Conversations) != 1 || tree.Conversations[0].ID != "chat-herbs" ||
		!slices.Equal(taskIDs(tree.Conversations[0]), []string{id}) {
		t.Fatalf("recorded conversation host was not used: %+v", tree.Conversations)
	}
	if slices.ContainsFunc(calls, func(call DeviceCall) bool { return call.Method == DeviceDevicesList }) {
		t.Fatal("building the tree performed a remote device discovery")
	}
}

func TestDirectionTreePublishesConversationAndMainSessionChanges(t *testing.T) {
	for _, opener := range []string{"chat-a", treeMain} {
		t.Run(opener, func(t *testing.T) {
			e := directionFilingEnv(t, nil)
			ctx := t.Context()
			e.s.originSet(ctx, "box", "route-agent", OriginSpawned, opener, "")
			e.clock.advance(time.Minute)
			e.s.directionTreeSync(ctx)
			events := e.directionsEvents()
			for _, state := range []string{proto.StateWorking, proto.StateNeedsYou, proto.StateIdle} {
				row := proto.Session{SessionID: "route-agent", Title: "Check trail access", State: state}
				e.f.setSessions("box", row)
				e.s.directionTreeSessions(DeviceSessions{MachineID: "box", Sessions: []proto.Session{row}})
				e.clock.advance(directionTreeSettle)
				events++
				if got := e.directionsEvents(); got != events {
					t.Fatalf("state %s: got %d events, want %d", state, got, events)
				}
				raw := directionTreeResponse(t, e.s, conversationHomesTreePath)
				var tree directionTree
				if err := json.Unmarshal([]byte(raw), &tree); err != nil {
					t.Fatal(err)
				}
				node := tree.Directions[len(tree.Directions)-1]
				if opener != treeMain {
					if state == proto.StateIdle && len(tree.Conversations) == 0 {
						continue
					}
					if len(tree.Conversations) != 1 || tree.Conversations[0].ID != opener {
						t.Fatalf("state %s: %+v", state, tree.Conversations)
					}
					node = tree.Conversations[0]
				}
				if node.Running != (state == proto.StateWorking) {
					t.Fatalf("state %s: running=%v", state, node.Running)
				}
				if state != proto.StateIdle && (len(node.Sessions) != 1 || node.Sessions[0].State != state) {
					t.Fatalf("state %s: %+v", state, node.Sessions)
				}
				if state == proto.StateIdle && len(node.Sessions) != 0 {
					t.Fatalf("idle session remains in tree: %+v", node.Sessions)
				}
				legacy, _ := directionFilingTreeGet(t, e.s)
				if sec := legacy[len(legacy)-1]; sec.Running || len(sec.Sessions) != 0 {
					t.Fatalf("direct session changed legacy secretary activity: %+v", sec)
				}
			}
		})
	}
}

func TestDirectionTreePublishesLegacyOnlyChanges(t *testing.T) {
	e := directionFilingEnv(t, nil)
	setTodosV2Enabled(t, e.s, false)
	now := time.Now().UTC()
	a := e.task("Find spring seeds", func(td *Todo) {
		td.ConversationID, td.CreatedAt, td.UpdatedAt = "chat-a", now.Add(-2*time.Minute), now.Add(-2*time.Minute)
	})
	b := e.task("Prepare the art supplies", func(td *Todo) {
		td.ConversationID, td.CreatedAt, td.UpdatedAt = "chat-b", now.Add(-time.Minute), now.Add(-time.Minute)
	})
	e.s.directionTreeSync(t.Context())
	events := e.directionsEvents()
	modern := directionTreeResponse(t, e.s, conversationHomesTreePath)
	legacyOrder := func() []string {
		legacy, _ := directionFilingTreeGet(t, e.s)
		return taskIDs(treeDirection{Tasks: legacy[len(legacy)-1].Tasks})
	}
	if got := legacyOrder(); !slices.Equal(got, []string{b, a}) {
		t.Fatalf("initial legacy task order: %v", got)
	}
	e.s.todos.mu.Lock()
	e.s.todos.todos[a].UpdatedAt = now
	e.s.todos.mu.Unlock()
	e.s.directionTreeSoon()
	e.s.directionTreeSync(t.Context())
	if got := directionTreeResponse(t, e.s, conversationHomesTreePath); got != modern {
		t.Fatalf("modern tree changed after updating one conversation's only task: %s", got)
	}
	if got := legacyOrder(); !slices.Equal(got, []string{a, b}) {
		t.Fatalf("updated legacy task order: %v", got)
	}
	if got := e.directionsEvents(); got != events+1 {
		t.Fatalf("legacy-only change published %d events, want %d", got, events+1)
	}
}

func TestDirectionTreeOwnTodoAgentNotDuplicatedButReadKeepsFiling(t *testing.T) {
	e := directionFilingEnv(t, nil)
	e.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "agent-own-todo", Agent: "claude",
		Status: proto.StatusWorking, State: proto.StateWorking, Title: "Own to-do agent"})
	directionFilingMustPut(t, e.s, "box", "agent-own-todo", "conv_lead_a")
	todoID := e.task("Owner's own to-do", func(todo *Todo) {
		todo.Agents = []TodoAgent{{MachineID: "box", SessionID: "agent-own-todo"}}
	})

	directions, _ := directionFilingTreeGet(t, e.s)
	if slices.Contains(directionSessionIDs(directions[0].Sessions), "agent-own-todo") {
		t.Fatalf("own-to-do Agent duplicated in direction sessions: %+v", directions[0].Sessions)
	}
	secretary := directions[len(directions)-1]
	if !secretary.Secretary || !slices.ContainsFunc(secretary.Tasks, func(task treeTask) bool { return task.ID == todoID }) {
		t.Fatalf("own to-do left the secretary group: %+v", secretary)
	}
	if got := directionMustRead(t, e.s, "", "conv_lead_a"); !slices.Contains(directionSessionIDs(got.Sessions), "agent-own-todo") {
		t.Fatalf("owner filing lost from direction read: %+v", got.Sessions)
	}
}

func TestDirectionTreeFiledSessionStateChangePublishes(t *testing.T) {
	e := directionFilingEnv(t, nil)
	e.clock.advance(time.Minute)
	directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_a")
	ctx := context.Background()
	e.s.directionTreeSync(ctx)
	first := e.directionsEvents()

	e.f.mu.Lock()
	for i := range e.f.sessions["server"] {
		if e.f.sessions["server"][i].SessionID == "chat-a" {
			e.f.sessions["server"][i].State = proto.StateNeedsYou
		}
	}
	changed := slices.Clone(e.f.sessions["server"])
	e.f.mu.Unlock()
	// There are no task Agents on this computer. Only its filed session can require the rebuild.
	e.s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: changed})
	e.s.dtree.mu.Lock()
	armed := e.s.dtree.armed
	e.s.dtree.mu.Unlock()
	if !armed {
		t.Fatal("a filed session's state change did not schedule a tree rebuild")
	}
	e.clock.advance(directionTreeSettle)
	if got := e.directionsEvents(); got != first+1 {
		t.Fatalf("directions events: got %d, want %d", got, first+1)
	}
}

func TestDirectionFilingDeletedWithAssistantConversation(t *testing.T) {
	e := directionFilingEnv(t, nil)
	directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_a")
	code, _ := doRoute(t, e.s, http.MethodDelete, "/api/v1/assistant/conversations/chat-a", `{"machine_id":"server"}`, roleFull)
	if code != http.StatusOK {
		t.Fatalf("delete conversation: %d", code)
	}
	if got := directionMustRead(t, e.s, "", "conv_lead_a"); slices.Contains(directionSessionIDs(got.Sessions), "chat-a") {
		t.Fatalf("deleted conversation kept its direction row: %+v", got.Sessions)
	}
	var book map[string]json.RawMessage
	found, err := e.s.store().Setting(context.Background(), directionSessionsSettingKey, &book)
	if err != nil || !found {
		t.Fatalf("read filing book: found=%v err=%v", found, err)
	}
	if _, ok := book[runtimeListID("server", "chat-a")]; ok {
		t.Fatalf("deleted conversation kept its filing: %+v", book)
	}
}

func TestDirectionFilingDeletedLeaderOpenedConversationNotListed(t *testing.T) {
	e := directionFilingEnv(t, nil)
	// Origins are retained for history, but a deleted conversation must not reappear through that origin.
	e.s.originSet(context.Background(), "server", "chat-opened", OriginSpawned, "conv_lead_a", "")
	code, _ := doRoute(t, e.s, http.MethodDelete, "/api/v1/assistant/conversations/chat-opened", `{"machine_id":"server"}`, roleFull)
	if code != http.StatusOK {
		t.Fatalf("delete leader-opened conversation: %d", code)
	}
	if got := directionMustRead(t, e.s, "", "conv_lead_a"); slices.Contains(directionSessionIDs(got.Sessions), "chat-opened") {
		t.Fatalf("deleted leader-opened conversation was resurrected by its origin: %+v", got.Sessions)
	}
}

func TestDirectionFilingSurvivesEndingAndRemakingDirection(t *testing.T) {
	e := directionFilingEnv(t, nil)
	directionFilingMustPut(t, e.s, "server", "chat-a", "conv_lead_a")
	if code, _ := doRoute(t, e.s, http.MethodPost, "/api/v1/assistant/directions/conv_lead_a/end", "", roleFull); code != http.StatusOK {
		t.Fatalf("end: %d", code)
	}
	e.s.directionsSync(context.Background())
	ended := directionMustRead(t, e.s, "readonly", "conv_lead_a")
	if ended.EndedAt == nil || !slices.Contains(directionSessionIDs(ended.Sessions), "chat-a") {
		t.Fatalf("ending dropped filings: %+v", ended)
	}
	if code, _ := doRoute(t, e.s, http.MethodPost, "/api/v1/assistant/directions/conv_lead_a/make", "", roleFull); code != http.StatusOK {
		t.Fatalf("make again: %d", code)
	}
	e.s.directionsSync(context.Background())
	current := directionMustRead(t, e.s, "", "conv_lead_a")
	if current.EndedAt != nil || !slices.Contains(directionSessionIDs(current.Sessions), "chat-a") {
		t.Fatalf("remaking did not restore filings: %+v", current)
	}
}

func TestDirectionFilingSurvivesHubAgentDeletionAsNotListed(t *testing.T) {
	e := directionFilingEnv(t, nil)
	e.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "agent-hub-deleted", Agent: "claude", Status: proto.StatusIdle, Title: "Deleted Agent"})
	directionFilingMustPut(t, e.s, "box", "agent-hub-deleted", "conv_lead_a")
	// sessions.deleted lives only in the hub. The manager observes exactly this: no row in the next computer list.
	e.f.setSessions("box")
	got := directionMustRead(t, e.s, "", "conv_lead_a")
	missing := directionFindSession(t, got.Sessions, "agent-hub-deleted")
	if missing.State != "not_listed" || missing.Title != "Deleted Agent" {
		t.Fatalf("reversibly hub-deleted Agent lost its filing: %+v", missing)
	}
}

func TestDirectionReadLiteralRoutesRemainTreeAndOffers(t *testing.T) {
	e := directionFilingEnv(t, nil)
	for path, key := range map[string]string{
		"/api/v1/assistant/directions/tree":   "directions",
		"/api/v1/assistant/directions/offers": "offers",
	} {
		w := httptest.NewRecorder()
		e.s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s captured by direction read: %d %s", path, w.Code, w.Body)
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out[key] == nil {
			t.Fatalf("%s lost its literal response: %v %s", path, err, w.Body)
		}
	}
}
