package assistant

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexSpeedModelListTimeout bounds model/list reads when loading Codex speed
// and effort capabilities.
const CodexSpeedModelListTimeout = 20 * time.Second

// CodexSpeedModel selects the first non-empty model identifier from the live
// process model, the connection's speed model, and the session's reported model.
func CodexSpeedModel(procModel, speedModel, sessionModel string) string {
	for _, m := range []string{procModel, speedModel, sessionModel} {
		if m != "" {
			return m
		}
	}
	return ""
}

// CodexPermissionControlEligible reports whether a Codex assistant session row
// may expose live permission controls based on connection and session state.
func CodexPermissionControlEligible(
	control bool,
	sessionID string,
	procGuest, procInbox bool,
	dispatchReadonly, isSubagent, stateGuest, stateInbox bool,
	appMode string,
	isMain, writeBoundaryZero bool,
) bool {
	if !control || sessionID == "" || procGuest || procInbox {
		return false
	}
	return !dispatchReadonly && !isSubagent && !stateGuest && !stateInbox &&
		!codex.ModeIsReadOnly(appMode) && (!isMain || writeBoundaryZero)
}

// ProjectCodexSpeedRow projects Codex service-tier and effort metadata onto a
// session row.
func ProjectCodexSpeedRow(s *proto.Session, serviceTier string, tiers []proto.ServiceTier, levels []string, known bool) {
	s.ServiceTier = serviceTier
	s.ServiceTiers = codex.SpeedChoices(tiers)
	if known && levels != nil {
		s.Efforts = levels
		if len(levels) == 0 {
			s.Effort = ""
		}
	}
}

// ResolveCodexSpeedUpdate validates that threadID is open and the model
// advertises tier, returning the native wire serviceTier identifier.
func ResolveCodexSpeedUpdate(threadID string, tiers []proto.ServiceTier, tier string) (string, error) {
	native := codex.NativeSpeed(tiers, tier)
	if threadID == "" || native == "" {
		return "", fmt.Errorf("this model does not advertise the requested Codex speed")
	}
	return native, nil
}

// CodexSpeedUpdateParams builds the exact 2-key thread/settings/update payload
// so speed updates never alter unrelated thread settings.
func CodexSpeedUpdateParams(threadID, nativeTier string) map[string]any {
	return map[string]any{"threadId": threadID, "serviceTier": nativeTier}
}

// ShouldCommitCodexServiceTier reports whether a local speed update may commit
// its revision, or whether an out-of-band notification already advanced it.
func ShouldCommitCodexServiceTier(currentRev, startRev uint64) bool {
	return currentRev == startRev
}
