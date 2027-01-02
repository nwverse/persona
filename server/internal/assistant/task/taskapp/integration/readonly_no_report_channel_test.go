package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type noReportChannelHub struct {
	*readonlyFollowupHub
	launchers []proto.Launcher
	nodeExec  string
	// startHost overrides the host reported on newly started sessions when non-empty.
	startHost string
	// readonlyChannelVerified, when non-nil, is returned as readonly_report_channel_verified on session.start.
	readonlyChannelVerified *bool
	// failing is the computer whose launchers fail their health check. Empty: none was told to.
	failing string
}

func (h *noReportChannelHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case "node.info":
		return json.Marshal(proto.NodeInfo{Executable: h.nodeExec})
	case assistantwire.DeviceLaunchersCheck:
		if h.failing != "" {
			return json.Marshal(proto.LauncherCheck{OK: p.Device != h.failing, Error: "503 upstream unavailable"})
		}
	case "fs.stat": // asked when a task gets its computer only after planning
		return json.RawMessage(`{"stats":[{"path":"/code/app","kind":"dir"}]}`), nil
	case assistantwire.DeviceLaunchersList:
		var in struct {
			Host   string `json:"host"`
			Source string `json:"source"`
		}
		_ = json.Unmarshal(p.Params, &in)
		if len(h.launchers) > 0 {
			// An engine host asks for its ordinary directory: T3 Code's bridge declares no exclusive launcher list, so
			// the node echoes the host with the same shell launchers and host_runtime stays false.
			reply := map[string]any{"launchers": h.launchers}
			if in.Host != "" {
				reply["host"] = in.Host
			}
			return json.Marshal(reply)
		}
	case assistantwire.DeviceLaunchersProbe:
		var args map[string]any
		_ = json.Unmarshal(p.Params, &args)
		name, _ := args["name"].(string)
		for _, l := range h.launchers {
			if l.Name == name {
				return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: l.Agent}})
			}
		}
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: name}})
	case assistantwire.DeviceSessionStart, devicewire.MethodStartBackendSession:
		raw, err := h.readonlyFollowupHub.DeviceCall(ctx, p)
		if err != nil {
			return raw, err
		}
		var req map[string]any
		_ = json.Unmarshal(p.Params, &req)
		perm, _ := req["permission_mode"].(string)
		launcher, _ := req["launcher"].(string)
		host, _ := req["host"].(string)
		if host == "" {
			host = h.startHost
		}
		var resp struct {
			Session                       proto.Session `json:"session"`
			ReadonlyReportChannelVerified *bool         `json:"readonly_report_channel_verified,omitempty"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Session.SessionID != "" {
			resp.ReadonlyReportChannelVerified = h.readonlyChannelVerified
			if perm != "" {
				resp.Session.PermissionMode = perm
			}
			if launcher != "" {
				resp.Session.Launcher = launcher
				for _, l := range h.launchers {
					if l.Name == launcher {
						resp.Session.Agent = l.Agent
						break
					}
				}
				if resp.Session.Agent == "" {
					resp.Session.Agent = launcher
				}
			}
			if host != "" {
				resp.Session.Host = host
			}
			listed := resp.Session.SessionID
			h.resumeFakeHub.mu.Lock()
			if id, _ := req["resume_session_id"].(string); id != "" { // the session itself goes on, as on a real computer
				h.resumeFakeHub.sessions[p.Device] = slices.DeleteFunc(h.resumeFakeHub.sessions[p.Device], func(c proto.Session) bool {
					if c.SessionID == id {
						resp.Session.SessionID, resp.Session.Launcher, resp.Session.Agent = id, c.Launcher, c.Agent
						resp.Session.PermissionMode = cmp.Or(perm, c.PermissionMode)
					}
					return c.SessionID == id
				})
			}
			for i := range h.resumeFakeHub.sessions[p.Device] {
				if h.resumeFakeHub.sessions[p.Device][i].SessionID == listed {
					h.resumeFakeHub.sessions[p.Device][i] = resp.Session
				}
			}
			h.resumeFakeHub.mu.Unlock()
			return json.Marshal(resp)
		}
		return raw, nil
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, p)
}

type noReportChannelDevices struct {
	*legacyFindingsDevices
	hub     *noReportChannelHub
	aliases map[string]string
}

func (d *noReportChannelDevices) Canonical(id string) string {
	if to, ok := d.aliases[id]; ok {
		return to
	}
	return id
}

func (d *noReportChannelDevices) Has(id string) bool {
	if d.legacyFindingsDevices.Has(id) {
		return true
	}
	for _, current := range d.aliases {
		if id == current {
			return true
		}
	}
	return false
}

func (d *noReportChannelDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	s := devices.Summary{ID: id, Name: id, Online: true, Reachable: true}
	if id == "box" {
		s.Executable = d.hub.nodeExec
	}
	if id != "box" && id == d.aliases["box"] {
		s.Home, s.Executable = "/example/home", d.hub.nodeExec
	}
	return s, true
}

func (d *noReportChannelDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func newNoReportChannelEnv(t *testing.T, launchers []proto.Launcher, nodeExec, engine string) (*assistant.Service, *noReportChannelHub, *legacyFindingsStore) {
	t.Helper()
	store := &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()}
	base := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{"conv1": {{Role: "user", Kind: proto.KindText, Text: "Proceed"}}},
	}
	base.devices = []assistant.Device{
		{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Home: "/example/home", Online: true, Reachable: true, ClaudeVersion: "2.1.0", Engine: engine},
	}
	base.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	hub := &noReportChannelHub{
		readonlyFollowupHub: base,
		launchers:           launchers,
		nodeExec:            nodeExec,
		startHost:           engine,
	}
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv1",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	mkService := func() *assistant.Service {
		return newService(assistant.Options{
			Hub:     hub,
			Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: base}, hub: hub},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
	}
	return mkService(), hub, store
}

func dispatchReadonlyTask(t *testing.T, s *assistant.Service, h *noReportChannelHub, title, launcher string, extra map[string]any) (todoID, sessionID string) {
	t.Helper()
	startsBefore := h.cleanupStarts()
	task := map[string]any{
		"title":      title,
		"goal":       "Audit the target without modifying files",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/app",
		"workspace":  "none",
		"why":        "box has the repository",
		"prompt":     "Inspect the repository read-only and summarize findings.",
		"done_when":  []string{"Audit summary reported"},
		"readonly":   true,
		"capability": "readonly",
	}
	if launcher != "" {
		task["launcher"] = launcher
	}
	for k, v := range extra {
		task[k] = v
	}
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		t.Fatalf("readonly task_plan failed: %v (%s)", err, out)
	}
	return waitReadonlyWorker(t, s, h, title, startsBefore)
}

// waitReadonlyWorker waits until the task titled title started its Agent, after startsBefore others, and links it.
func waitReadonlyWorker(t *testing.T, s *assistant.Service, h *noReportChannelHub, title string, startsBefore int) (todoID, sessionID string) {
	t.Helper()
	waitWorkspaceCond(t, "readonly worker to start and link", func() bool {
		if h.cleanupStarts() <= startsBefore {
			return false
		}
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var resp struct {
			Todos []struct {
				ID     string `json:"id"`
				Title  string `json:"title"`
				Agents []struct {
					SessionID string `json:"session_id"`
				} `json:"agents"`
			} `json:"todos"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return false
		}
		for _, td := range resp.Todos {
			if td.Title == title && len(td.Agents) == 1 && td.Agents[0].SessionID != "" {
				todoID = td.ID
				sessionID = td.Agents[0].SessionID
				return true
			}
		}
		return false
	})
	return todoID, sessionID
}

