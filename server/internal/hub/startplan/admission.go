package startplan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type Request = request

type request struct {
	Via json.RawMessage `json:"via,omitempty"` // HTTP provenance, consumed before forwarding or persisting the start.
	// Runtime and Channel are the requested execution dimensions; the manager resolves their legacy launcher.
	Runtime          string             `json:"runtime,omitempty"`
	Channel          string             `json:"channel,omitempty"`
	Tier             string             `json:"tier,omitempty"`
	Capability       string             `json:"capability,omitempty"`
	ModelAliases     proto.ModelAliases `json:"model_aliases,omitempty"`
	MachineID        string             `json:"machine_id"`
	Cwd              string             `json:"cwd"`
	Launcher         string             `json:"launcher"`
	AgentType        string             `json:"agent_type,omitempty"`
	WorkSession      bool               `json:"work_session,omitempty"`
	Model            string             `json:"model,omitempty"` // picked in "New agent" for this start; empty: applyModel's
	Prompt           string             `json:"prompt"`
	ClientMsgID      string             `json:"client_msg_id,omitempty"`
	Images           []proto.Image      `json:"images,omitempty"`
	ResumeSessionID  string             `json:"resume_session_id"`
	WorkspaceID      string             `json:"workspace_id"`
	DesktopProjectID string             `json:"desktop_project_id"`
	// Host selects the machine's enabled engine, defaulting to its configured host.
	Host           string                    `json:"host,omitempty"`
	PermissionMode string                    `json:"permission_mode,omitempty"`
	Effort         string                    `json:"effort,omitempty"`
	Orchestrator   *proto.OrchestratorConfig `json:"orchestrator,omitempty"`
	// LauncherDefaultEffort keeps an explicit launcher's effort at its native default.
	LauncherDefaultEffort bool   `json:"launcher_default_effort,omitempty"`
	Speed                 string `json:"speed,omitempty"`
	ServiceTier           string `json:"service_tier,omitempty"`
	Ultracode             *bool  `json:"ultracode,omitempty"`
	// Goal is applied after the first input. An unsupported goal must refuse the start.
	Goal    string `json:"goal,omitempty"`
	TabName string `json:"tab_name,omitempty"`
	// Async permits input before readiness. NameHint names sessions whose first input the app sends separately.
	Async    bool   `json:"async,omitempty"`
	NameHint string `json:"name_hint,omitempty"`
	TodoID   string `json:"todo_id,omitempty"`
	// Pool resolves the execution target and per-machine directory.
	Pool            string            `json:"pool,omitempty"`
	AllowedMachines []string          `json:"allowed_machines,omitempty"`
	MachineDirs     map[string]string `json:"machine_dirs,omitempty"`
	StickyMachine   string            `json:"sticky_machine,omitempty"`
	// Parent becomes an incoming parent link after the new session exists.
	Parent proto.EntityRef `json:"parent,omitempty"`
	// Links optionally attaches additional Core peer EntityLinks once the session starts.
	Links           []proto.EntityLinkInput `json:"links,omitempty"`
	IsSubagent      bool                    `json:"is_subagent,omitempty"`
	ParentSessionID string                  `json:"parent_session_id,omitempty"`
	ParentMachineID string                  `json:"parent_machine_id,omitempty"`
	SubagentOrigin  string                  `json:"subagent_origin,omitempty"`
	Origin          string                  `json:"origin,omitempty"`
	Purpose         string                  `json:"purpose,omitempty"`
}

var agentTypeRe = lazyre.New(`^[a-z][a-z0-9_-]{0,31}$`)

// Refused is the manager's refusal of a start (the request itself is wrong: 400).
type Refused = refused

type refused struct{ Message string }

func (e *Refused) Error() string { return e.Message }

// Admission is per request. Prepare validates the original intent before any pool
// lookup. Select binds the selected target, then CheckResolved checks the actual
// manager reply. An early return at any stage releases an outstanding slot.
type Admission[M any] = admission[M]

type admission[M any] struct {
	checkedResume                                bool
	HTTP                                         *http.Request
	Original, Request                            Request
	Machine                                      *M
	Owner, Origin, OriginRef                     string
	Links, Subagent, FirstInput, RequireLauncher bool
	caller                                       httpauth.Principal
	Reservation                                  Reservation
}

type Reservation struct {
	owner string
	id    assistantwire.ExecutionPoolReservationID
}

