package models

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// Cursor main-assistant setting: stored under launchers.cursor_assistant (bool, default true when unset; only an
// explicit false disables it) and pushed to nodes via node.configure {"cursor_assistant": bool} on new connections
// (NodeConnectCalls) and whenever the user toggles it in Settings › Model Providers. A node advertises Assistant=true
// on its built-in Cursor launcher whenever this gate is enabled, Cursor ACP is enabled, and its cursor-acp bridge is
// connected; the manager then allows Cursor for Main Chat (assistant / assistant.main) on nodes advertising that
// capability.

const (
	LaunchersCursorAssistantKey = "launchers.cursor_assistant"
	cursorAssistantField        = "cursor_assistant"
)

// CursorAssistantEnabled reports whether Cursor is enabled for Persona Main Chat
// (default: true when unset; only an explicit stored false disables it).
func (c *Component) CursorAssistantEnabled(ctx context.Context) bool {
	st := c.host.Store()
	if st == nil {
		return true
	}
	var enabled bool
	found, err := MemoSetting(ctx, st, LaunchersCursorAssistantKey, &enabled)
	if err != nil || !found {
		return true
	}
	return enabled
}

// SetCursorAssistantEnabled persists the Cursor Main Chat switch, pushes node.configure to online nodes,
// and refreshes cached launcher capabilities so Model Configuration reflects the change immediately.
func (c *Component) SetCursorAssistantEnabled(ctx context.Context, enabled bool) (bool, error) {
	st := c.host.Store()
	if st == nil {
		return false, errors.New("no database")
	}
	if err := st.PutSetting(ctx, LaunchersCursorAssistantKey, enabled); err != nil {
		return false, err
	}
	c.pushCursorAssistantSync(ctx, enabled)
	c.InvalidateLauncherListCache("")
	c.ZshrcLaunchers(ctx, true)
	return enabled, nil
}

// CursorAssistantNodeCall returns the node.configure call informing machine whether Cursor Main Chat is enabled.
func (c *Component) CursorAssistantNodeCall(ctx context.Context, machine string) (devicewire.NodeCall, bool) {
	if machine == "" {
		return devicewire.NodeCall{}, false
	}
	raw, err := json.Marshal(map[string]bool{cursorAssistantField: c.CursorAssistantEnabled(ctx)})
	if err != nil {
		return devicewire.NodeCall{}, false
	}
	return devicewire.NodeCall{MachineID: machine, Method: "node.configure", Params: raw}, true
}

func (c *Component) pushCursorAssistantSync(ctx context.Context, enabled bool) {
	layer := c.host.DeviceLayer()
	if layer == nil {
		return
	}
	raw, err := json.Marshal(map[string]bool{cursorAssistantField: enabled})
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, d := range c.host.DeviceList(ctx) {
		if !d.Online || c.host.MachinePending(ctx, d.ID) {
			continue
		}
		machineID := d.ID
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.cursorPushMu.Lock()
			defer c.cursorPushMu.Unlock()
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if _, err := layer.CallNode(cctx, machineID, "node.configure", raw); err != nil {
				c.host.Logf("[%s] cursor assistant configure: %v", machineID, err)
			}
		}()
	}
	wg.Wait()
}
