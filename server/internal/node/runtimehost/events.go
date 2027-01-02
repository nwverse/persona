package runtimehost

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/proto"
)

// Event takes a runtime's push: its list is kept whether or not a hub is connected; the rest goes to the hub, or
// nowhere between connections.
func (rh *Host) Event(h *runtimeowner.Conn, event string, params json.RawMessage) {
	ready := h.Facts().Ready()
	if !ready {
		return // hello first
	}
	if event == "runtime.host_pids" {
		if !h.IsDaemon() {
			var p struct {
				PIDs []int `json:"pids"`
			}
			if json.Unmarshal(params, &p) == nil {
				rh.reg.SetHostPIDs(h, p.PIDs)
			}
		}
		return
	}
	if event == "runtime.data_dir" {
		if !h.IsDaemon() {
			var p struct {
				DataDir string `json:"data_dir"`
			}
			if json.Unmarshal(params, &p) == nil {
				if dir := strings.TrimSpace(p.DataDir); dir != "" && filepath.IsAbs(dir) {
					if rh.reg.InvalidateDataDir(h, filepath.Clean(dir)) {
						if binding := rh.hub.Snapshot(); binding.Current() {
							if n := binding.Value(); n != nil {
								n.flights.Invalidate(h)
								n.lists.NotifySessionsSoon()
							}
						}
					}
				}
			}
		}
		return
	}
	if event == "runtime.session_pids" {
		if !h.IsDaemon() {
			var p struct {
				PIDs map[string]int `json:"pids"`
			}
			if json.Unmarshal(params, &p) == nil {
				rh.reg.SetSessionPIDs(h, p.PIDs)
			}
		}
		return
	}
	if event == "runtime.assistant_pids" {
		var p struct {
			PIDs           map[string]int    `json:"pids"`
			WriteSandboxed map[string]bool   `json:"write_sandboxed"`
			WriteProfiles  map[string]string `json:"write_profiles"`
		}
		if json.Unmarshal(params, &p) == nil {
			rh.mu.Lock()
			defer rh.mu.Unlock()
			n := rh.hub.Load()
			if n == nil {
				p.PIDs = nil
			}
			rh.reg.SetAssistantPIDs(h, p.PIDs, func(id string) bool {
				return n != nil && n.proofs.WorkerBound(h, id)
			})
			if p.WriteSandboxed != nil || p.WriteProfiles != nil {
				var snapshot execpolicy.Snapshot
				if n != nil {
					snapshot = n.proofs.Policy()
				}
				rh.reg.SyncWriteProfile(h, snapshot, p.PIDs, p.WriteSandboxed, p.WriteProfiles)
			}
		}
		return
	}
	binding, book := rh.snapshot()
	n := binding.Value()
	if event == "runtime.launchers" { // its launchers changed (runtimecontrol.go)
		var p struct {
			Launchers []runtimewire.Launcher `json:"launchers"`
		}
		if json.Unmarshal(params, &p) == nil {
			if rh.reg.SetLaunchers(h, CleanLaunchers(p.Launchers)) && rh.autoCompanions && n != nil && n.peer != nil {
				_ = n.peer.Notify("launchers.changed", map[string]any{})
			}
		}
		return
	}
	if event == "session.compaction.settled" || event == "session.compaction.checkpoint" {
		var p struct {
			Generation string `json:"generation"`
			Checkpoint bool   `json:"checkpoint"`
			SessionID  string `json:"session_id"`
			Error      string `json:"error"`
		}
		if json.Unmarshal(params, &p) == nil && p.SessionID != "" {
			if event == "session.compaction.checkpoint" {
				rh.reg.CompactionCheckpoint(h, p.SessionID, p.Generation)
			} else {
				rh.reg.SettleGeneration(h, p.SessionID, p.Error, p.Generation, p.Checkpoint)
			}
		}
		return
	}
	if event == "runtime.pools" { // its worker pools' limit and occupancy (runtimeunlisted.go)
		var p struct {
			Pools []runtimereg.PoolReport `json:"pools"`
		}
		if !h.IsDaemon() && json.Unmarshal(params, &p) == nil {
			rh.reg.SetPools(h, runtimereg.CleanPoolReports(p.Pools))
		}
		return
	}
	if event == "runtime.workspaces" { // its own workspaces (runtimeworkspaces.go): only from one that keeps them
		var p struct {
			Workspaces []runtimeowner.Workspace `json:"workspaces"`
		}
		if h.MakesWorkspaces() && json.Unmarshal(params, &p) == nil {
			rh.reg.SetWorkspaces(h, CleanWorkspaces(p.Workspaces))
		}
		return
	}
	if event == "runtime.sessions" {
		var p struct {
			Sessions []proto.Session `json:"sessions"`
		}
		// Decoded into one slice the size of the last list (a few rows to spare), which normalizeRuntimeSessions keeps
		// in place: not grown row by row from nil and then copied once more.
		p.Sessions = make([]proto.Session, 0, h.ListLen()+4)
		if json.Unmarshal(params, &p) != nil {
			return
		}
		rh.remoteBridge.ObserveSessions(h.Peer(), p.Sessions)
		var forkDenied map[string]bool
		if bytes.Contains(params, []byte(`"fork"`)) {
			forkDenied = runtimereg.ForkDenied(params)
		}
		var rows Normalizer = rh.reports
		if n != nil {
			rows = n.lists
		}
		list, notes := rows.Normalize(h, p.Sessions, forkDenied)
		if cap(list) > 2*len(list)+8 { // the list shrank: keep no array of the old size
			list = append(make([]proto.Session, 0, len(list)), list...)
		}
		// Only a connected manager also consumes the snapshot after registration.
		pushRows := list
		if n != nil {
			pushRows = slices.Clone(list)
		}
		push := runtimeowner.NewListPush(pushRows).WithNotes(notes)
		if !h.IsDaemon() { // a daemon's offline sessions are not resumed in this machine's terminal engine
			var x runtimewire.RowExtras
			push, x = rh.reports.Extras(h, push, params, len(p.Sessions))
			if n != nil {
				x.Transcripts = n.lists.FoundTranscripts(x.Transcripts)
			}
			push = push.WithExtras(&x)
		}
		if !binding.Current() {
			book = nil
		}
		taken, ok := rh.reg.TakeSessionList(h, push, book)
		if !ok {
			return // another connection answers for the runtime now
		}
		if taken.UnlistedChanged() {
			sessionlist.ForgetOfflineScan() // its past sessions' transcripts (runtimeunlisted.go): the next list reads them again
		}
		rh.companions.WakePackageDrain(h)
		for _, id := range taken.Driven() { // started for the hub by another runtime: its cards go to the phone first here too
			if h.Peer() != nil {
				_ = h.Peer().Notify("runtime.driven", map[string]any{"session_id": id})
			}
		}
		if n == nil || !binding.Current() {
			return // book has ended with its hub connection
		}
		n.lists.Publish(h, params, list, taken.Moved(), taken.Rewatch(), rh.reg.ReconcileLive(book))
		return
	}
	if event == "driver.descriptor.changed" { // W7-3b-2: hot descriptor refresh for relay drivers
		if _, ok := rh.reg.DriverOf(h); ok && rh.remoteBridge != nil && h.Peer() != nil {
			if err := rh.remoteBridge.UpdateDescriptor(h.Peer(), params); err != nil {
				rh.logger.Printf("runtime %s #%d driver descriptor update rejected: %v", h.ID(), h.Serial(), err)
			} else if n := rh.current(); n != nil && n.peer != nil {
				_ = n.peer.Notify("launchers.changed", map[string]any{})
			}
		}
		return
	}
	if n != nil {
		n.lists.Event(h, event, params)
	}
}