type releaseFunc func(string, assistantwire.ExecutionPoolReservationID, string, string)

func (s *Reservation) Release(release releaseFunc) { s.finish("", "", release) }
func (s *Reservation) finish(machine, session string, release releaseFunc) {
	if s.id != "" {
		id := s.id
		s.id = ""
		release(s.owner, id, machine, session)
	}
}

func (s *Reservation) Started(machine string, session proto.Session, async, listed, starting bool, release releaseFunc, settled func(string, string, string, assistantwire.ExecutionPoolReservationID)) {
	if async && session.SessionID != "" && session.Starting && (!listed || starting) {
		s.finish(machine, session.SessionID, func(owner string, id assistantwire.ExecutionPoolReservationID, mid, sid string) {
			go settled(owner, mid, sid, id)
		})
		return
	}
	s.finish(machine, session.SessionID, release)
}

func (a *admission[M]) Prepare(w http.ResponseWriter, r *http.Request, p Request, pr httpauth.Principal, handoff bool, replay *string, capture func(*http.Request, string) *http.Request) bool {
	if err := p.ModelAliases.Validate(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return false
	}
	if len(p.ModelAliases) != 0 && p.ResumeSessionID != "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("model_aliases require a new Claude Code session"))
		return false
	}
	if err := p.Orchestrator.Validate(); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return false
	}
	p.Orchestrator = p.Orchestrator.Normalized()
	if p.Orchestrator != nil && p.ResumeSessionID != "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("orchestrator settings require a new Antigravity session"))
		return false
	}
	a.Original = p

	if strings.HasPrefix(p.ClientMsgID, proto.A2ADeliveryPrefix) || strings.HasPrefix(p.ClientMsgID, proto.SegmentOnceIDPrefix) {
		apierr.WriteCode(w, http.StatusBadRequest, "client_msg_id_reserved", i18n.Err("hub-send.reserved_id"))
		return false
	}
	if p.WorkSession && (p.Launcher == "" || p.AgentType == "" || strings.TrimSpace(p.Cwd) == "" ||
		p.ResumeSessionID != "" || p.TodoID != "" || p.WorkspaceID != "" || p.Host != "") {
		apierr.WriteCode(w, http.StatusBadRequest, "work_target_required", errors.New("Choose a computer, project folder, harness and launcher for the new session."))
		return false
	}

	startOrigin, startOriginRef, originStatus, err := assistantwire.ValidateSessionStartOrigin(pr.IsExtension(), pr.Extension, p.Origin, p.Purpose, p.ResumeSessionID != "")
	if err != nil {
		apierr.Write(w, originStatus, err)
		return false
	}
	hasSubagent, subStatus, err := assistantwire.NormalizeSubagentStart(pr.MayLink(), p.ResumeSessionID != "", &p.IsSubagent, &p.ParentSessionID, &p.ParentMachineID, &p.SubagentOrigin, string(p.Parent))
	if err != nil {
		apierr.Write(w, subStatus, err)
		return false
	}

	if apierr.ImagesOverLimit(w, proto.HubImageLimits.For(p.AgentType), len(p.Images)) {
		return false
	}
	if !handoff && !hasSubagent && replay == nil {
		r = capture(r, p.Prompt)
	}
	// Taken before the to-do handoff adds its own words and images: only the owner's own input counts.
	firstInput := p.ResumeSessionID == "" && (strings.TrimSpace(p.Prompt) != "" || len(p.Images) > 0)
	if p.TodoID != "" && !pr.Full() {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return false
	}
	// A start that attaches links changes the entity graph, which takes the role its own routes take (the manager's
	// todoWriter): a full device or an extension, never a scoped token that may only start agents.
	hasLinks := p.Parent != "" || len(p.Links) > 0
	if hasLinks {
		if !pr.MayLink() {
			apierr.Write(w, http.StatusForbidden, errors.New("this role cannot attach entity links"))
			return false
		}
	}

	a.Request, a.HTTP, a.caller = p, r, pr
	a.Origin, a.OriginRef = startOrigin, startOriginRef
	a.Links, a.Subagent, a.FirstInput = hasLinks, hasSubagent, firstInput
	return true
}

type Pool = pool

