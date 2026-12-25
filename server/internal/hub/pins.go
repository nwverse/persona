package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pins are the spaces and agents the user keeps at the top of the "Develop" list (saved in Postgres, so a reinstall or
// another phone sees the same). Spaces are "machine/space name" — herdr workspace ids change when herdr restarts,
// names do not; agents are "machine/session id". The wire record lives in hub/httpauth; this alias keeps the root
// persistence, mute logic and white-box tests on the old name.
type Pins = httpauth.PreferencePins

// Mutes use the same shape: muted spaces / agents get no push notifications (finished, needs you) and the phone
// shows them quietly. Same keys as pins.

func (h *Hub) loadMutes(ctx context.Context) Pins {
	p, _ := h.readMutes(ctx)
	return p
}

// readMutes is loadMutes, false when they could not be read (none then; read again next time).
func (h *Hub) readMutes(ctx context.Context) (Pins, bool) {
	h.mutesMu.Lock()
	defer h.mutesMu.Unlock()
	if h.mutes == nil {
		p := Pins{Spaces: []string{}, Sessions: []string{}}
		if h.store != nil {
			if _, err := h.store.Setting(ctx, "mutes", &p); err != nil {
				return Pins{Spaces: []string{}, Sessions: []string{}}, false // try again next time
			}
		}
		h.mutes = &p
	}
	return *h.mutes, true
}

// readPins returns the hub's pinned spaces / agents, false when they could not be read (none then; read again next time).
func (h *Hub) readPins(ctx context.Context) (Pins, bool) {
	h.pinsMu.Lock()
	defer h.pinsMu.Unlock()
	if h.pins == nil {
		p := Pins{Spaces: []string{}, Sessions: []string{}}
		if h.store != nil {
			if _, err := h.store.Setting(ctx, "pins", &p); err != nil {
				return Pins{Spaces: []string{}, Sessions: []string{}}, false // try again next time
			}
		}
		h.pins = &p
	}
	return *h.pins, true
}

// muted reports whether pushes about this session are off (the agent or its space is muted).
func (h *Hub) muted(machineID, sessionID string) bool {
	space := ""
	if m := h.localMachine(machineID); m != nil {
		if s, ok := m.session(sessionID); ok {
			space = s.SpaceName
		}
	}
	return h.mutedAs(machineID, sessionID, space)
}

// mutedAs is muted for a machine under the id the apps know, its session in space (empty: none known).
func (h *Hub) mutedAs(machineID, sessionID, space string) bool {
	p := h.loadMutes(context.Background())
	key := machineID + "/" + sessionID
	if slices.Contains(p.Sessions, key) {
		return true
	}
	if slices.Contains(p.Allowed, key) { // turned back on inside a muted space
		return false
	}
	return space != "" && slices.Contains(p.Spaces, machineID+"/"+space)
}

// pinRoutes mounts the mutes and pins routes in httpauth at the same register point in
// registerAPIRoutes as before; the root keeps persistence, the cache and the manager signals.
func (h *Hub) pinRoutes(api *http.ServeMux) {
	httpauth.RegisterPreferenceRoutes(api, h.preferenceDeps())
}

// preferenceDeps binds the mutes/pins routes to the root store, cache and change signals.
func (h *Hub) preferenceDeps() httpauth.PreferenceDeps {
	return httpauth.PreferenceDeps{
		ReadMutes: h.readMutes,
		SaveMutes: h.saveMutes,
		ReadPins:  h.readPins,
		SavePins:  h.savePins,
	}
}

// saveMutes persists the normalized mutes, refreshes the cache, tells the manager and broadcasts
// the preference event. The HTTP decoding and status mapping live in httpauth.
func (h *Hub) saveMutes(ctx context.Context, p Pins) error {
	if h.store == nil {
		return httpauth.ErrNoDatabase
	}
	if err := h.store.PutSetting(ctx, "mutes", p); err != nil {
		return err
	}
	h.mutesMu.Lock()
	h.mutes = &p
	h.mutesMu.Unlock()
	h.mutesChanged() // the manager decides the pushes (fleet_link.go)
	h.broadcastAgentPreferenceEvent(proto.MutesEventType)
	return nil
}

// savePins persists the normalized pins, refreshes the cache, tells the manager and broadcasts
// the preference event. The HTTP decoding and status mapping live in httpauth.
func (h *Hub) savePins(ctx context.Context, p Pins) error {
	if h.store == nil {
		return httpauth.ErrNoDatabase
	}
	if err := h.store.PutSetting(ctx, "pins", p); err != nil {
		return err
	}
	h.pinsMu.Lock()
	h.pins = &p
	h.pinsMu.Unlock()
	h.pinsChanged() // the manager ranks Highlights by pins (fleet_link.go)
	h.broadcastAgentPreferenceEvent(proto.PinsEventType)
	return nil
}

func (h *Hub) broadcastAgentPreferenceEvent(typ proto.AgentPreferenceEventType) {
	b, err := json.Marshal(proto.AgentPreferenceEvent{Type: typ})
	if err == nil {
		h.broadcastRaw(string(typ), b)
	}
}

// renameSpace renames a herdr workspace and carries its pins / mutes over (they are keyed by "machine/name").
func (h *Hub) renameSpace(w http.ResponseWriter, r *http.Request, m *Machine) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decodeJSONBody(w, r, &in, 4<<10); err != nil || strings.TrimSpace(in.Name) == "" {
		writeBodyErr(w, err, errors.New("name is required"))
		return
	}
	wid, name := r.PathValue("wid"), strings.TrimSpace(in.Name)
	old, inWorkspace := "", ""
	for _, s := range m.sessionList() {
		if s.SpaceID == wid && s.SpaceName != "" {
			old = s.SpaceName
			break
		}
		// A runtime session's workspace stands for the space it is in (Paseo's project, which Android names that way).
		if inWorkspace == "" && s.SourceKind == "runtime" && s.WorkspaceID == wid && s.SpaceName != "" {
			inWorkspace = s.SpaceName
		}
	}
	if old == "" {
		old = inWorkspace
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var res struct {
		Name string `json:"name"`
	}
	if err := m.call(ctx, "space.rename", map[string]any{"workspace_id": wid, "name": name}, &res); err != nil {
		callErr(w, r, err)
		return
	}
	if res.Name != "" { // the name the space shows now (a named herdr session's has the session in front); older nodes say none
		name = res.Name
	}
	if old != "" && old != name {
		// A todo linked to it by name follows (the manager's; not while it is not connected).
		h.asst().TodoSpaceRenamed(context.Background(), assistantwire.TodoSpaceRenamed{MachineID: m.cfg.ID, Old: old, New: name})
	}
	if old != "" && old != name && h.store != nil {
		from, to := m.cfg.ID+"/"+old, m.cfg.ID+"/"+name
		for _, typ := range []proto.AgentPreferenceEventType{proto.PinsEventType, proto.MutesEventType} {
			key := string(typ)
			p := Pins{}
			if found, err := h.store.Setting(ctx, key, &p); err != nil || !found {
				continue
			}
			changed := false
			for i, s := range p.Spaces {
				if s == from {
					p.Spaces[i], changed = to, true
				}
			}
			if changed {
				_ = h.store.PutSetting(ctx, key, p)
				if typ == proto.MutesEventType {
					h.mutesMu.Lock()
					h.mutes = &p
					h.mutesMu.Unlock()
					h.mutesChanged()
				} else if typ == proto.PinsEventType {
					h.pinsMu.Lock()
					h.pins = &p
					h.pinsMu.Unlock()
					h.pinsChanged()
				}
				h.broadcastAgentPreferenceEvent(typ)
			}
		}
	}
	writeJSON(w, map[string]any{"ok": true, "name": name})
}
