package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (port runtimeProofs) GateReleaser() func([]string) {
	n := port.n

	if gp := n.commands.Proxies().Existing(); gp != nil {
		return gp.ReleaseSessions
	}
	return nil
}

func (port runtimeCalls) Tools(ctx context.Context, reg *runtimeowner.Directory, h *runtimeowner.Conn, params json.RawMessage) ([]proto.Tool, error) {
	n := port.n

	// The assistant's tools (ask_user, schedule_followup…) only for a runtime that runs the assistant, with the
	// command gates' tools among them (assistant_runtime.go).
	var p struct {
		Assistant  bool   `json:"assistant"`
		LeaderOnly bool   `json:"leader_only"`
		SessionID  string `json:"session_id"`
	}
	_ = json.Unmarshal(params, &p)
	if p.SessionID != "" && !reg.Owns(h, p.SessionID) || h.IsDaemon() && p.SessionID == "" || !n.runtimeMayAsk(ctx, h, p.SessionID, true) {
		return []proto.Tool{}, nil
	}
	isDesktop := h.IsAgyDesktopRuntime()
	if isDesktop && p.SessionID != "" && !reg.LiveOwner(h, p.SessionID) {
		return []proto.Tool{}, nil
	}
	assistant := p.Assistant && h.Assistant() && !isDesktop
	var isGuest bool
	var guestKind string
	var guestTools []string
	if p.SessionID != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return []proto.Tool{}, nil
		}
		isGuest, _, guestKind, guestTools, _ = n.guests(nil).Resolve(p.SessionID, "")
	}
	if isGuest && (!runtimeowner.SessionID(p.SessionID) || !n.runtimeSupportsGuest(h) || sessionassistant.CheckGuestToolsForKind(guestKind, guestTools) != nil) {
		return []proto.Tool{}, nil
	}
	mcpSID := p.SessionID
	if isGuest {
		mcpSID = n.guests(nil).MCPSessionID(p.SessionID)
	}
	isVisitor := !isGuest && p.SessionID != "" && n.sessionFlags().Visitor(p.SessionID)
	if isVisitor {
		assistant = assistant && n.isAssistantSession(p.SessionID)
	}
	query := assistantwire.MCPToolsQuery{
		SessionID: wireids.SessionID(mcpSID), Assistant: assistant,
		Guest: isGuest, LeaderOnly: p.LeaderOnly, WithVisibility: true,
	}
	if isDesktop {
		query.ToolSet = assistantwire.ToolSetDesktop
		query.LeaderOnly = false
	}
	res, err := n.catalog().Discover(ctx, query)
	if err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, errors.New(string(res.Error))
	}
	if isDesktop {
		filterDesktopMCPTools(&res)
	}
	if assistant && !p.LeaderOnly && !isGuest && !isVisitor {
		visibility := localext.DiscoveryVisibility(res)
		res.Tools = append(res.Tools, visibility.Filter(nodeassistant.GateTools(gateCatalogDeps{n}), compat.MCPToolIdentity)...)
		if h.RemoteAgent() {
			if p.SessionID == "" {
				res.Tools = append(res.Tools, visibility.Filter(nodeassistant.MemoryTools(), compat.MCPToolIdentity)...)
			} else if _, ok := nodeassistant.SessionAllowsMemoryTools(memoryToolsDeps{n}, p.SessionID); ok {
				res.Tools = append(res.Tools, visibility.Filter(nodeassistant.MemoryTools(), compat.MCPToolIdentity)...)
			}
		}
	}
	if isVisitor {
		res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
			name := compat.MCPToolIdentity(tool.Name)
			return nodeassistant.IsMemoryTool(name) || nodeassistant.GateTool(gateCatalogDeps{n}, name) != nil
		})
	}
	if isGuest {
		res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
			return !slices.Contains(guestTools, compat.MCPToolIdentity(tool.Name))
		})
	}
	if h.IsDaemon() {
		res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
			return !assistantwire.IsA2ATool(tool.Name) && tool.Name != assistantwire.ExpandEventTool
		})
	}
	if res.Tools == nil {
		res.Tools = []proto.Tool{}
	}
	return res.Tools, nil
}