type pool struct {
	Owner     func(http.ResponseWriter, *http.Request) (string, bool)
	Wait      func(context.Context, string) bool
	Offers    func(string, string) bool
	Offline   func(http.ResponseWriter)
	Reserve   func(context.Context, string, proto.ExecutionPoolResolveRequest) (proto.ExecutionPoolResolveResult, assistantwire.ExecutionPoolReservationID, error)
	CallError func(http.ResponseWriter, *http.Request, error)
}

// requireStartCapability keeps the ordinary startup wait and distinguishes an offline manager from an older one.
func (h Pool) requireStartCapability(w http.ResponseWriter, ctx context.Context, owner, capability string) bool {
	if !h.Wait(ctx, owner) {
		h.Offline(w)
		return false
	}
	if !h.Offers(owner, capability) {
		apierr.WriteCode(w, http.StatusConflict, "manager_outdated", i18n.Err("assistant-execution.err_start_manager_outdated"))
		return false
	}
	return true
}

func (a *admission[M]) resolvePool(w http.ResponseWriter, h Pool) bool {
	p, r, slot := &a.Request, a.HTTP, &a.Reservation
	// Resolve an optional Execution Pool before machine lookup so callers can omit machine_id and let Core route.
	if poolName := strings.TrimSpace(p.Pool); poolName != "" && p.ResumeSessionID == "" {
		explicitMachine := strings.TrimSpace(p.MachineID)
		var allowed []string
		for _, m := range p.AllowedMachines {
			if m = strings.TrimSpace(m); m != "" {
				allowed = append(allowed, m)
			}
		}
		if explicitMachine != "" {
			if len(allowed) > 0 && !slices.Contains(allowed, explicitMachine) {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("machine_id %q is not in allowed_machines", explicitMachine))
				return false
			}
			allowed = []string{explicitMachine}
		}
		// The pool is the request's manager's, the one whose pools the caller listed: the same name on another manager
		// is another pool, on other computers.
		var ok bool
		slot.owner, ok = h.Owner(w, r)
		if !ok {
			return false
		}
		if !h.requireStartCapability(w, r.Context(), slot.owner, assistantwire.CapabilityExecutionPools) {
			return false
		}
		machineSelection := proto.ExecutionPoolMachineSelectionAuto
		if explicitMachine != "" {
			machineSelection = proto.ExecutionPoolMachineSelectionPinned
		}
		resolved, reservationID, rerr := h.Reserve(r.Context(), slot.owner, proto.ExecutionPoolResolveRequest{
			Pool:             poolName,
			StickyMachine:    cmp.Or(strings.TrimSpace(p.StickyMachine), explicitMachine),
			MachineSelection: machineSelection,
			AllowedMachines:  allowed,
			MachineDirs:      p.MachineDirs,
			SpecOverride: proto.ExecutionSpec{
				Runtime: strings.TrimSpace(p.Runtime),
				Channel: strings.TrimSpace(p.Channel),
				Model:   strings.TrimSpace(p.Model),
				Effort:  strings.TrimSpace(p.Effort),
			},
		})
		slot.id = reservationID
		if rerr != nil {
			var refused *Refused
			if errors.As(rerr, &refused) {
				apierr.Write(w, http.StatusBadRequest, rerr)
				return false
			}
			h.CallError(w, r, rerr)
			return false
		}
		if resolved.Saturated {
			apierr.WriteCode(w, http.StatusConflict, "pool_saturated", i18n.Err("assistant-execution.err_pool_saturated", i18n.Args{"pool": cmp.Or(resolved.PoolName, poolName)}))
			return false
		}
		if resolved.Kind == proto.ExecutionPoolAPI {
			apierr.Write(w, http.StatusBadRequest, errors.New("direct API pool cannot start a machine session"))
			return false
		}
		if resolved.Machine == "" || resolved.Verdict.Level == proto.CombinationBlocked {
			msg := "execution pool has no ready machine"
			if len(resolved.Verdict.Reasons) > 0 && resolved.Verdict.Reasons[0].Text != "" {
				msg = resolved.Verdict.Reasons[0].Text
			}
			apierr.Write(w, http.StatusBadRequest, errors.New(msg))
			return false
		}
		if len(allowed) > 0 && !slices.Contains(allowed, resolved.Machine) {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("execution pool resolved to %q outside the allowed machines", resolved.Machine))
			return false
		}
		p.MachineID = resolved.Machine
		p.Cwd = cmp.Or(strings.TrimSpace(p.Cwd), resolved.ResolvedCwd)
		explicitLauncher := strings.TrimSpace(p.Launcher)
		explicitRuntime := strings.TrimSpace(p.Runtime)
		explicitChannel := strings.TrimSpace(p.Channel)
		a.RequireLauncher = explicitLauncher == "" && resolved.Launcher != ""
		p.Launcher = cmp.Or(explicitLauncher, resolved.Launcher)
		if explicitLauncher == "" || explicitRuntime != "" || explicitChannel != "" {
			p.Runtime = cmp.Or(explicitRuntime, resolved.Spec.Runtime)
			p.Channel = cmp.Or(explicitChannel, resolved.Spec.Channel)
		}
		p.Model = cmp.Or(strings.TrimSpace(p.Model), resolved.Spec.Model)
		p.Effort = cmp.Or(strings.TrimSpace(p.Effort), resolved.Spec.Effort)
		p.Speed = cmp.Or(strings.TrimSpace(p.Speed), resolved.Speed)
		p.PermissionMode = cmp.Or(strings.TrimSpace(p.PermissionMode), resolved.PermissionMode)
	}

	return true
}

