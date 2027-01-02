package dispatchcap

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	PurposeMain            = "assistant.main"
	PurposeSupervise       = "assistant.supervise"
	PurposeAgent           = "inbox.agent"
	PurposeScheduleDefault = "schedule.default"
	PurposeWorkoutReport   = "health.workout"
)

// Start options and purpose eligibility are independent. For example, TRAE
// accepts chat permissions through its app server but rejects terminal modes.
type launcherProfile struct {
	modes                                []string
	fixedModes, refuseMode               bool
	effort, codexEffort, apiReasoning    bool
	planPhase                            bool
	chatModes                            bool
	inboxModes                           proto.PermissionModeSet
	nativeInbox, nativeReview, companion bool
	headless, needsAssistant             bool
	nativeLark, larkExcluded             bool
}

// Unknown launchers pass options through to the node. An explicit advertised
// list overrides discovery defaults except for Claude and untyped launchers.
var standard = launcherProfile{modes: proto.PermissionModes, effort: true}

var profiles = map[string]launcherProfile{
	"":       {modes: proto.PermissionModes, fixedModes: true, effort: true, nativeInbox: true, nativeReview: true, headless: true, larkExcluded: true},
	"claude": {modes: proto.PermissionModes, fixedModes: true, effort: true, planPhase: true, nativeInbox: true, nativeReview: true, headless: true, nativeLark: true},
	"codex":  {modes: proto.PermissionModes, effort: true, codexEffort: true, apiReasoning: true, planPhase: true, nativeInbox: true, nativeReview: true, headless: true, nativeLark: true},
	"agy":    {modes: proto.PermissionModes, effort: true, companion: true, headless: true, needsAssistant: true, inboxModes: proto.PermissionModeSetOf(proto.ModeDefault, "acceptEdits", proto.ModeBypass)},
	"cursor": {modes: []string{proto.ModeDefault, "acceptEdits", proto.ModePlan, proto.ModeBypass}, effort: true, larkExcluded: true},
	"pi":     {larkExcluded: true},
	"omp":    {refuseMode: true, headless: true, needsAssistant: true},
	"traex":  {refuseMode: true, effort: true, codexEffort: true, chatModes: true, nativeInbox: true, larkExcluded: true},
}

func profile(agent string) launcherProfile {
	if p, ok := profiles[agent]; ok {
		return p
	}
	return standard
}

// Discovery supplies machine-specific facts. These rules decide which facts
// a purpose requires, including legacy untyped terminal launchers.
func KnownAgent(agent string) bool {
	_, ok := profiles[agent]
	return agent != "" && ok
}

func NativeInbox(agent string) bool           { return profile(agent).nativeInbox }
func NativeReview(agent string) bool          { return profile(agent).nativeReview }
func CompanionAgent(agent string) bool        { return profile(agent).companion }
func NeedsAssistantBackend(agent string) bool { return profile(agent).needsAssistant }
func HeadlessAgent(agent string) bool         { return profile(agent).headless }

func LarkAgentAllowed(agent string, runtime, assistant bool) bool {
	p := profile(agent)
	if runtime {
		return assistant && !p.chatModes
	}
	return !p.larkExcluded && (p.nativeLark || assistant)
}

func UsesChatModes(agent string) bool { return profile(agent).chatModes }

func StartTakesModes(agent string) bool { return StartTakesModesFor(agent, 0) }

// StartTakesModesFor reports whether a start passes a permission mode for the launcher's advertised set.
// Built-in profiles keep their fixed defaults when listed is zero; an external runtime list can opt an
// otherwise mode-less agent (for example pi) into the modes it actually accepts.
func StartTakesModesFor(agent string, listed proto.PermissionModeSet) bool {
	p := profile(agent)
	return !p.refuseMode && len(p.supportedModes(listed)) > 0
}

func StartTakesEffort(agent string) bool { return profile(agent).effort }

// StartModesRefused reports the one option that must still stop a start: plan mode for a launcher whose agent takes
// no permission mode. Plan is the explicit read-only/planning boundary: a caller in plan or read-only posture must
// start the child in plan, and an executor that cannot name the mode cannot start it. Other unsupported options are
// dropped by DroppedStartOptions and do not refuse the start.
func StartModesRefused(launcher, agent, permission, effort string) error {
	if profile(agent).refuseMode && strings.EqualFold(strings.TrimSpace(permission), "plan") {
		return fmt.Errorf("launcher %s runs %s, which takes no permission mode and cannot start in plan mode; nothing was started", launcher, agent)
	}
	return nil
}