func (port runtimeCalls) Call(ctx context.Context, reg *runtimeowner.Directory, h *runtimeowner.Conn, p runtimewire.ToolCall) (json.RawMessage, error) {
	n := port.n

	args := json.RawMessage(p.Args)
	sessionID := string(p.SessionID)
	opID := runtimereg.MCPOpID(string(p.OpID))
	p.Name = compat.MCPToolIdentity(p.Name)
	if h.IsAgyDesktopRuntime() {
		if !isDesktopAllowedTool(p.Name) {
			n.logDesktopToolDecision(sessionID, p.Name, "runtime_rpc", "", "tool_not_allowed")
			return json.Marshal(proto.TextResult(desktopDisallowedToolMsg(p.Name), true))
		}
		if sessionID == "" || !reg.LiveOwner(h, sessionID) {
			n.logDesktopToolDecision(sessionID, p.Name, "runtime_rpc", "", "session_inactive_or_ambiguous")
			return json.Marshal(proto.TextResult(desktopSessionUnavailableMsg(p.Name), true))
		}
		p.Assistant = false
	}
	if h.IsDaemon() && !assistantwire.IsA2ATool(p.Name) && p.Name != assistantwire.ExpandEventTool {
		return nil, runtimehost.UnsupportedForDaemons("non-A2A tools")
	}
	if !n.runtimeMayAsk(ctx, h, sessionID, true) {
		return json.Marshal(toolgate.Denied())
	}
	// As the assistant only for one of the assistant's conversations that this runtime runs.
	mcpGen, owned := reg.OwnsGen(h, sessionID)
	if (p.Name == assistantwire.ExpandEventTool || assistantwire.IsResourceLaneTool(p.Name)) && (!owned || sessionID == "") {
		return json.Marshal(proto.TextResult(runtimeextras.VerifiedSessionRequiredMsg(p.Name), true))
	}
	var isGuest bool
	var guestKind string
	var guestTools []string
	if sessionID != "" {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return json.Marshal(toolgate.Denied())
		}
		isGuest, _, guestKind, guestTools, _ = n.guests(nil).Resolve(sessionID, "")
	}
	assistant := p.Assistant && h.Assistant() && owned && n.isAssistantSession(sessionID)
	if isGuest && (!runtimeowner.SessionID(sessionID) || !owned || !n.runtimeSupportsGuest(h) || !assistantguest.ToolAllowed(guestKind, guestTools, p.Name)) ||
		!isGuest && !owned && sessionID != "" && (n.sessionFlags().Router(sessionID) || h.Agent() == piAgent && n.sessionFlags().Visitor(sessionID)) {
		return json.Marshal(toolgate.Denied())
	}
	if !assistant && slices.Contains(callerTools, p.Name) && !owned {
		return json.Marshal(proto.TextResult("Persona Agent tool requires a session owned by this runtime", true))
	}
	if p.Name == toolMailSaveAttachment { // writes on this machine (mailattachment.go)
		if !owned && sessionID != "" && !n.catalog().Visible(ctx, "", p.Name) {
			return json.Marshal(toolgate.Denied())
		}
		saveSID := ""
		if owned {
			saveSID = sessionID
		}
		return json.Marshal(n.saveMailAttachment(ctx, args, saveSID, assistant, isGuest))
	}
	isVisitor := !isGuest && sessionID != "" && n.sessionFlags().Visitor(sessionID)
	if g := nodeassistant.GateTool(gateCatalogDeps{n}, p.Name); assistant && g != nil {
		if isGuest || isVisitor {
			return json.Marshal(toolgate.Denied())
		}
		if !n.catalog().Visible(ctx, sessionID, p.Name) {
			return json.Marshal(toolgate.Denied())
		}
		if h.RemoteAgent() {
			reg.MarkRemote(sessionID)
			n.commandLink().Proxy().MarkRemote(sessionID)
		}
		return json.Marshal(nodeassistant.AssistantGateTool(ctx, gateExecDeps{gateCatalogDeps{n}}, g, sessionID, args))
	}
	if nodeassistant.IsMemoryTool(p.Name) {
		if !h.RemoteAgent() || !assistant || isGuest {
			return json.Marshal(proto.TextResult("Memory tools require a remote assistant session", true))
		}
		if !n.catalog().Visible(ctx, sessionID, p.Name) {
			return json.Marshal(toolgate.Denied())
		}
		return json.Marshal(nodeassistant.AssistantMemoryTool(memoryToolsDeps{n}, p.Name, sessionID, args))
	}
	var res json.RawMessage
	mcpSID := ""
	if owned {
		mcpSID = sessionID
		if isGuest {
			mcpSID = n.guests(nil).MCPSessionID(sessionID)
		}
	}
	params := map[string]any{"name": p.Name, "args": args, "session_id": mcpSID, "assistant": assistant, "guest": isGuest,
		"op_id": opID}
	if assistantwire.IsResourceLaneTool(p.Name) {
		params["verified_lane_caller"] = true
	}
	if p.Name == assistantwire.ExpandEventTool {
		params["verified_event_caller"] = true
	}
	if sessionID != "" && !owned {
		params["visibility_unattributed"] = true
	}
	if owned {
		if origin := n.assistantOrigin(sessionID); origin != "" {
			params["origin"] = origin
		}
	}
	n.sessionFlags().RouterMCPAttestation(sessionID).ApplyCallParams(params, owned && !isGuest)
	err := n.resident.HandoverHold().CallAfterConnHold(ctx, &n.mgrEpoch, func() error { return n.peer.Call(ctx, "mcp.call", params, &res) })
	if err == nil {
		tvKey, serial, gen := "", 0, uint64(0)
		if owned && reg.OwnsAtGen(h, sessionID, mcpGen) {
			tvKey, serial, gen = n.runtimeTrackKey(h, mcpGen, sessionID), h.Serial(), mcpGen
		}
		res = n.toolViews.stripRawOwned(tvKey, serial, gen, p.Name, res)
	}
	return res, err
}