type Target[M any] = target[M]

type target[M any] struct {
	Owner              func(string, string) string
	Own                func(*http.Request, string) (string, error)
	Machine            func(string) *M
	ID                 func(*M) string
	Cwd                func(*M, string) string
	Revoked, Untrusted func(string) bool
	Announces          func(*M, string) bool
	Modes              httpauth.ModeAccess
	Sessions           sessioncache.PrivateSessions[M]
}

func (a *admission[M]) Select(w http.ResponseWriter, pool Pool, h Target[M]) bool {
	if !a.resolvePool(w, pool) {
		return false
	}
	p, r, pr := a.Request, a.HTTP, a.caller
	// An extension's token starts (or resumes) agents on its own manager's machines only (ownership.go).
	owner := h.Owner(p.MachineID, p.ResumeSessionID)
	if _, err := h.Own(r, owner); err != nil {
		apierr.WriteCode(w, http.StatusForbidden, httpauth.CodeOtherManager, err)
		return false
	}
	// Resuming with a permission mode changes that session's mode: an extension's token, only of a conversation its
	// extension opened (extension_modes.go).
	modeRestricted := pr.ModeRestricted()
	if modeRestricted && (p.PermissionMode != "" || p.ResumeSessionID != "") {
		httpauth.ScopedPermissionDenied(w, extwire.ScopeAgentsPermissionMode)
		return false
	}
	m := h.Machine(p.MachineID)
	if m == nil {
		apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
		return false
	}
	if pr.IsExtension() && p.ResumeSessionID != "" && p.PermissionMode != "" {
		if why := h.Modes.ExtensionModeRefused(pr, p.MachineID, p.ResumeSessionID, map[string]any{"permission_mode": p.PermissionMode}); why != "" {
			h.Modes.RefuseExtensionMode(w, r, pr, p.MachineID, p.ResumeSessionID, p.PermissionMode, why)
			return false
		}
	}
	if pr.Restricted() {
		// A scoped token resumes only a chat its computer lists, shown and outside any space. An extension's
		// resume is decided last (extensionResume): one its computer no longer lists goes to the computer's check (#10941).
		if pr.Scoped() && p.ResumeSessionID != "" && !h.Sessions.CanControl(m, p.ResumeSessionID) {
			apierr.Write(w, http.StatusNotFound, sessioncache.ErrDeleteUnknown)
			return false
		}
		if identity.InSpace(h.Cwd(m, p.Cwd)) {
			apierr.WriteCode(w, http.StatusForbidden, "permission_denied", i18n.Err("apierr-apierr.health_start_forbidden"))
			return false
		}
	}
	if h.Revoked(h.ID(m)) {
		apierr.WriteCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
		return false
	}
	if h.Untrusted(h.ID(m)) { // not confirmed yet (machine_trust.go)
		apierr.WriteCode(w, http.StatusConflict, "machine_pending", i18n.Err("hub-machine_trust.start_pending"))
		return false
	}
	if p.AgentType != "" && !agentTypeRe.MatchString(p.AgentType) {
		apierr.Write(w, http.StatusBadRequest, errors.New("unsupported agent type"))
		return false
	}
	if p.ServiceTier != "" && !h.Announces(m, nodeproto.SessionStartServiceTier) {
		apierr.WriteCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("hub-machine.node_no_session_start_speed"))
		return false
	}
	if len(p.ModelAliases) != 0 && !h.Announces(m, nodeproto.SessionStartModelAliases) {
		apierr.WriteCode(w, http.StatusConflict, proto.CodeNodeOutdated, i18n.Err("hub-machine.node_no_model_aliases"))
		return false
	}
	if a.Reservation.owner != "" && owner != a.Reservation.owner && !pool.requireStartCapability(w, r.Context(), owner, assistantwire.CapabilityExecutionPools) {
		return false
	}
	if a.Links && !pool.requireStartCapability(w, r.Context(), owner, assistantwire.CapabilityEntityLinks) {
		return false
	}

	a.Machine, a.Owner = m, owner
	return true
}

