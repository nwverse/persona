package permconfirm

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"

	"github.com/nwverse/persona/server/internal/assistant/capability/capabilityadapt"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
)

// HasPlanSupervisionRole evaluates whether a caller holds a supervision role eligible to orchestrate plans.
func HasPlanSupervisionRole(
	sessionID string,
	home string,
	isGuest func() bool,
	isLeader bool,
	isMain bool,
	mainPlansWait bool,
	isBackground bool,
	workingRole func() (ok bool, isMain bool),
) bool {
	if sessionID == "" {
		return false
	}
	if home != "" && isGuest() {
		return false
	}
	if isLeader {
		return true
	}
	if isMain {
		return !mainPlansWait
	}
	if isBackground {
		return true
	}
	if home != "" {
		if ok, roleMain := workingRole(); ok {
			if roleMain {
				return !mainPlansWait
			}
			return true
		}
	}
	return false
}

// CallerCapabilityCeiling computes the effective capability ceiling and its source label.
func CallerCapabilityCeiling(
	sessionID string,
	resolvedOK bool,
	resolvedCap, resolvedMode string,
	readonlyErr bool,
	readonlyTask bool,
	sourceProofValid bool,
	sourceProofClass string,
	trusted bool,
	sessPermMode string,
) (string, string) {
	if sessionID == "" {
		return "full", "assistant_default"
	}
	if resolvedOK {
		if level := capabilityadapt.ResolvedLevel(resolvedCap, resolvedMode).Level; level != "" {
			return level, "custody"
		}
	}
	if readonlyErr {
		return "readonly", "unverified"
	}
	if readonlyTask {
		return "readonly", "task_plan"
	}
	if sourceProofValid {
		switch sourceProofClass {
		case "bypass":
			return "full", "source_permission"
		case "prompting":
			return "workspace", "source_permission"
		}
	}
	return dispatchcap.TrustedSessionCeiling(trusted, sessPermMode)
}

// PlanCapabilityCovers reports whether ceiling covers every non-skipped task in [0, count).
func PlanCapabilityCovers(ceiling, count int, taskInfo func(i int) (skipped, readonly bool, perm, cap string, callerBypass bool)) bool {
	for i := range count {
		skipped, readonly, perm, capName, callerBypass := taskInfo(i)
		if skipped {
			continue
		}
		if dispatchcap.PlanCeilingRank(dispatchcap.RequiredTaskCeiling(readonly, perm, capName, callerBypass)) > ceiling {
			return false
		}
	}
	return true
}

// PlanFleetAutonomyAllowed reports whether a fleet plan may run autonomously.
func PlanFleetAutonomyAllowed(
	count int,
	space string,
	trustedCaller bool,
	capabilityCovers bool,
	taskCheck func(i int) (skipped bool, confirmedMachine bool, cwd, runDir, home, real string),
) bool {
	if count == 0 || strings.TrimSpace(space) != "" || !trustedCaller || !capabilityCovers {
		return false
	}
	for i := range count {
		skipped, confirmed, cwd, runDir, home, realPath := taskCheck(i)
		if skipped {
			continue
		}
		if !confirmed || !cardpolicy.ValidFleetTaskDir(cwd, home, realPath) || !cardpolicy.ValidFleetTaskDir(runDir, home, realPath) {
			return false
		}
	}
	return true
}

// SpawnCeiling intersects the bound call with any tighter live or launch limit.
// The node has already retried a missing mode on the original connection.
func SpawnCeiling(parent proto.Session, launch assistantwire.ResolvedLaunchWire, readonly bool, proof proto.SourcePermission) (level, mode string, err error) {
	if parent.SessionID == "" || proof.Valid() && proof.Session != parent.SessionID {
		return "", "", errors.New("the permission observation does not belong to the calling session")
	}
	if readonly || launch.Capability == "readonly" {
		return "readonly", proto.ModePlan, nil
	}
	if parent.PermissionMode == proto.ModePlan {
		if launch.LegacyMode == proto.ModePlan && dispatchcap.Covers(launch.Capability, "workspace") {
			return "workspace", proto.ModePlan, nil
		}
		return "readonly", proto.ModePlan, nil
	}
	if !proof.Valid() {
		return "", "", errors.New("could not verify the caller's current permissions on the originating connection after recheck")
	}
	// A prompting observation covers all three interactive modes. Only a
	// bypass observation can establish full access.
	level, mode = "workspace", proto.ModeDefault
	switch parent.PermissionMode {
	case proto.ModeDefault, "acceptEdits", "auto":
		mode = parent.PermissionMode
	case "", proto.ModeBypass:
		if proof.Class == "bypass" {
			level, mode = "full", proto.ModeBypass
		}
	default:
		if proof.Class != "prompting" {
			return "", "", errors.New("unknown parent permission mode")
		}
	}
	if launch.Runtime != "" {
		upper := capabilityadapt.ResolvedLevel(launch.Capability, launch.LegacyMode).Level
		if !dispatchcap.Covers(upper, "workspace") {
			return "", "", errors.New("could not verify launch ceiling")
		}
		if !dispatchcap.Covers(upper, level) {
			level, mode = "workspace", proto.ModeDefault
			if _, known := dispatchcap.PermissionModeRank(launch.LegacyMode); known && launch.LegacyMode != proto.ModeBypass {
				mode = launch.LegacyMode
			}
		}
	}
	return level, mode, nil
}

