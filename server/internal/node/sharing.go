package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/identity"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) isAssistantShareSession(sessionID, runtimeTranscript, path string) bool {
	if n.isAssistantSession(sessionID) || n.ownedAssistantSource(sessionID) {
		return true
	}
	if runtimeTranscript != "" && (n.isAssistantSession(runtimeTranscript) || n.ownedAssistantSource(runtimeTranscript)) {
		return true
	}
	if s, _, ok := n.runtimes.RowOf(sessionID); ok && (s.Assistant || identity.IsAssistantDir(s.Cwd)) {
		return true
	}
	return path != "" && compat.IsAssistantTranscript(path)
}

func (n *Node) agyDesktopDataRoots() []string {
	if dir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); dir != "" {
		return []string{dir}
	}
	if n.home == "" {
		return nil
	}
	return []string{
		filepath.Join(n.home, ".gemini", "antigravity"),
		filepath.Join(n.home, ".gemini", "antigravity-ide"),
	}
}

func (n *Node) agyDesktopRootFor(conversation string) string {
	roots := n.agyDesktopDataRoots()
	if len(roots) == 0 {
		return ""
	}
	if !sessionassistant.UUIDPattern.MatchString(conversation) {
		return roots[0]
	}
	for _, root := range roots {
		if agyHasConversation(root, conversation) {
			return root
		}
	}
	return roots[0]
}

// agyShareSource maps an agy CLI (agy-<uuid> or live herdr pane) or Antigravity
// Desktop (desktop-agy-<uuid>) session ID to its data root and conversation UUID.
// Scoped nodes refuse unscoped agy data roots.
func (n *Node) agyShareSource(sessionID string) (dir, conversation string, supported bool) {
	if conv, ok := agyConversationID(sessionID); ok {
		if n.sessionScope != nil {
			return "", "", false
		}
		return n.agyRootFor(conv), conv, true
	}
	if conv, ok := agyDesktopConversation(sessionID); ok {
		if n.sessionScope != nil {
			return "", "", false
		}
		return n.agyDesktopRootFor(conv), conv, true
	}
	if a, ok := n.agent(sessionID); ok && a.Agent == agyAgent && a.PaneID != "" && sessionID == otherSession(a) {
		if n.sessionScope != nil {
			return "", "", false
		}
		conv := n.agyConversation(sessionID, a.PaneID)
		if conv == "" {
			return "", "", true
		}
		return n.agyRootFor(conv), conv, true
	}
	return "", "", false
}

func (n *Node) shareProjection(ctx context.Context, params json.RawMessage) (devicewire.ShareProjection, error) {
	var p devicewire.ShareProjectionRequest
	if err := json.Unmarshal(params, &p); err != nil {
		return devicewire.ShareProjection{}, err
	}
	deny := func(reason string) (devicewire.ShareProjection, error) {
		return devicewire.ShareProjection{Reason: reason, Messages: []devicewire.ShareProjectionMessage{}}, nil
	}
	sessionID := string(p.SessionID)
	runtimeTranscript := n.runtimes.TranscriptOf(sessionID)
	if n.isAssistantShareSession(sessionID, runtimeTranscript, "") {
		return deny("source_unsupported")
	}
	_, codex := n.codexPool.Source(sessionID)
	agyDir, agyConv, agySupported := n.agyShareSource(sessionID)
	if p.Incarnation == "" || (!validID(sessionID) && !codex && runtimeTranscript == "" && !agySupported) {
		return deny("source_unsupported")
	}
	if state, ok := n.state.Get(sessionID); ok && state.Incarnation() != "" {
		if p.Inspect {
			p.Incarnation = state.Incarnation()
		} else if state.Incarnation() != p.Incarnation {
			return deny("source_changed")
		}
	}
	if agySupported {
		if agyDir == "" || agyConv == "" {
			return deny("source_incomplete")
		}
		brain, err := agyBrain(agyDir, agyConv)
		if err != nil {
			return deny("source_incomplete")
		}
		defer brain.Close()
		fullPath := filepath.Join(agyDir, "brain", agyConv, filepath.FromSlash(agyFullTranscriptPath))
		if n.isAssistantShareSession(sessionID, runtimeTranscript, fullPath) {
			return deny("source_unsupported")
		}
		return transcript.CaptureAgyShareProjectionInRoot(ctx, brain, agyFullTranscriptPath, fullPath, p.Incarnation, p.Previous)
	}
	// Runtime-native Claude transcripts use the same complete schema-backed
	// source. Runtime Item streams alone have no complete checkpoint contract.
	path := n.TranscriptPath(sessionID)
	if path == "" {
		return deny("source_incomplete")
	}
	if n.isAssistantShareSession(sessionID, runtimeTranscript, path) {
		return deny("source_unsupported")
	}
	return transcript.CaptureShareProjection(ctx, path, p.Incarnation, p.Previous)
}