func (port runtimeLists) Publish(h *runtimeowner.Conn, params json.RawMessage, list []proto.Session, moved []string, rewatch map[string]runtimereg.Attempt, live []string) {
	n := port.runtimeReports.n

	if n.peer != nil {
		observedModes := runtimeextras.ObservedModes(params)
		for _, s := range list {
			id, to := s.SessionID, observedModes[s.SessionID]
			requested := n.assistantModeOf(id)
			if !slices.Contains(proto.PermissionModes, to) || !slices.Contains(proto.PermissionModes, requested) || !n.runtimes.Owns(h, id) {
				continue
			}
			from, report := h.ObserveMode(id, requested, to,
				requested == "auto" && to == proto.ModeBypass && n.autoDegradedOf(id))
			if !report {
				continue
			}
			if !slices.Contains(proto.PermissionModes, from) {
				from = requested
			}
			_ = n.peer.Notify(proto.EventModeObserved, proto.ModeObservedEvent{SessionID: wireids.SessionID(id),
				From: from, To: to, Requested: requested, Reason: proto.ModeObservedReasonDrift})
		}
	}
	for _, id := range live {
		n.pushLive(id, nil)
	}
	if !h.IsDaemon() {
		for _, s := range list {
			if (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked) && !s.Assistant && !n.runtimeAssistant(s.SessionID) {
				h.ClearStopCause(s.SessionID)
				n.observedRunning(s.SessionID)
			}
		}
	}
	n.state.NoteVisitorProcesses(n.runtimes.RunsIn)
	n.observeAgySessions(h, list)
	agentBehind(h).listed(n, h, list)
	n.quotaWindows().NoteProfileTurns(h, list)
	for _, id := range moved {
		n.transcriptMoved(h, id, rewatch[id])
		delete(rewatch, id)
	}
	for id, attempt := range rewatch {
		go n.runtimeWatch(h, id, attempt)
	}
	n.publishSessionsSoon()
}

