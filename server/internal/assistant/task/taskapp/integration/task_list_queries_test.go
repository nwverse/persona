package integration_test

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// statements stands between a manager and Postgres and counts each statement the manager runs, by its text.
type statements struct {
	mu  sync.Mutex
	ran map[string]int
}

func (s *statements) take() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	ran := s.ran
	s.ran = map[string]int{}
	return ran
}

// through is dsn by way of s.
func (s *statements) through(t *testing.T, dsn string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	network, address := "tcp", net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port))
	if strings.HasPrefix(cfg.Host, "/") {
		network, address = "unix", fmt.Sprintf("%s/.s.PGSQL.%d", cfg.Host, cfg.Port)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			from, err := l.Accept()
			if err != nil {
				return
			}
			to, err := net.Dial(network, address)
			if err != nil {
				_ = from.Close()
				continue
			}
			go func() { _, _ = io.Copy(from, to); _ = from.Close() }()
			go func() { s.relay(from, to); _ = to.Close() }()
		}
	}()
	q := u.Query()
	q.Set("sslmode", "disable")
	q.Del("host")
	q.Del("port")
	u.Host, u.RawQuery = l.Addr().String(), q.Encode()
	return u.String()
}

// relay hands on what the manager sends, message by message: Parse names a statement's text, Bind runs it, and Query is
// a text run at once.
func (s *statements) relay(from io.Reader, to io.Writer) {
	in := bufio.NewReader(from)
	texts := map[string]string{}
	for started := false; ; started = true {
		var kind []byte // the first message has none
		if started {
			kind = make([]byte, 1)
			if _, err := io.ReadFull(in, kind); err != nil {
				return
			}
		}
		head := make([]byte, 4)
		if _, err := io.ReadFull(in, head); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(head)-4)
		if _, err := io.ReadFull(in, body); err != nil {
			return
		}
		if started {
			first, rest, _ := strings.Cut(string(body), "\x00")
			second, _, _ := strings.Cut(rest, "\x00")
			ran := ""
			switch kind[0] {
			case 'P':
				texts[first] = second
			case 'B': // the portal, then the statement
				ran = texts[second]
			case 'Q':
				ran = first
			}
			if ran != "" {
				s.mu.Lock()
				s.ran[strings.Join(strings.Fields(ran), " ")]++
				s.mu.Unlock()
			}
		}
		if _, err := to.Write(append(append(kind, head...), body...)); err != nil {
			return
		}
	}
}