// ChildDraft fills the permission fields without changing the request used for deduplication.
func ChildDraft(machine string, parent proto.Session, launch assistantwire.ResolvedLaunchWire, readonly bool, proof proto.SourcePermission, roleReadonly bool, dispatchTier string, d *assistantwire.LaunchDraftInput) (caller assistantwire.LaunchCallerInput, err error) {
	level, current, err := SpawnCeiling(parent, launch, readonly, proof)
	if err != nil {
		return caller, err
	}
	caller = assistantwire.LaunchCallerInput{Ceiling: level, CeilingSource: "source_permission", ParentMachine: machine, ParentSession: parent.SessionID, Outbound: "allowed"}
	if current == proto.ModePlan {
		caller.CeilingSource = "session_mode"
	}
	// Dispatch treats a bare workspace as writable. Apply the saved tier only
	// to the original input, before we fill the verified mode.
	if dispatchTier != "" {
		d.Capability = dispatchcap.InheritFullAccessOverBareWorkspace(d.Capability, d.LegacyPermissionMode, readonly || roleReadonly, dispatchTier, level, false, false)
	}
	d.Capability, d.LegacyPermissionMode, err = dispatchcap.SpawnMode(level, current, d.Capability, d.LegacyPermissionMode)
	if err != nil {
		return caller, err
	}
	if roleReadonly {
		d.Capability, d.LegacyPermissionMode = "readonly", proto.ModePlan
	}
	d.ReadonlyWork = d.Capability == "readonly"
	if d.LegacyPermissionMode == proto.ModePlan && !d.ReadonlyWork {
		d.PlanThen = dispatchcap.WorkspacePlanThen(launch.PlanThen)
	}
	return caller, nil
}

// CheckChildParams checks the final node request against current restrictions.
// A cached session may veto the request but cannot supply a missing observation.
// namesMode is false for a launcher that cannot be given the admitted mode: its
// request names none, and the admitted mode still decides what may start.
func CheckChildParams(parent proto.Session, limit assistantwire.ResolvedLaunchWire, ro bool, roErr error, namesMode bool, r assistantwire.ResolvedLaunchWire, params map[string]any) error {
	if roErr != nil {
		return fmt.Errorf("cannot check whether the caller is read-only. Nothing was started: %w", roErr)
	}
	mode, named := params["permission_mode"].(string)
	if !named && !namesMode {
		mode = r.LegacyMode
	}
	readonly, held := r.Capability == "readonly", ro || limit.Capability == "readonly"
	rank, known := dispatchcap.PermissionModeRank(mode)
	maxRank, listed := dispatchcap.PermissionModeRank(parent.PermissionMode)
	if !known || mode != r.LegacyMode || !readonly && !dispatchcap.Covers(r.Capability, "workspace") {
		return errors.New("the node request does not match the admitted permissions")
	}
	if held && !readonly {
		return errors.New("the caller is now read-only. Nothing was started")
	}
	if listed && rank > maxRank || limit.Capability == "workspace" && r.Capability == "full" {
		return errors.New("the caller's permissions were reduced before launch. Nothing was started")
	}
	// Instructions alone do not hold the child of a restricted caller.
	if (held || parent.PermissionMode == proto.ModePlan) && (!named || mode != proto.ModePlan) {
		return errors.New("the caller is read-only, and this child would not start in plan mode. Nothing was started")
	}
	return nil
}
