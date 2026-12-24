package node

import (
	"github.com/nwverse/persona/server/internal/nodeproto"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// Wave 12-1 thin adapters for the assistant modules moved into
// internal/node/assistant. The implementations live behind strongly typed
// ports there; these aliases and one-line forwards keep the node root's
// existing call sites and white-box tests unchanged.

const (
	extGuidesSkillDir   = nodeassistant.ExtGuidesSkillDir
	extGuidesRefSubdir  = nodeassistant.ExtGuidesRefSubdir
	extGuidesMarkerFile = nodeassistant.ExtGuidesMarkerFile
)

func syncExtensionGuideFiles(cwd string, guides []nodeproto.ExtensionGuideFile) error {
	return nodeassistant.SyncExtensionGuideFiles(cwd, guides)
}

// Space domain aliases and forwards.
type spacePrepare = nodeassistant.SpacePrepare

const spaceMDLimit = nodeassistant.SpaceMDLimit

var spaceFolders = nodeassistant.SpaceFolders

func prepareSpaceDir(dir string, sp spacePrepare) (string, error) {
	return nodeassistant.PrepareSpaceDir(dir, sp)
}

func checkSpaceDir(dir, slug string) error {
	return nodeassistant.CheckSpaceDir(dir, slug)
}

func readSpaceMD(path string) (string, error) {
	return nodeassistant.ReadSpaceMD(path)
}

func spaceInstructions(claudeMD, spaceMD string) string {
	return nodeassistant.SpaceInstructions(claudeMD, spaceMD)
}

func spaceSystemDenyRules(cwd string) []string {
	return nodeassistant.SpaceSystemDenyRules(cwd)
}

// writeIfChanged keeps the node root's file-write helper on the shared
// implementation now owned by the assistant subpackage.
func writeIfChanged(path string, b []byte) error {
	return nodeassistant.WriteIfChanged(path, b)
}

// Instruction-file constants and functions.
const (
	assistantInstructionChunkBytes = nodeassistant.AssistantInstructionChunkBytes
	antigravityInstructionHeader   = nodeassistant.AntigravityInstructionHeader
	assistantInstructionFallback   = nodeassistant.AssistantInstructionFallback
	assistantNonClaudeFallback      = nodeassistant.AssistantNonClaudeFallback
	assistantInstructionMode       = nodeassistant.AssistantInstructionMode
	assistantInstructionModeViews   = nodeassistant.AssistantInstructionModeViews
	assistantInstructionModeFull   = nodeassistant.AssistantInstructionModeFull
)

func writeAssistantInstructionFiles(cwd, claude, nonClaude string) error {
	return nodeassistant.WriteAssistantInstructionFiles(cwd, claude, nonClaude)
}

func assistantInstructionRemainder(cwd string, nonClaude bool) (string, error) {
	return nodeassistant.AssistantInstructionRemainder(cwd, nonClaude)
}

func joinInstructionRemainderAndPolicy(remainder, policy string) string {
	return nodeassistant.JoinInstructionRemainderAndPolicy(remainder, policy)
}

// MCP argv flag helpers. The flags variable stays a root var so launch-boundary
// tests can replace it exactly as before.
var assistantCLIMCPFlags = nodeassistant.CLIMCPFlags

func assistantCLIMCPFlagsForOS(goos string, flags []string) ([]string, func(), error) {
	return nodeassistant.CLIMCPFlagsForOS(goos, flags)
}

func privateAssistantMCPFlags(flags []string) ([]string, func(), error) {
	return nodeassistant.PrivateAssistantMCPFlags(flags)
}

// Segment pure helpers moved to the subpackage.
func isSyntheticSegmentMsgID(id string) bool {
	return nodeassistant.IsSyntheticSegmentMsgID(id)
}

func segmentEpochParam(v any) int64 {
	return nodeassistant.SegmentEpochParam(v)
}