// mixedTasks is a manager with n tasks in the kinds a list has, ten by ten: two open decisions that offer execution, a
// piece of a request whose pieces are accepted in turn, one an Agent works on and six closed ones, one of them long ago.
// One of the two decisions is about a task from a plan, under a direction lead.
func mixedTasks(t *testing.T, n int, count *statements) func(method, target, body string) []byte {
	t.Helper()
	ctx := t.Context()
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	_, dsn := openIsolatedManagerDBWithURL(t)
	d, err := db.Open(ctx, count.through(t, dsn), db.ManagerSet)
	must("open", err)
	t.Cleanup(d.Close)
	store := repositorystore.New(d) // it gives d the rules a review is written by
	raw, err := pgx.Connect(ctx, dsn)
	must("connect", err)
	defer func() { _ = raw.Close(ctx) }()

	// Half of the decisions are a direction lead's, who has a model of their own.
	must("settings", d.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "conv1", "leaders": []string{"lead1"}}))
	must("direction", d.PutSetting(ctx, "assistant.directions", map[string]any{"lead1": map[string]any{"machine_id": "server", "by": "user", "at": time.Now(), "name": "Example"}}))
	must("pin", d.PutSetting(ctx, models.DirectionPinsKey, map[string]any{"lead1": map[string]any{"direction_id": "lead1", "provider": "launcher.codex", "model": "p"}}))
	must("profiles", d.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{Profiles: []models.ModelProfile{{ID: "example", Name: "Example", DefaultRole: "dev",
		Tiers: map[string]models.ModelTier{"dev": {Launcher: "claude", Model: "m", PermissionMode: "acceptEdits"}, "core": {Launcher: "codex", Model: "c"}}}}}))
	must("profile in use", d.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "example"}))
	must("agent.new", d.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{Revision: 1, Binding: w.ModelBinding{Provider: "launcher.claude", PermissionMode: proto.ModeBypass}}))

	must("provider", d.PutSetting(ctx, models.LaunchersManagedKey, json.RawMessage(`[{"name":"work","kind":"api","base_url":"https://api.example.com","model":"x","models":[{"id":"x"},{"id":"y"}],"share":"all"}]`)))

	now := time.Now().UTC().Truncate(time.Microsecond)
	must("request", d.CreateTodo(ctx, db.TodoRow{ID: "todo_request", Title: "A request in pieces", ItemType: db.ItemTypeTask, RequireAcceptedAfter: true, CreatedAt: now, UpdatedAt: now}))
	var sessions []proto.Session
	asks := map[string]any{}
	for i := range n {
		id, session, kind := fmt.Sprintf("todo_%03d", i), fmt.Sprintf("worker-%03d", i), i%10
		at := now.Add(-time.Duration(n-i) * time.Minute)
		if kind == 9 {
			at = at.Add(-30 * 24 * time.Hour)
		}
		row := db.TodoRow{ID: id, Title: "Example task " + id, Notes: "What to do", ItemType: db.ItemTypeTask, Origin: "conv1", CreatedAt: at, UpdatedAt: at}
		state, verdict := "", ""
		switch {
		case kind < 2:
			state, verdict = "needs_user", "needs_user"
			if kind == 1 { // started from a plan
				row.PlanID = "plan_" + id
			}
		case kind == 2:
			row.PartOf = "todo_request"
		case kind > 3:
			done := at.Add(time.Minute)
			row.DoneAt, row.DoneBy, state, verdict = &done, db.DoneByReview, "accepted", "accepted"
		}
		must("task", d.CreateTodo(ctx, row))
		reviews := json.RawMessage(`[]`)
		if verdict != "" {
			reviews = json.RawMessage(fmt.Sprintf(`[{"at":%q,"verdict":%q,"note":"What was seen"}]`, at.Format(time.RFC3339Nano), verdict))
		}
		must("supervision", d.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: []string{"conv1", "lead1"}[kind%2], DoneWhen: []string{"It works"}, State: state, Reviews: reviews, UpdatedAt: at}))
		if kind == 2 { // it waits for the closed task before it
			_, err := raw.Exec(ctx, `INSERT INTO todo_blockers (id, todo_id, kind, target_ref, condition_json, state, created_at, updated_at, legacy_after)
				VALUES ($1, $2, 'todo_done', $3, '{}', 'active', $4, $4, true)`, "blocker_"+id, id, fmt.Sprintf("todo_%03d", max(0, i-3)), at)
			must("prerequisite", err)
			continue
		}
		_, err := d.LinkTodoAgentOfDoneTask(ctx, id, "box", session, "Worker", "/code/app", "claude", "", "", "", at)
		must("agent", err)
		if kind != 9 {
			sessions = append(sessions, proto.Session{SessionID: session, MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app", PermissionMode: []string{proto.ModePlan, "", proto.ModeDefault}[min(kind, 2)], Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: at})
		}
		if kind > 1 {
			continue
		}
		// The offers differ by what is stored of each: the role it was started with, the one it last ran on, its plan.
		role := []string{"dev", "core"}[i/10%2]
		if kind == 0 {
			launch := fmt.Sprintf(`{"machine_id":"box","runtime":"claude","launcher":"claude","capability":"readonly","preset":%q,"todo":%q}`, role, id)
			must("custody", d.PutCustody(ctx, db.CustodyRow{ChildMachine: "box", ChildSession: session, ParentKind: db.CustodyParentConversation, ParentSession: "conv1", TodoID: id, ResolvedLaunch: json.RawMessage(launch)}))
		} else {
			must("plan", d.CreateTaskPlan(ctx, db.TaskPlanRow{ID: "plan_" + id, Conversation: "conv1", State: "started", CreatedAt: at, UpdatedAt: at,
				Tasks: json.RawMessage(fmt.Sprintf(`[{"title":"Look","prompt":"Look","todo_id":%q,"machine":"box","cwd":"/code/app","tier":%q,"readonly":true}]`, id, role))}))
		}
		must("dispatch", d.PutModelRouting(ctx, db.ModelRoutingRow{At: at, TodoID: id, SessionID: session, ProfileID: "example", Active: true, Tier: role, Of: 1, Launcher: "claude", Model: "m", Detail: json.RawMessage(`{}`)}))
		why, choice := "irreversible", "Repair"
		if kind == 1 { // the owner may be offered a rule for the next time, which also asks where the plan ran
			why, choice = "timing", "Merge"
		}
		asks[id] = map[string]any{"message_id": "", "no_card": true, "machine_id": "server", "session_id": "conv1", "changed": "", "how": "", "asked_at": at.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "headline": "Choose the next step", "reason": "A fix is needed", "recommend": choice, "why_owner": why,
			"options": []map[string]any{{"label": choice, "leads_to": "Edit the code", "grants_execute": true, "execution_permission": map[string]any{"mode": proto.ModeDefault, "source": "agent", "allowed_modes": []string{}, "workspace": "/code/app"}},
				{"label": "Look", "leads_to": "Keep reading"}}}
	}
	must("decisions", d.PutSetting(ctx, "assistant.acceptance", asks))
	hub := newPermTestHub(proto.Launcher{Name: "claude", Agent: "claude"}, proto.Launcher{Name: "codex", Agent: "codex"}, proto.Launcher{Name: "work", Agent: "claude"})
	hub.setSessions("box", sessions...)
	hub.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/server"},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/server"})
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(svc.Close)
	return func(method, target, body string) []byte {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, "full")
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %.300s", method, target, res.Code, res.Body)
		}
		return res.Body.Bytes()
	}
}