func (a *admission[M]) Hold(replay *string, handoff bool, personSent func(context.Context) bool, wants func(*http.Request, string) bool) (opID string, canHold bool) {
	p, r := a.Request, a.HTTP
	opID = strings.ToLower(strings.TrimSpace(r.Header.Get("X-Persona-Op-Id")))
	if replay != nil {
		opID = *replay
	}
	canHold = replay == nil && !handoff && p.ResumeSessionID == "" && opID != "" &&
		clientop.IsUUID(opID) && personSent(r.Context()) && wants(r, proto.FeatureAgentStartHold)

	return
}

func (a *admission[M]) CheckResolved(w http.ResponseWriter, params map[string]any, resolvedLauncher, resolvedAgent string, name func() string) bool {
	p := a.Request
	// Account for the launcher the manager actually chose.

	if a.RequireLauncher && resolvedLauncher != p.Launcher {
		apierr.WriteCode(w, http.StatusConflict, proto.CodeLauncherMissing, i18n.Err("apierr-apierr.launcher_missing", i18n.Args{"machine": name(), "launcher": p.Launcher}))
		return false
	}

	if resolvedAgent != "" && !agentTypeRe.MatchString(resolvedAgent) {
		apierr.Write(w, http.StatusBadRequest, errors.New("unsupported agent type"))
		return false
	}
	if mode, _ := params["permission_mode"].(string); a.caller.ModeRestricted() && mode != "" {
		httpauth.ScopedPermissionDenied(w, extwire.ScopeAgentsPermissionMode)
		return false
	}

	return true
}

func (a *admission[M]) CheckHandoff(w http.ResponseWriter, params map[string]any, resolvedLauncher string, handoff bool) bool {
	p := a.Request
	if handoff {
		if resolvedLauncher != p.Launcher {
			apierr.Write(w, http.StatusConflict, i18n.Err("hub-context_handoff.launcher_missing"))
			return false
		}
		params["require_launcher"] = true
	}

	return true
}

func (a *admission[M]) NodeRequest(w http.ResponseWriter, params map[string]any, sessions sessioncache.PrivateSessions[M], configure func(*M, string, map[string]any)) (string, bool) {
	m, p := a.Machine, a.Request
	method := "session.start"
	if p.WorkSession {
		method = devicewire.MethodStartWorkSession // An old node must refuse, never silently ignore strict start options.
		if params["launcher"] != p.Launcher || (strings.TrimSpace(p.Model) != "" && params["model"] != strings.TrimSpace(p.Model)) {
			apierr.WriteCode(w, http.StatusConflict, "work_target_changed", errors.New("The selected launcher or model changed."))
			return "", false
		}
		if strings.TrimSpace(p.Model) == "" {
			// Launcher default leaves model and process fingerprints unspecified.
			delete(params, "model")
			delete(params, "model_fingerprint")
			delete(params, "proc_fingerprint")
		}
		if p.Effort == "" {
			delete(params, "effort")
		}
		configure(m, p.Launcher, params)
	}
	// A delegated resume requires a public, known conversation on the target machine.
	checkedResume := false
	if a.caller.IsExtension() && p.ResumeSessionID != "" {
		var ok bool
		if checkedResume, ok = sessions.Resume(w, m, p.ResumeSessionID); !ok {
			return "", false
		}
	}
	a.checkedResume = checkedResume
	if checkedResume {
		params["resume_outside_health"] = true // nodeproto.ResumeOutsideHealth: set after the manager's fill, never the caller's
	}

	return method, true
}

func (a *admission[M]) ResumeHidden(err error) bool {
	var re *rpc.Error
	return a.checkedResume && errors.As(err, &re) && re.Code == proto.CodeResumeUnknown
}
