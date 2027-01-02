package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const schedLimitText = "You've hit your limit · resets 7pm (Asia/Shanghai)"

type schedNodeAnswer func(machine string, params json.RawMessage) (any, error)

// schedFakeHub is a self-contained assistant.Hub fake for schedule integration tests,
// exercising only exported assistant/schedule/platformtest APIs.
type schedFakeHub struct {
	mu              sync.Mutex
	hello           assistant.Hello
	settings        *assistant.Settings
	sessions        map[string][]proto.Session
	items           []proto.Item
	known           map[string]bool
	doctor          map[string]string
	launcherList    []proto.Launcher
	calls           []assistant.DeviceCall
	watcherGets     map[int]string
	sends           []map[string]any
	pushes          []assistant.Notification
	stopped         []string
	retired         []string
	nodes           map[string]schedNodeAnswer
	onAssistantSend func(*schedFakeHub, map[string]any)
	failAssistant   error
	made            int
}

func newSchedFakeHub() *schedFakeHub {
	return &schedFakeHub{
		hello:       assistant.Hello{Locale: "zh-Hans"},
		sessions:    map[string][]proto.Session{},
		known:       map[string]bool{},
		doctor:      map[string]string{},
		watcherGets: map[int]string{},
		nodes:       map[string]schedNodeAnswer{},
	}
}

func (f *schedFakeHub) withMachine() *schedFakeHub {
	f.sessions["server"] = nil
	f.hello.Assistant.MachineID = "server"
	return f
}

func readySchedHub() *schedFakeHub {
	f := newSchedFakeHub().withMachine()
	f.doctor = map[string]string{"server": "2.1.308"}
	return f
}

func (f *schedFakeHub) Hello(context.Context) (assistant.Hello, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hello, nil
}

func (f *schedFakeHub) answerNode(method string, fn schedNodeAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[method] = fn
}

func (f *schedFakeHub) setSessions(machine string, list ...proto.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[machine] = slices.Clone(list)
}

func (f *schedFakeHub) setItems(items ...proto.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items = slices.Clone(items)
}

func (f *schedFakeHub) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sends)
}

func (f *schedFakeHub) lastSend(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) == 0 {
		t.Fatal("no assistant.send recorded")
	}
	return maps.Clone(f.sends[len(f.sends)-1])
}

func (f *schedFakeHub) pushed() []assistant.Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]assistant.Notification(nil), f.pushes...)
}

func (f *schedFakeHub) pushedBy(deadline time.Time) []assistant.Notification {
	for {
		if p := f.pushed(); len(p) > 0 || !time.Now().Before(deadline) {
			return p
		}
		<-time.After(10 * time.Millisecond)
	}
}

func (f *schedFakeHub) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *schedFakeHub) watcherReadAfter(from int, sid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := min(from, len(f.calls)); i < len(f.calls); i++ {
		var a map[string]any
		_ = json.Unmarshal(f.calls[i].Params, &a)
		if g := f.watcherGets[i]; g != "" && f.calls[i].Method == assistant.DeviceSessionGet && a["session_id"] == sid {
			return g
		}
	}
	return ""
}

func schedWatcherGoroutine() (string, bool) {
	buf := make([]byte, 1<<14)
	stack := string(buf[:runtime.Stack(buf, false)])
	id, _, _ := strings.Cut(strings.TrimPrefix(stack, "goroutine "), " ")
	return "goroutine " + id, strings.Contains(stack, ".WatchScheduledRun(")
}