func assertNoReportChannelSession(t *testing.T, store *legacyFindingsStore, todoID, sessionID string) {
	t.Helper()
	var stages map[string]struct {
		Readonly                bool     `json:"readonly"`
		NoReportChannelSessions []string `json:"no_report_channel_sessions"`
	}
	ok, err := store.Setting(t.Context(), db.TodoStagesKey, &stages)
	if err != nil || !ok || !stages[todoID].Readonly ||
		len(stages[todoID].NoReportChannelSessions) != 1 ||
		stages[todoID].NoReportChannelSessions[0] != "box/"+sessionID {
		t.Fatalf("persisted todo stages = %+v (ok=%v, err=%v), want readonly + [box/%s]", stages[todoID], ok, err, sessionID)
	}
}

func finishWorkerSession(h *noReportChannelHub, sessionID, reportText string) {
	// Place the completed turn strictly after the linked timestamp and match the task's prompt so
	// attributedTaskTurn attributes this closeout turn to the dispatched task.
	now := time.Now().UTC().Add(5 * time.Second).Truncate(time.Second)
	h.resumeFakeHub.mu.Lock()
	for i := range h.resumeFakeHub.sessions["box"] {
		if h.resumeFakeHub.sessions["box"][i].SessionID == sessionID {
			h.resumeFakeHub.sessions["box"][i].Status = proto.StatusDone
			h.resumeFakeHub.sessions["box"][i].State = proto.StateIdle
			h.resumeFakeHub.sessions["box"][i].LastText = reportText
			h.resumeFakeHub.sessions["box"][i].UpdatedAt = now
		}
	}
	h.resumeFakeHub.mu.Unlock()
	h.setConvItems(sessionID,
		proto.Item{Role: "user", Kind: proto.KindText, Text: "Inspect the repository read-only and summarize findings.", TS: now.Add(-2 * time.Second)},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: reportText, TS: now},
	)
}
