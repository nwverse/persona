package stream

import (
	"cmp"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// PathEvidence shares disk observations and pane identities during a list pass.
type PathEvidence interface {
	PathEvidence() (*sessionlist.Files, *sessionlist.Round)
}
type Rollout[P any] interface{ FindRollout(string, P) string }
type CodexPaths[P any] interface {
	Rollout[P]
	RegisteredPath(string, P) (string, bool)
}
type TraePaths[P any] interface {
	Rollout[P]
	HasHistory(string, P) bool
}
type Copies[P any] interface{ Copies(string, P) []string }
type Paths[P PathEvidence] struct {
	localTranscripts *transcriptindex.LocalCache
	panes            *panes.PaneBook
	codex            CodexPaths[P]
	trae             TraePaths[P]
	claude           Copies[P]
}

func NewPaths[P PathEvidence](cache *transcriptindex.LocalCache, live *panes.PaneBook, codex CodexPaths[P], trae TraePaths[P], claude Copies[P]) Paths[P] {
	return Paths[P]{cache, live, codex, trae, claude}
}
func (n Paths[P]) Find(id string, pass P) string {
	if p, ok := n.codex.RegisteredPath(id, pass); ok {
		return p
	}
	files, round := pass.PathEvidence()
	// A migrated compatible-CLI conversation may retain its old rollout. Its paginated history is authoritative,
	// even when a reader cached the rollout before migration.
	p, at, hasPath, fresh := n.localTranscripts.Paths().Get(id)
	known := hasPath && p != "" && runtimeextras.FileExists(p, files.PathPresence)
	freshHit := known && fresh && time.Since(at) < PathRecheck
	// Answer a fresh cache hit before the TRAE probe when the path is already known to be another agent's transcript:
	// a Claude <id>.jsonl, or a list-pass row sessionListIn knows is not TRAE (Antigravity and others cache differently
	// named files). Every Claude/Agy row otherwise asked TRAE's databases for its own id on every list pass. TRAE and
	// Codex rollout/app-history names are not <id>.jsonl and an untagged caller stays untrusted, so real TRAE
	// conversations still reach the probe below.
	if freshHit && (IsClaudeTranscript(p, id) || round.KnownNonTraexAgent(id)) {
		return p
	}
	if n.trae.HasHistory(id, pass) {
		if p := n.trae.FindRollout(id, pass); p != "" {
			n.localTranscripts.Paths().SetNow(id, p)
			return p
		}
	}
	if freshHit {
		return p
	}
	if !nodeclient.ValidSessionID(id) {
		if known {
			return p
		}
		return ""
	}
	// Looking again is for a Claude transcript's newer copy in another projects directory. A cached non-Claude path
	// with no live rollout agent is returned directly. A live rollout instead rechecks its continuation segments.
	// The source is selected once from the pane; Codex and TRAE answer in their own order and then the other's.
	var readers []Rollout[P]
	if a, ok := n.panes.View().AgentOK(id); ok {
		readers = n.rolloutReaders(a.Agent)
	}
	if known && !IsClaudeTranscript(p, id) && len(readers) == 0 {
		n.localTranscripts.Paths().SetNow(id, p)
		return p
	}
	// A live Codex or compatible-CLI agent's conversation is its rollout: the projects directories have nothing of it.
	if len(readers) > 0 {
		found := ""
		for _, reader := range readers {
			found = reader.FindRollout(id, pass)
			if found != "" {
				break
			}
		}
		if found != "" {
			n.localTranscripts.Paths().SetNow(id, found)
		}
		return found
	}
	matches := n.claude.Copies(id, pass)
	if known && !slices.Contains(matches, p) {
		matches = append(matches, p)
	}
	matches = NewestFirst(matches, files)
	if len(matches) == 0 {
		if p := n.codex.FindRollout(id, pass); p != "" {
			matches = []string{p}
		} else if p := n.trae.FindRollout(id, pass); p != "" {
			matches = []string{p}
		} else {
			return ""
		}
	}
	n.localTranscripts.Paths().SetNow(id, matches[0])
	return matches[0]
}

// PathRecheck is how long a found transcript path is trusted before transcriptPath looks for a newer copy.
const PathRecheck = 30 * time.Second

// IsClaudeTranscript says whether path is a Claude transcript of session id (<projects>/<project>/<id>.jsonl) rather
// than a Codex or compatible-CLI rollout (rollout-<time>-<id>.jsonl) or another agent's history.
func IsClaudeTranscript(path, id string) bool {
	return filepath.Base(path) == id+".jsonl"
}

func NewestFirst(paths []string, pass *sessionlist.Files) []string {
	return nodekit.NewestTranscriptFirst(paths, pass.Stat)
}

// rolloutReaders orders the rollout sources of the live agent: its own first and the other rollout family after it,
// so an empty home still lets the compatible CLI answer. The agent name is read in this one selection point.
func (n Paths[P]) rolloutReaders(agent string) []Rollout[P] {

	switch cmp.Or(agent, "claude") {
	case "codex":
		return []Rollout[P]{n.codex, n.trae}
	case string(proto.DriverFamilyTraex):
		return []Rollout[P]{n.trae, n.codex}
	}
	return nil
}
