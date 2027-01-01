package codexdaemon

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/rpc"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

type settingsCase struct {
	n                       *Registry
	c                       *Remote
	Server                  *codexdriver.Server
	ThreadID, OtherID, Home string
}

func paneSettings(t *testing.T) settingsCase { return externalSettings(t, remoteRaw) }
func externalSettings(t *testing.T, ids ...string) settingsCase {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, n.defaultHome(), "one", ids...)
	return settingsCase{n, c, f, remoteRaw, remoteOther, f.Home}
}
func (h settingsCase) SetModel(ctx context.Context, id, model, mode, effort string) error {
	n, c := h.n, h.c
	other := func(string) bool { return false }
	if err := modelpool.ModeChangeRefusal(ctx, id, mode, false, other, other, func(id string) bool {
		st, _ := n.state.Get(id)
		return st.DispatchReadonly()
	}); err != nil {
		return err
	}
	_, th, _ := n.Owner(id)
	_, err := n.SetSettings(ctx, id, c, th, model, mode, effort)
	return err
}
func (h settingsCase) Row(t *testing.T, id string) proto.Session {
	n := h.n
	_, th, err := n.Owner(id)
	if err != nil {
		t.Fatal(err)
	}
	row := proto.Session{SessionID: id, Model: th.model, Effort: th.effort, Capabilities: &proto.SessionCapabilities{Send: true}}
	n.SpeedRow(&row)
	return row
}
func (h settingsCase) Request(t *testing.T, method string, p map[string]any) (map[string]any, error) {
	set := h.SetModel
	if method != "session.modes" {
		t.Fatalf("unexpected method %s", method)
	}
	model, _ := p["model"].(string)
	effort, _ := p["effort"].(string)
	return nil, set(t.Context(), p["session_id"].(string), model, p["permission_mode"].(string), effort)
}
func (h settingsCase) HasControl(id string) bool {
	n, c := h.n, h.c
	owner, th, ok := n.EffortThread(id)
	return ok && owner == c && th.permissions.Supported()
}
func (h settingsCase) AwaitApproval() {
	c := h.c
	c.mu.Lock()
	c.asks["waiting"] = &remoteAsk{thread: remoteRaw, cancel: func() {}}
	active := c.threads[remoteRaw]
	active.turn = "existing"
	active.status = proto.StatusBlocked
	c.threads[remoteRaw] = active
	c.mu.Unlock()
}
func (h settingsCase) Guard(name string) {
	c, n := h.c, h.n
	if name == "readonly" {
		recordtest.Put(n.state, remoteRaw, recordtest.Row{DispatchReadonly: true})
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	th := c.threads[remoteRaw]
	switch name {
	case "missing":
		th.permissions = codex.ThreadPermissions{}
	case "subagent":
		th.parent = remoteOther
	case "sandbox", "profile":
		raw := `{"approvalsReviewer":"user","approvalPolicy":"never","sandbox":{"type":"readOnly"}}`
		if name == "profile" {
			raw = `{"approvalsReviewer":"user","approvalPolicy":"on-request","activePermissionProfile":{"id":"managed"},"sandbox":{"type":"workspaceWrite"}}`
		}
		var reply codex.ThreadReply[threadData]
		if err := json.Unmarshal([]byte(raw), &reply); err != nil {
			panic(err)
		}
		reply.Observe(&th.permissions)
	}
	c.threads[remoteRaw] = th
}

func workspacePolicy(home string) map[string]any {
	return map[string]any{"type": "workspaceWrite", "networkAccess": false, "writableRoots": []string{home}, "excludeSlashTmp": true, "excludeTmpdirEnvVar": true}
}

func permissionPane(t *testing.T, setup func(*testing.T) settingsCase) settingsCase {
	t.Helper()
	h := setup(t)
	connectPermissionThread(t, h, h.ThreadID)
	return h
}

func connectPermissionThread(t *testing.T, h settingsCase, id string) {
	f := h.Server
	t.Helper()
	f.Responds(func(method string, p map[string]any) (any, bool) {
		switch method {
		case "configRequirements/read":
			return map[string]any{"requirements": nil}, true
		case "thread/resume":
			return map[string]any{"thread": map[string]any{"id": p["threadId"]}, "model": "first", "reasoningEffort": "low", "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": workspacePolicy(h.Home)}, true
		case "thread/settings/update":
			if len(p) == 1 {
				return map[string]any{}, true
			}
			f.Push(map[string]any{"method": "thread/settings/updated", "params": map[string]any{"threadId": p["threadId"], "threadSettings": map[string]any{"model": "second", "effort": "high", "approvalPolicy": p["approvalPolicy"], "approvalsReviewer": "user", "sandboxPolicy": p["sandboxPolicy"]}}})
		}
		return nil, false
	})
	if err := h.c.Join(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	if !h.HasControl(id) {
		t.Fatal("native support not established")
	}
}

func permissionWrites(f *codexdriver.Server) []map[string]any {
	var writes []map[string]any
	for _, params := range f.Sent("thread/settings/update") {
		if len(params) > 1 {
			writes = append(writes, params)
		}
	}
	return writes
}

func checkAgentPermissionExternalIsolation(t *testing.T, h settingsCase) {
	f := h.Server
	id := h.n.Register(h.Home, h.ThreadID, "")
	other := h.n.Register(h.Home, h.OtherID, "")
	connectPermissionThread(t, h, id)
	connectPermissionThread(t, h, other)
	before := threadOf(h.c, h.OtherID).permissions
	if _, err := h.Request(t, "session.modes", map[string]any{"session_id": id, "permission_mode": proto.ModeBypass, "model": "second", "effort": "high"}); err != nil {
		t.Fatal(err)
	}
	if current := threadOf(h.c, h.ThreadID); current.permissions.Mode() != proto.ModeBypass || current.model != "second" || current.effort != "high" {
		t.Fatal("native settings not confirmed on selected thread")
	}
	if _, err := h.Request(t, "session.modes", map[string]any{"session_id": id, "permission_mode": proto.ModeDefault}); err != nil {
		t.Fatal(err)
	}
	if got := threadOf(h.c, h.OtherID).permissions; !got.SamePolicy(before) || got.Revision() != before.Revision() || got.Mode() != proto.ModeDefault {
		t.Fatal("other thread was affected")
	}
	if calls := permissionWrites(f); len(calls) != 2 || calls[0]["threadId"] != h.ThreadID || calls[1]["threadId"] != h.ThreadID {
		t.Fatalf("updates=%v", calls)
	}

}

func checkAgentPermissionRoundTrip(t *testing.T, setup func(*testing.T) settingsCase) {
	h := permissionPane(t, setup)
	f := h.Server
	before := threadOf(h.c, h.ThreadID).permissions
	workspace := workspacePolicy(h.Home)
	workspace["writableRoots"] = []any{h.Home}
	if row := h.Row(t, h.ThreadID); row.PermissionMode != proto.ModeDefault || row.Capabilities.PermissionModes != proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass) {
		t.Fatalf("missing native permission choices: %+v mode=%q", row.Capabilities, row.PermissionMode)
	}
	h.AwaitApproval()
	_, err := h.Request(t, "session.modes", map[string]any{"session_id": h.ThreadID, "permission_mode": proto.ModeBypass, "model": "second", "effort": "high"})
	if err != nil {
		t.Fatal(err)
	}
	if row := h.Row(t, h.ThreadID); row.PermissionMode != proto.ModeBypass || row.Model != "second" || row.Effort != "high" {
		t.Fatalf("confirmed settings missing: %s %s %s", row.PermissionMode, row.Model, row.Effort)
	}
	if err := h.SetModel(t.Context(), h.ThreadID, "", proto.ModeDefault, ""); err != nil {
		t.Fatal(err)
	}
	calls := permissionWrites(f)
	if len(calls) != 2 || calls[0]["threadId"] != h.ThreadID || calls[0]["model"] != "second" || calls[0]["effort"] != "high" || calls[0]["approvalPolicy"] != "never" || !reflect.DeepEqual(calls[0]["sandboxPolicy"], map[string]any{"type": "dangerFullAccess"}) {
		t.Fatalf("upgrade: %v", calls)
	}
	if len(calls[1]) != 3 || calls[1]["approvalPolicy"] != "on-request" || !reflect.DeepEqual(calls[1]["sandboxPolicy"], workspace) || !threadOf(h.c, h.ThreadID).permissions.SamePolicy(before) {
		t.Fatalf("failed to restore exact sandbox: %v", calls[1])
	}
	if !h.c.HasThreadAsk(h.ThreadID) || threadOf(h.c, h.ThreadID).turn != "existing" || f.Count("turn/start")+f.Count("turn/steer")+f.Count("turn/interrupt")+f.Count("turn/settings/update") != 0 {
		t.Fatal("changing settings interfered with approval or current turn")
	}
	if f.ReplyCount() != 0 {
		t.Fatal("answered an approval")
	}
}

func checkAgentPermissionUnconfirmed(t *testing.T, setup func(*testing.T) settingsCase) {
	h := permissionPane(t, setup)
	f := h.Server
	f.Responds(func(method string, p map[string]any) (any, bool) {
		return map[string]any{"requirements": nil}, method == "configRequirements/read"
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := h.SetModel(ctx, h.ThreadID, "", proto.ModeBypass, ""); socketCode(err) != proto.CodeModesCodexUnconfirmed {
		t.Fatalf("empty response was not proof: %v", err)
	}
	if !threadOf(h.c, h.ThreadID).permissions.Uncertain() || h.n.Send(t.Context(), h.ThreadID, "next", nil) == nil || f.Count("turn/start") != 0 {
		t.Fatal("unverified permissions allowed a turn")
	}
}

func checkAgentPermissionGuards(t *testing.T, setup func(*testing.T) settingsCase) {
	for _, name := range []string{"managed", "readonly", "subagent", "missing", "sandbox", "profile", "unsupported"} {
		t.Run(name, func(t *testing.T) {
			h := permissionPane(t, setup)
			f := h.Server
			switch name {
			case "managed":
				f.Responds(func(method string, p map[string]any) (any, bool) {
					return map[string]any{"requirements": map[string]any{"allowedSandboxModes": []string{"workspace-write"}}}, method == "configRequirements/read"
				})
			case "readonly":
				h.Guard(name)
			case "unsupported":
				f.RejectMethod("thread/settings/update", -32601)
			default:
				h.Guard(name)
			}
			err := h.SetModel(t.Context(), h.ThreadID, "second", proto.ModeBypass, "high")
			if err == nil || pendingEffort(h.n, h.ThreadID) != "" || name != "unsupported" && len(permissionWrites(f)) != 0 {
				t.Fatalf("unsafe request: %v, %v", err, permissionWrites(f))
			}
			if row := h.Row(t, h.ThreadID); row.Capabilities != nil && row.Capabilities.PermissionModes != 0 {
				t.Fatalf("unsafe capabilities: %+v", row.Capabilities)
			}
			// Only a session dispatched read-only is told so, whatever else keeps its mode fixed (#46122).
			var why struct {
				DispatchReadonly bool `json:"dispatch_readonly"`
			}
			if refused, ok := errors.AsType[*rpc.Error](err); ok {
				_ = json.Unmarshal(refused.Data, &why)
			}
			if why.DispatchReadonly != (name == "readonly") {
				t.Errorf("dispatch_readonly = %t: %v", why.DispatchReadonly, err)
			}
		})
	}
}

func checkSettingsReadbackMismatch(t *testing.T, setup func(*testing.T) settingsCase) {
	h := permissionPane(t, setup)
	f := h.Server
	f.Responds(func(method string, p map[string]any) (any, bool) {
		return map[string]any{"thread": map[string]any{"id": h.ThreadID, "model": "first", "reasoningEffort": "low"}}, method == "thread/read"
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := h.SetModel(ctx, h.ThreadID, "second", "", "high"); socketCode(err) != proto.CodeModesCodexUnconfirmed {
		t.Fatalf("ack without application: %v", err)
	}
}
func TestCodexAgentPermissionExternalIsolation(t *testing.T) {
	checkAgentPermissionExternalIsolation(t, externalSettings(t, remoteRaw, remoteOther))
}
func TestCodexAgentPermissionRoundTrip(t *testing.T) {
	checkAgentPermissionRoundTrip(t, paneSettings)
}
func TestCodexAgentPermissionUnconfirmed(t *testing.T) {
	checkAgentPermissionUnconfirmed(t, paneSettings)
}
func TestCodexAgentPermissionGuards(t *testing.T) {
	checkAgentPermissionGuards(t, paneSettings)
}
func TestCodexSettingsReadbackMismatch(t *testing.T) {
	checkSettingsReadbackMismatch(t, paneSettings)
}
