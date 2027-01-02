package node

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// transcriptPath finds <config dir>/projects/*/<id>.jsonl. One session can have a file in two config directories
// (resumed under another profile or copied to another project: the new writes go to the new copy, the old one stays):
// the newest is the one. A known path, reported by a hook or found here, is looked for again after half a minute, and
// stays a candidate: a hook may name a file outside the directories searched.
func (n *Node) TranscriptPath(id string) string {
	if t := n.runtimes.TranscriptOf(id); t != "" {
		id = t
	}
	p := n.paths().Find(id, nil)
	if !n.scopedTranscriptAllows(p) {
		return ""
	}
	return p
}

// transcriptPathIn is transcriptPath with filesystem lookups shared by the list pass (nil: look up here).
func (n *Node) transcriptPathIn(id string, pass *listRound) string {
	if t := n.runtimes.TranscriptOf(id); t != "" {
		id = t
	}
	p := n.paths().Find(id, pass)
	if !n.scopedTranscriptAllows(p) {
		return ""
	}
	return p
}

// ownTranscriptPath is transcriptPath of session id's own file: never the transcript a runtime names for a session it
// lists under that id (a fork's line names Claude sessions by their own ids, runtimeunlisted.go).
func (n *Node) ownTranscriptPath(id string) string {
	p := n.paths().Find(id, nil)
	if !n.scopedTranscriptAllows(p) {
		return ""
	}
	return p
}

func (n *Node) paths() stream.Paths[*listRound] {
	base := plainCLI{n}
	return stream.NewPaths[*listRound](&n.localTranscripts, &n.panes, codexCLI{base}, traexCLI{base}, claudeCLI{base})
}

func (p *listRound) PathEvidence() (*sessionlist.Files, *sessionlist.Round) {
	return p.files(), p.round()
}

func (c codexCLI) RegisteredPath(id string, pass *listRound) (string, bool) {
	n := c.n
	if n.codexBlockedIn(id, pass.codexFacts()) {
		return "", true
	}
	if src, ok := n.codexPool.Source(id); ok && !n.ownedAssistantSource(id) {
		if src.Path() != "" && !pass.codexFacts().rolloutReadReady(src.Home()) {
			return "", true
		}
		if p := n.codexAppHistoryPath(src, pass.rolloutFacts()); p != "" {
			return p, true
		}
		if src.Path() != "" {
			if resolved, err := resolveCodexRolloutPath(src.Path(), pass.files()); err == nil {
				if resolved != src.Path() {
					n.codexPool.CacheSourcePath(id, src.Path(), resolved)
				}
				return resolved, true
			}
		}
		if p := codexhistory.RolloutPathIn(src.Home(), src.Thread(), pass.rolloutFacts().reads()); p != "" {
			if p != src.Path() {
				n.codexPool.CacheSourcePath(id, src.Path(), p)
			}
			return p, true
		}
		return n.codexAppHistoryPath(src, pass.rolloutFacts()), true // the App's chat with no rollout: its history as written (codex_apphistory.go)
	}
	if strings.HasPrefix(id, "c0de-") {
		return n.oldCodexTranscriptIn(id, pass.rolloutFacts()), true
	}
	return "", false
}

func (c claudeCLI) Copies(id string, pass *listRound) []string {
	n := c.n
	var matches []string
	if pass != nil {
		// One pass-wide id index replaces a per-row fan-out that Lstat every
		// projects root for every row (#27051). Copy: stream.NewestFirst sorts in
		// place and the known-path append must not mutate the shared index.
		matches = append([]string(nil), n.claudeTranscriptIndexIn(pass.claudeFacts())[id]...)
	} else {
		matches = n.globProjects("*", id+".jsonl")
	}

	return matches
}
func (c traexCLI) HasHistory(id string, pass *listRound) bool {
	_, ok := c.n.traexThreadIn(id, pass.rolloutFacts())
	return ok
}

func validID(id string) bool { return nodeclient.ValidSessionID(id) }

// warmTranscripts parses the live sessions' transcripts once, one at a time, soon after the node starts. Right
// after a (re)deploy the phone pulls every busy session, and parsing a transcript of a few hundred MB on that first
// request took up to 30 s (the hub gave up with a 502).
func (n *Node) warmTranscripts(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(5 * time.Second): // the first herdr snapshot is in
	}
	v := n.panes.View()
	ids := make([]string, 0, v.AgentCount())
	for id := range v.Agents() {
		ids = append(ids, id)
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if f, err := n.files().Open(id); err == nil {
			n.output().Refresh(id, f)
		}
	}
}