// DroppedStartOptions reports the permission mode and effort a caller named for an agent that does not take them.
// Callers invoke it only after StartTakesModes reports the mode option unsupported. The plan boundary is never
// dropped: StartModesRefused handles that error first.
func DroppedStartOptions(permission, effort string) (droppedPermission, droppedEffort string) {
	if permission != "" {
		droppedPermission = permission
	}
	if effort != "" {
		droppedEffort = effort
	}
	return droppedPermission, droppedEffort
}

// EffortLevels distinguishes native reasoning controls from managed Messages requests.
func EffortLevels(kind, agent string, launcher, messages bool) []string {
	p := profile(agent)
	levels := proto.EffortLevels
	if launcher && ((kind == "launcher" && p.codexEffort) || (kind == "api" && p.apiReasoning && !messages)) {
		levels = proto.CodexEffortLevels
	}
	if kind == "api" {
		return append(slices.Clone(levels), "off", "none")
	}
	return slices.Clone(levels)
}

func PermissionModes(agent string, listed proto.PermissionModeSet) []string {
	return slices.Clone(profile(agent).supportedModes(listed))
}

func (p launcherProfile) supportedModes(listed proto.PermissionModeSet) []string {
	if !p.fixedModes && listed != 0 {
		return listed.List()
	}
	return p.modes
}

func TraexChatPurpose(id string) bool {
	return id == "assistant" || id == PurposeMain || id == PurposeSupervise || id == "schedule" ||
		id == PurposeScheduleDefault || id == PurposeWorkoutReport ||
		strings.HasPrefix(id, "task.") || id == assistantwire.PurposeOwnerWordsProgress
}

// CursorAssistantPurpose reports the assistant purposes that a capability-advertising Cursor node may serve.
// Phase 1 scopes Cursor assistant strictly to Main Chat (assistant / assistant.main), excluding Inbox, Lark,
// Meeting Room, Supervisor, and scheduled/task execution.
func CursorAssistantPurpose(id string) bool {
	return id == "assistant" || id == PurposeMain
}

func PermissionModeSupported(agent string, listed proto.PermissionModeSet, mode string) bool {
	return mode == "" || slices.Contains(profile(agent).supportedModes(listed), mode)
}

// Inbox TRAE uses the app-server's permission modes. Its terminal launcher has no mode setting.
// Inbox Antigravity (agy) forbids plan (rejects Persona MCP calls) and auto (cannot guarantee command gating and must
// never degrade to bypassPermissions).
func PermissionModeSupportedForPurpose(purpose, agent string, listed proto.PermissionModeSet, mode string) bool {
	if mode == "" {
		return true
	}
	p := profile(agent)
	if purpose == PurposeAgent && (mode == proto.ModePlan || p.inboxModes != 0 && !p.inboxModes.Has(mode)) {
		return false
	}
	if p.chatModes && (purpose == PurposeAgent || TraexChatPurpose(purpose)) {
		return slices.Contains(proto.PermissionModes, mode)
	}
	return PermissionModeSupported(agent, listed, mode)
}

// SpawnMode applies an explicit narrowing to the caller's verified current mode.
// The initial plan phase and the authority after approval are independent.
func SpawnMode(ceiling, current, capability, requested string) (level, mode string, err error) {
	maxRank, known := PermissionModeRank(current)
	if !known || CeilingRank(ceiling) < 0 {
		return "", "", fmt.Errorf("cannot verify the caller's current permission mode")
	}
	level, mode = strings.ToLower(strings.TrimSpace(capability)), strings.TrimSpace(requested)
	if level == PlanCapability {
		if mode != "" && mode != proto.ModePlan {
			return "", "", fmt.Errorf("capability plan requires the initial plan phase")
		}
		level, mode = "workspace", proto.ModePlan
	}
	if level == "" {
		switch mode {
		case "":
			level = ceiling
		case proto.ModePlan:
			level = "readonly"
		default:
			level = ModeRequiredCeiling(mode)
		}
	}
	if !Covers(ceiling, level) {
		return "", "", fmt.Errorf("requested capability %q exceeds caller ceiling %q", level, ceiling)
	}
	if mode == "" {
		mode = current
		if level == "readonly" {
			mode = proto.ModePlan
		} else if level == "workspace" && current == proto.ModeBypass {
			mode = "acceptEdits"
		}
	}
	rank, ok := PermissionModeRank(mode)
	if !ok || rank > maxRank || mode != proto.ModePlan && !Covers(level, ModeRequiredCeiling(mode)) {
		return "", "", fmt.Errorf("permission_mode %q exceeds the verified %s/%s limit", mode, level, current)
	}
	return level, mode, nil
}