const everyOpenTask = "/api/v1/tasks?filter=active&limit=200&cards=waiting"

// A task list runs the same statements the same number of times however many tasks there are: twenty times the tasks,
// open decisions and pieces included, add none. That holds for a list that changed and for one that is checked and
// answered as it was.
func TestTaskListStatementsDoNotGrowWithTheTasks(t *testing.T) {
	fewest := func(n int) (rebuilt, checked map[string]int) {
		count := &statements{ran: map[string]int{}}
		do := mixedTasks(t, n, count)
		do(http.MethodGet, everyOpenTask, "")
		read := func(least map[string]int) map[string]int {
			count.take()
			do(http.MethodGet, everyOpenTask, "")
			ran := count.take()
			for text := range least { // what runs beside the request is in some rounds only
				least[text] = min(least[text], ran[text])
			}
			if least == nil {
				return ran
			}
			return least
		}
		for round := range 5 {
			do(http.MethodPatch, "/api/v1/todos/todo_003", fmt.Sprintf(`{"title":"Title %d"}`, round))
			rebuilt = read(rebuilt)
			checked = read(checked)
		}
		return rebuilt, checked
	}
	fewRebuilt, fewChecked := fewest(10)
	manyRebuilt, manyChecked := fewest(200)
	for name, ran := range map[string][2]map[string]int{"after a change": {fewRebuilt, manyRebuilt}, "as it was": {fewChecked, manyChecked}} {
		total := 0
		for text, times := range ran[1] {
			total += times
			// One or two more can be work beside the request that fell into every round; twenty times the tasks cannot.
			if before := ran[0][text]; times > before+2 {
				t.Errorf("%s: with 200 tasks this runs %d times, with 10 it ran %d times: %.200s", name, times, before, text)
			}
		}
		if total == 0 {
			t.Errorf("%s: no statement was counted", name)
		}
		t.Logf("%s: %d statements", name, total)
	}
}

// What a list reads for all its decisions at once goes to each one as reading that task alone gives it.
func TestListedOffersAreEachTasksOwn(t *testing.T) {
	do := mixedTasks(t, 40, &statements{ran: map[string]int{}})
	type task struct {
		ID                   string
		Ask                  json.RawMessage
		PrerequisiteBlockers json.RawMessage `json:"prerequisite_blockers"`
	}
	read := func(target string, out any) {
		t.Helper()
		if err := json.Unmarshal(do(http.MethodGet, target, ""), out); err != nil {
			t.Fatal(err)
		}
	}
	var list struct{ Todos []task }
	var cards struct{ Cards []struct{ Task task } }
	read("/api/v1/todos", &list)
	read(everyOpenTask, &cards)
	if len(cards.Cards) != 8 {
		t.Fatalf("%d cards, want the 8 decisions'", len(cards.Cards))
	}
	offers, waits := map[string]bool{}, 0
	for _, row := range append(list.Todos, func() (rows []task) {
		for _, c := range cards.Cards {
			rows = append(rows, c.Task)
		}
		return rows
	}()...) {
		if row.Ask == nil && row.PrerequisiteBlockers == nil {
			continue
		}
		var alone struct{ Todo task }
		read("/api/v1/todos/"+row.ID, &alone)
		if !sameJSON(t, row.Ask, alone.Todo.Ask) {
			t.Errorf("%s in the list asks %s\nalone it asks %s", row.ID, row.Ask, alone.Todo.Ask)
		}
		if row.PrerequisiteBlockers != nil {
			waits++
			if !sameJSON(t, row.PrerequisiteBlockers, alone.Todo.PrerequisiteBlockers) || string(row.PrerequisiteBlockers) == "[]" {
				t.Errorf("%s in the list waits for %s, alone for %s", row.ID, row.PrerequisiteBlockers, alone.Todo.PrerequisiteBlockers)
			}
		}
		if row.Ask != nil {
			var ask struct {
				Options []struct {
					Permission *w.TodoExecutionPermission `json:"execution_permission"`
				}
			}
			if err := json.Unmarshal(row.Ask, &ask); err != nil || len(ask.Options) != 2 || ask.Options[0].Permission == nil {
				t.Fatalf("%s offers nothing: %v %s", row.ID, err, row.Ask)
			}
			p := ask.Options[0].Permission
			offers[p.RoleHandle+" "+p.Launcher+" "+p.Reason] = true
		}
	}
	if waits != 4 || len(offers) < 2 {
		t.Errorf("%d pieces wait, offers %v: this test needs 4 and different ones", waits, offers)
	}
}

func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}