func (f *schedFakeHub) DeviceCall(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	idx := len(f.calls)
	f.calls = append(f.calls, p)
	if p.Method == assistant.DeviceSessionGet {
		if g, ok := schedWatcherGoroutine(); ok {
			f.watcherGets[idx] = g
		}
	}
	if p.Device == assistant.DeviceAll && p.Method == assistant.DeviceDevicesList {
		devs := make([]assistant.Device, 0, len(f.sessions))
		for _, id := range slices.Sorted(maps.Keys(f.sessions)) {
			devs = append(devs, assistant.Device{ID: id, Name: id, Online: true, Reachable: true})
		}
		return json.Marshal(map[string]any{"devices": devs, "complete": true})
	}
	list, ok := f.sessions[p.Device]
	if !ok {
		return nil, fmt.Errorf("%w %q", assistant.ErrNoDevice, p.Device)
	}
	if answer := f.nodes[p.Method]; answer != nil {
		out, err := answer(p.Device, p.Params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	var a map[string]any
	_ = json.Unmarshal(p.Params, &a)
	switch p.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": slices.Clone(list)})
	case assistant.DeviceSessionGet:
		for _, s := range list {
			if s.SessionID == a["session_id"] {
				return json.Marshal(map[string]any{"session": s, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistant.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": slices.Clone(f.items)})
	case assistant.DeviceLaunchersList:
		if f.launcherList == nil {
			return nil, errors.New("no launcher list here")
		}
		return json.Marshal(map[string]any{"launchers": f.launcherList})
	case assistantwire.DeviceLaunchersModels:
		return json.Marshal(proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{}})
	case readiness.NodeDoctor:
		checks := []map[string]string{}
		if detail, ok := f.doctor[p.Device]; ok {
			checks = append(checks, map[string]string{"name": "claude-version", "status": "ok", "detail": detail})
		}
		return json.Marshal(map[string]any{"ok": true, "checks": checks})
	case assistant.DeviceAssistantPrepare:
		return json.Marshal(map[string]any{"cwd": "/home/me/.persona/assistant"})
	case assistant.DeviceAssistantSend:
		if f.onAssistantSend != nil {
			f.onAssistantSend(f, a)
		}
		if f.failAssistant != nil {
			return nil, f.failAssistant
		}
		f.sends = append(f.sends, a)
		id, _ := a["session_id"].(string)
		if id == "" {
			f.made++
			id = fmt.Sprintf("s%d", f.made)
			f.known[id] = true
		}
		if a["resume_only"] == true && !f.known[id] {
			return nil, fmt.Errorf("conversation %s is gone", id)
		}
		return json.Marshal(map[string]any{"session_id": id})
	default:
		return json.RawMessage(`{"ok":true}`), nil
	}
}

func (*schedFakeHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*schedFakeHub) AppCall(context.Context, assistantwire.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{"ok":true}`), nil
}
func (f *schedFakeHub) NotifyRequest(_ context.Context, p assistant.NotifyRequest) (assistant.NotifyResult, error) {
	f.mu.Lock()
	f.pushes = append(f.pushes, p.Notification)
	f.mu.Unlock()
	return assistant.NotifyResult{}, nil
}
func (*schedFakeHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*schedFakeHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*schedFakeHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*schedFakeHub) Tell(string, any) error                                   { return nil }

func newSchedService(t *testing.T, f *schedFakeHub) *assistant.Service {
	t.Helper()
	st := new(platformtest.MemStore)
	if f.settings != nil {
		if err := st.PutSetting(context.Background(), "assistant", *f.settings); err != nil {
			t.Fatal(err)
		}
	}
	return newSchedServiceOn(t, f, st)
}

func newSchedServiceOn(t *testing.T, f *schedFakeHub, st assistant.Store) *assistant.Service {
	t.Helper()
	if f.settings != nil && st != nil {
		if err := st.PutSetting(context.Background(), "assistant", *f.settings); err != nil {
			t.Fatal(err)
		}
	}
	svc := assistant.New(assistant.Options{
		Hub:     f,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})
	return svc
}

func scheduleStore(t *testing.T) assistant.Store {
	t.Helper()
	return repositorystore.New(scheduletest.Store(t, schedule.TasksKey, schedule.RoutinesKey, schedule.FollowupsKey, schedule.RunsKey, "assistant"))
}

func newSchedStorelessService(t *testing.T, f *schedFakeHub) *assistant.Service {
	t.Helper()
	if f.settings != nil {
		return newSchedService(t, f)
	}
	svc := assistant.New(assistant.Options{
		Hub:     f,
		Modules: []modapi.Module{},
	})
	return svc
}

// settingsFaultStore wraps platformtest.MemStore and injects read failures on a single key.
type settingsFaultStore struct {
	*platformtest.MemStore
	mu       sync.Mutex
	failRead string
}

func newSettingsFaultStore() *settingsFaultStore {
	return &settingsFaultStore{MemStore: new(platformtest.MemStore)}
}

func (st *settingsFaultStore) setFailRead(key string) {
	st.mu.Lock()
	st.failRead = key
	st.mu.Unlock()
}

func (st *settingsFaultStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	st.mu.Lock()
	failRead := st.failRead
	st.mu.Unlock()
	if key == failRead {
		return false, errors.New("database unavailable")
	}
	return st.MemStore.Setting(ctx, key, out)
}

// flakyScheduleStore keeps settings in memory and fails reads while failRead is set.
// Embeds assistant.Store (interface) rather than *platformtest.MemStore directly so it does
// not inherit MemStore's SettingWithRevision/CompareSetting CAS methods that bypass s.data.
type flakyScheduleStore struct {
	assistant.Store
	mu       sync.Mutex
	failRead bool
	data     map[string][]byte
	puts     int
}

func newFlakyScheduleStore() *flakyScheduleStore {
	return &flakyScheduleStore{Store: new(platformtest.MemStore), data: map[string][]byte{}}
}

func (s *flakyScheduleStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failRead {
		return false, errors.New("database unavailable")
	}
	b, ok := s.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}

func (s *flakyScheduleStore) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.data[key] = b
	s.puts++
	return nil
}

// scheduleWriteStore rejects writes to one key while allowing other keys.
type scheduleWriteStore struct {
	assistant.Store
	gate sync.Mutex
	fail string
}

func (st *scheduleWriteStore) PutSetting(ctx context.Context, key string, value any) error {
	st.gate.Lock()
	fail := st.fail == key
	st.gate.Unlock()
	if fail {
		return errors.New("injected schedule write failure")
	}
	return st.Store.PutSetting(ctx, key, value)
}

func setTasks(s *assistant.Service, tasks ...schedule.Task) *schedule.Schedule {
	sc := s.ScheduleComponent().LoadSchedule(context.Background())
	sc.Mu.Lock()
	sc.Tasks = tasks
	sc.Mu.Unlock()
	return sc
}

func taskByID(s *assistant.Service, id string) (schedule.Task, bool) {
	sc := s.ScheduleComponent().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(id); i >= 0 {
		return sc.Tasks[i], true
	}
	return schedule.Task{}, false
}

func scheduleState(s *assistant.Service) ([]schedule.Task, []schedule.ScheduleRun) {
	sc := s.ScheduleComponent().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	return append([]schedule.Task{}, sc.Tasks...), append([]schedule.ScheduleRun{}, sc.Runs...)
}

func scheduleRuns(s *assistant.Service) []schedule.ScheduleRun {
	_, runs := scheduleState(s)
	return runs
}

func runNow(t *testing.T, h *assistant.Service, id string) (proto.Session, error) {
	t.Helper()
	task, ok := taskByID(h, id)
	if !ok {
		t.Fatalf("no task %s", id)
	}
	now := time.Date(2026, 11, 2, 1, 0, 0, 0, time.UTC)
	return h.ScheduleComponent().RunTask(task, now, now, false, false)
}

func outcome(h *assistant.Service, ref, status, why string) {
	h.ScheduleComponent().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: ref, Title: ref, Status: status, Error: why})
}

func waitRuns(t *testing.T, s *assistant.Service, n int) []schedule.ScheduleRun {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sc := s.ScheduleComponent().LoadSchedule(context.Background())
		sc.Mu.Lock()
		runs := append([]schedule.ScheduleRun(nil), sc.Runs...)
		sc.Mu.Unlock()
		if len(runs) >= n {
			return runs
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d runs, have %+v", n, runs)
		}
		<-time.After(10 * time.Millisecond)
	}
}

func schedRequest(s *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func schedAPIRequest(s *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	return schedRequest(s, method, "/api/v1/assistant/"+path, body)
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func attestScheduleOwner(t *testing.T, s *assistant.Service, f *schedFakeHub, machine, session string) {
	t.Helper()
	ctx := t.Context()
	f.mu.Lock()
	if _, ok := f.sessions[machine]; !ok {
		f.sessions[machine] = []proto.Session{}
	}
	f.mu.Unlock()
	if st := s.Store(); st != nil {
		var origins map[string]map[string]any
		_, _ = st.Setting(ctx, "assistant.origins", &origins)
		if origins == nil {
			origins = map[string]map[string]any{}
		}
		origins[session] = map[string]any{"machine_id": machine, "origin": "user", "by": "start"}
		_ = st.PutSetting(ctx, "assistant.origins", origins)
	}
	if _, err := s.SendParams(ctx, assistant.SendParams{
		MachineID: machine, SessionID: session, Human: true,
		Params: map[string]any{"client_msg_id": "owner-" + session, "text": "每天定时帮我新建或修改这个周期任务"},
	}); err != nil {
		t.Fatal(err)
	}
}

func putTierProfiles(t *testing.T, s *assistant.Service, active string, economy, performance map[string]models.ModelTier) {
	t.Helper()
	ctx := context.Background()
	ps := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: economy},
		{ID: "performance", Name: "Performance", Tiers: performance},
	}}
	if err := s.Store().PutSetting(ctx, models.ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	if err := s.Store().PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: active}); err != nil {
		t.Fatal(err)
	}
}

func modelRecordOf(t *testing.T, s *assistant.Service, purpose string) models.ModelRecord {
	t.Helper()
	var r models.ModelRecord
	_, err := s.Store().Setting(context.Background(), models.ModelRecordKey(purpose), &r)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func setModel(t *testing.T, s *assistant.Service, purpose string, b assistant.ModelBinding) {
	t.Helper()
	r := modelRecordOf(t, s, purpose)
	if err := s.Store().PutSetting(context.Background(), models.ModelRecordKey(purpose), models.ModelRecord{Revision: r.Revision + 1, Binding: b}); err != nil {
		t.Fatal(err)
	}
}

func schedWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-time.After(10 * time.Millisecond)
	}
}

func goroutineGone(id string) bool {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return !strings.Contains("\n\n"+string(buf[:n]), "\n\n"+id+" ")
		}
		buf = make([]byte, 2*len(buf))
	}
}

func endRetryTurn(t *testing.T, n *schedFakeHub, sid string) {
	t.Helper()
	schedWaitFor(t, "the run's watcher to return", func() bool { return goroutineGone(n.watcherReadAfter(0, sid)) })
	s1 := proto.Session{SessionID: sid, Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true, Cwd: "/home/me/.persona/assistant"}
	n.setSessions("server", s1)
	from := n.callCount()
	schedWaitFor(t, "the retry's watcher to read its turn working", func() bool { return n.watcherReadAfter(from, sid) != "" })
	s1.Status, s1.State = proto.StatusOffline, proto.StateIdle
	n.setSessions("server", s1)
	schedWaitFor(t, "the retry's watcher to return", func() bool { return goroutineGone(n.watcherReadAfter(from, sid)) })
}

func limitRun(t *testing.T, n *schedFakeHub, h *assistant.Service, end func(*proto.Session)) string {
	t.Helper()
	h.ScheduleComponent().SetTurnPoll(20 * time.Millisecond)
	n.items = []proto.Item{{Role: "assistant", Kind: "text", Text: schedLimitText}}
	setTasks(h, schedule.Task{ID: "p", Title: "值守", Prompt: "go", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: time.Now().Add(-time.Minute), Enabled: true,
		MachineID: "server", CreatedBy: "assistant"})
	n.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking, State: proto.StateWorking, Assistant: true,
		Cwd: "/home/me/.persona/assistant"})
	from := n.callCount()
	if _, err := runNow(t, h, "p"); err != nil {
		t.Fatal(err)
	}
	schedWaitFor(t, "the run's watcher to read its turn working", func() bool { return n.watcherReadAfter(from, "s1") != "" })
	n.mu.Lock()
	for i := range n.sessions["server"] {
		c := &n.sessions["server"][i]
		c.Status, c.State, c.LastText = proto.StatusDone, proto.StateIdle, schedLimitText
		if end != nil {
			end(c)
		}
	}
	n.mu.Unlock()
	schedWaitFor(t, "the failed run", func() bool {
		sc := h.ScheduleComponent().LoadSchedule(context.Background())
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		return slices.ContainsFunc(sc.Runs, func(r schedule.ScheduleRun) bool {
			return r.RefID == "p" && r.Status == schedule.RunFailed && strings.Contains(r.Error, "You've hit your")
		})
	})
	if p := n.pushedBy(time.Now().Add(2 * time.Second)); len(p) == 0 || p[0].Title != "定时任务失败：值守" {
		t.Fatalf("the failure is pushed: %+v", p)
	}
	return n.watcherReadAfter(from, "s1")
}

func retried(h *assistant.Service) bool {
	sc := h.ScheduleComponent().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	return slices.ContainsFunc(sc.Runs, func(r schedule.ScheduleRun) bool { return r.RefID == "p" && r.Retried })
}

func schedToolCall(t *testing.T, ctx context.Context, s *assistant.Service, machine, session, name string, args json.RawMessage) (string, error) {
	t.Helper()
	res := s.Tool(ctx, assistant.ToolCall{MachineID: machine, SessionID: session, Name: name, Arguments: args})
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].Text
	}
	if res.IsError {
		return "", errors.New(text)
	}
	return text, nil
}