// AttestOrigin handles session.attest_origin from the verified built-in Antigravity companion before it loads
// MCP servers into a new or restarted origin:inbox worker. It atomically consumes the single-use origin_token, verifies
// OS process-tree ancestry when peer PID is available, persists Origin=inbox in node state, and binds the worker PID
// before replying so the first MCP or permission callback sees the attested Inbox boundary with zero startup window.
func (port runtimeProofs) AttestOrigin(reg *runtimeowner.Directory, h *runtimeowner.Conn, params json.RawMessage) error {
	n := port.n

	if n.state != nil && !n.RecordsLoaded() {
		return &rpc.Error{Code: "state_loading", Message: "session state is temporarily unavailable"}
	}
	if !n.runtimeSupportsInbox(h) {
		return &rpc.Error{
			Code:    proto.CodeLauncherIncompatible,
			Message: "runtime does not support inbox origin attestation",
			Data:    json.RawMessage(`{"retryable":false}`),
		}
	}
	var p struct {
		SessionID   string `json:"session_id"`
		Origin      string `json:"origin"`
		OriginToken string `json:"origin_token"`
		WorkerPID   int    `json:"worker_pid"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return fmt.Errorf("bad session.attest_origin: %w", err)
	}
	p.SessionID = strings.TrimSpace(p.SessionID)
	p.Origin = strings.TrimSpace(p.Origin)
	p.OriginToken = strings.TrimSpace(p.OriginToken)
	if p.Origin != originInbox {
		return &rpc.Error{Code: "invalid_origin", Message: "session.attest_origin only supports origin inbox"}
	}
	if !runtimeowner.SessionID(p.SessionID) {
		return &rpc.Error{Code: "invalid_session_id", Message: "invalid runtime session_id"}
	}
	if p.WorkerPID <= 0 {
		return &rpc.Error{Code: "invalid_worker_pid", Message: "worker_pid must be a positive integer"}
	}
	runtimePID := h.Facts().PID()
	if runtimePID <= 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		return &rpc.Error{Code: "invalid_worker_pid", Message: "runtime peer PID is required for inbox origin attestation"}
	}
	if runtimePID > 0 && !toolgate.StrictDescendant(p.WorkerPID, runtimePID, parentPID) {
		return &rpc.Error{Code: "invalid_worker_pid", Message: "worker_pid is not a descendant of this runtime"}
	}
	rec, err := reg.ConsumeOriginStart(h, p.OriginToken, p.Origin, p.SessionID)
	if err != nil {
		return &rpc.Error{Code: "invalid_origin_token", Message: err.Error()}
	}
	requireFresh := rec.ExpectedSession() == ""
	if n.state != nil {
		if _, revoked := n.state.RevokedGuestKind(p.SessionID); revoked {
			if requireFresh {
				return &rpc.Error{Code: "session_conflict", Message: "session_id was revoked"}
			}
			return &rpc.Error{Code: "invalid_origin_token", Message: "guest session was revoked"}
		}
		if requireFresh {
			if _, exists := n.state.Get(p.SessionID); exists {
				return &rpc.Error{Code: "session_conflict", Message: "session_id already exists in session state"}
			}
		}
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(p.SessionID, rec.Cwd()); isGuest {
		return &rpc.Error{Code: "invalid_origin_token", Message: "guest session cannot attest inbox origin"}
	}
	if !requireFresh && !rec.AllowTransition() && n.assistantOrigin(p.SessionID) != originInbox {
		return &rpc.Error{Code: "invalid_origin_token", Message: "session is no longer origin inbox"}
	}
	if err := reg.BindAttestedAssistantWorkerChecked(h, p.SessionID, p.WorkerPID, requireFresh, true, rec.Epoch(), rec.AbortFlag()); err != nil {
		if errors.Is(err, runtimeowner.ErrAttestedSessionConflict) {
			return &rpc.Error{Code: "session_conflict", Message: err.Error()}
		}
		if errors.Is(err, runtimeowner.ErrOriginTokenRevoked) {
			return &rpc.Error{Code: "invalid_origin_token", Message: err.Error()}
		}
		return &rpc.Error{Code: "invalid_worker_pid", Message: err.Error()}
	}
	if n.state != nil {
		launcher, cwd := rec.Launcher(), rec.Cwd()
		room := func(kind, cwd string) bool { return n.guestPaths(nil).RoomFor(kind, cwd) }
		if !requireFresh && !rec.AllowTransition() {
			found, valid := n.state.AttestInbox(p.SessionID, launcher, cwd, false, room, n.guestPaths(nil).Extension)
			if !found || !valid || !reg.OriginEpochMatches(p.SessionID, rec.Epoch()) {
				reg.ClearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return &rpc.Error{Code: "invalid_origin_token", Message: "session is no longer origin inbox"}
			}
		} else if !requireFresh && rec.AllowTransition() {
			found, valid := n.state.AttestInbox(p.SessionID, launcher, cwd, true, room, n.guestPaths(nil).Extension)
			if (found && !valid) || !reg.OriginEpochMatches(p.SessionID, rec.Epoch()) {
				reg.ClearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return &rpc.Error{Code: "invalid_origin_token", Message: "session cannot attest inbox origin"}
			}
			if !found {
				n.state.StartInbox(p.SessionID, launcher, cwd)
				_, revoked := n.state.RevokedGuestKind(p.SessionID)
				_, stored := n.state.Get(p.SessionID)
				if revoked || !stored || !reg.OriginEpochMatches(p.SessionID, rec.Epoch()) {
					reg.ClearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
					return &rpc.Error{Code: "invalid_origin_token", Message: "session cannot attest inbox origin"}
				}
			}
		} else {
			n.state.StartInbox(p.SessionID, launcher, cwd)
			_, revoked := n.state.RevokedGuestKind(p.SessionID)
			_, stored := n.state.Get(p.SessionID)
			if revoked || !stored || !reg.OriginEpochMatches(p.SessionID, rec.Epoch()) {
				reg.ClearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
				return &rpc.Error{Code: "invalid_origin_token", Message: "origin attestation token was revoked"}
			}
		}
	}
	if !reg.RecordOriginAttested(rec, p.SessionID) {
		reg.ClearAttestedWorkerPID(h, p.SessionID, p.WorkerPID)
		return &rpc.Error{Code: "invalid_origin_token", Message: "origin attestation token was aborted"}
	}
	return nil
}

// AttestGuest handles session.attest_guest from a verified runtime advertising caps.guest_isolation before it
// loads MCP servers or runs turns for a guest/meeting.room conversation (#20011). It atomically consumes the
// single-use guest_token, verifies OS process-tree ancestry when peer PID is available, persists Guest/GuestKind/
// GuestRoomID in node state, and binds the worker PID before replying so the first MCP callback sees the attested
// guest boundary with zero startup window.
func (port runtimeProofs) AttestGuest(reg *runtimeowner.Directory, h *runtimeowner.Conn, params json.RawMessage) error {
	n := port.n

	if n.state != nil && !n.RecordsLoaded() {
		return &rpc.Error{Code: "state_loading", Message: "session state is temporarily unavailable"}
	}
	if !n.runtimeSupportsGuest(h) {
		return &rpc.Error{
			Code:    proto.CodeLauncherIncompatible,
			Message: "runtime does not support guest isolation attestation",
			Data:    json.RawMessage(`{"retryable":false}`),
		}
	}
	runtimePID := h.Facts().PID()
	sid, kind, token, tools, workerPID, err := nodekit.ParseGuestAttest(params, runtimeowner.SessionID, runtimePID, runtime.GOOS == "linux" || runtime.GOOS == "darwin", func(child, anc int) bool {
		return toolgate.StrictDescendant(child, anc, parentPID)
	})
	if err != nil {
		return err
	}
	rec, err := reg.ConsumeGuestStart(h, token, kind, tools, sid)
	if err != nil {
		return &rpc.Error{Code: "invalid_guest_token", Message: err.Error()}
	}
	requireFresh := rec.ExpectedSession() == ""
	if n.state != nil {
		if _, revoked := n.state.RevokedGuestKind(sid); revoked {
			if requireFresh {
				return &rpc.Error{Code: "session_conflict", Message: "session_id was revoked"}
			}
			return &rpc.Error{Code: "invalid_guest_token", Message: "guest session was revoked"}
		}
		if requireFresh {
			if _, exists := n.state.Get(sid); exists {
				return &rpc.Error{Code: "session_conflict", Message: "session_id already exists in session state"}
			}
			if rec.KnownBefore(sid) {
				return &rpc.Error{Code: "session_conflict", Message: "session_id already existed before start"}
			}
		}
	}
	if err := reg.BindAttestedAssistantWorkerChecked(h, sid, workerPID, requireFresh, true, rec.Epoch(), rec.AbortFlag()); err != nil {
		if errors.Is(err, runtimeowner.ErrOriginTokenRevoked) {
			return &rpc.Error{Code: "invalid_guest_token", Message: "guest attestation token was revoked"}
		}
		if errors.Is(err, runtimeowner.ErrAttestedSessionConflict) {
			return &rpc.Error{Code: "session_conflict", Message: err.Error()}
		}
		return &rpc.Error{Code: "invalid_worker_pid", Message: err.Error()}
	}
	// The companion waits for this answer before loading MCP. No registry
	// lock is held while the manager checks and records the new session.
	if err := rec.ConfirmVisitor(sid); err != nil {
		reg.ClearAttestedWorkerPID(h, sid, workerPID)
		return err
	}
	if n.state != nil {
		launcher, cwd := rec.Launcher(), rec.Cwd()
		proofKind, proofRoom, proofTools := rec.Kind(), rec.RoomSession(), rec.Tools()
		room := func(kind, cwd string) bool { return n.guestPaths(nil).RoomFor(kind, cwd) }
		if !requireFresh {
			var found, valid bool
			if proofKind == sessionassistant.GuestVisitor {
				found, valid = n.state.RenewVisitor(sid, launcher, cwd, proofRoom != assistantguest.VisitorAgentRoom)
			} else {
				found, valid = n.state.RenewGuest(sid, launcher, cwd, proofKind, proofTools, room)
			}
			if !found || !valid || !reg.OriginEpochMatches(sid, rec.Epoch()) {
				reg.ClearAttestedWorkerPID(h, sid, workerPID)
				return &rpc.Error{Code: "invalid_guest_token", Message: "guest session was revoked or removed"}
			}
		} else {
			if proofKind == sessionassistant.GuestVisitor {
				if n.state.AttestVisitor(sid, launcher, cwd, proofRoom != assistantguest.VisitorAgentRoom) {
					reg.ClearAttestedWorkerPID(h, sid, workerPID)
					return nodekit.ErrVisitorMismatch
				}
			} else {
				n.state.StartGuest(sid, launcher, cwd, proofKind, proofTools)
				if proofRoom != "" {
					// Keep the deterministic room mapping provisional in memory until sendRuntimeInput verifies
					// session.start succeeded, so an aborted start never leaves a resurrectable guest_room_id in Postgres
					// and any abort/revoke path below preserves the room tombstone.
					n.state.ReserveGuestRoom(sid, proofRoom)
				}
			}
			_, revoked := n.state.RevokedGuestKind(sid)
			_, stored := n.state.Get(sid)
			if revoked || !stored || !reg.OriginEpochMatches(sid, rec.Epoch()) {
				if stored && !revoked && proofKind != sessionassistant.GuestVisitor {
					n.state.RevokeGuest(sid, proofKind, "")
				}
				if proofKind != sessionassistant.GuestVisitor {
					n.state.DiscardGuestRoom(sid)
				}
				reg.ClearAttestedWorkerPID(h, sid, workerPID)
				return &rpc.Error{Code: "invalid_guest_token", Message: "guest session was revoked"}
			}
		}
	}
	if !reg.RecordGuestAttested(rec, sid) {
		if requireFresh && n.state != nil && rec.Kind() != sessionassistant.GuestVisitor {
			n.state.RevokeGuest(sid, rec.Kind(), "")
		}
		reg.ClearAttestedWorkerPID(h, sid, workerPID)
		return &rpc.Error{Code: "invalid_guest_token", Message: "guest attestation token was aborted"}
	}
	return nil
}
