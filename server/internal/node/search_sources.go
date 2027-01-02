package node

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// searchClaudeCandidates lists every Claude transcript this node would ever consider its own Agent work
// (agent_session_eligible.go's claudeCandidateAllowed and claudeAgentEligible, exactly as scanOffline applies
// them: assistant conversations, the health space, meeting rooms, other platforms' runs, one-shot `claude -p`
// runs, launcher health checks, out-of-scope and blocked directories are never candidates), without
// scanOffline's 7-day window or small-file grace: content search reaches further back than the list does.
func (n *Node) searchClaudeCandidates(ctx context.Context) []sessionexec.SearchCandidate {
	files := n.globProjects("*", "*.jsonl")
	keep := n.listPolicy.KeepSnapshot()
	n.mu.Lock()
	forked := maps.Clone(n.forked)
	n.mu.Unlock()
	unlisted := n.runtimes.UnlistedTranscripts()
	desktop := readClaudeDesktopIndex(n.home)
	elig := n.newEligCtx(keep, forked, unlisted, desktop)
	var out []sessionexec.SearchCandidate
	seen := map[string]bool{}
	for _, p := range files {
		if err := ctx.Err(); err != nil { // the budget/supersede deadline bounds discovery too, not just the hit search below
			break
		}
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) || n.processes.RoundParent(n.state, id) != "" || seen[id] {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		seen[id] = true
		inDesktop := desktop.Listed(id)
		assistant, ok := n.claudeCandidateAllowed(elig, id, filepath.Base(filepath.Dir(p)), p, st, inDesktop)
		if !ok || assistant { // assistant_search already covers the assistant's own conversations (the plan's "Which sessions")
			continue
		}
		// Decided anew by each search: what is read of a file is kept (metaQuick), while the rules, the filters and the kept sessions change.
		if title, cwd, eligible := n.claudeAgentEligible(elig, id, p, st, n.metadata().Quick(p, st), false, inDesktop); eligible {
			n.localTranscripts.Paths().SetNow(id, p)
			out = append(out, sessionexec.SearchCandidate{ID: id, Harness: "claude", Cwd: cwd, Title: title, Mtime: st.ModTime(), Path: p})
		}
	}
	return out
}

// searchCodexCandidates lists every Codex (and compatible CLI) rollout thread this node would consider its own
// Agent work (codexAgentEligible), one candidate per logical thread at its newest segment, with any older
// continuation segments of the same thread kept for a search of their own (SearchCandidate.OlderCodexSegments).
func (n *Node) searchCodexCandidates(ctx context.Context) []sessionexec.SearchCandidate {
	keep := n.listPolicy.KeepSnapshot()
	var out []sessionexec.SearchCandidate
	for _, home := range n.codexPool.Inventory().Homes {
		if err := ctx.Err(); err != nil {
			break
		}
		canonical, legacy := n.codexSearchHome(home)
		if canonical == "" {
			continue
		}
		segs := codexhistory.RolloutSegments(home)
		order := make([]string, 0, len(segs))
		byID := map[string][]codexhistory.Rollout{}
		for _, s := range segs {
			if _, ok := byID[s.ID]; !ok {
				order = append(order, s.ID)
			}
			byID[s.ID] = append(byID[s.ID], s)
		}
		for _, id := range order {
			if err := ctx.Err(); err != nil {
				break
			}
			list := byID[id]
			newest := list[0]
			if !validID(id) {
				continue
			}
			sid := codexhome.SourceID(canonical, id, legacy) // the session id the node lists the thread under
			if !n.codexAgentEligible(sid, newest.Path, newest.Cwd, keep) || n.restBlocked(sid, newest.Cwd, keep) {
				continue
			}
			var older []string
			for _, s := range list[1:] {
				older = append(older, s.Path)
			}
			out = append(out, sessionexec.SearchCandidate{ID: sid, Harness: "codex", Cwd: newest.Cwd, Mtime: newest.Mtime, Path: newest.Path, OlderCodexSegments: older})
		}
	}
	return out
}

// searchCodexAppCandidates lists every Codex App chat with no rollout this node would consider its own Agent
// work, across every Codex home it reads.
func (n *Node) searchCodexAppCandidates(ctx context.Context) []sessionexec.SearchCandidate {
	keep := n.listPolicy.KeepSnapshot()
	var out []sessionexec.SearchCandidate
	for _, home := range n.codexPool.Inventory().Homes {
		if err := ctx.Err(); err != nil {
			break
		}
		for _, c := range n.codexAppSearchCandidates(home, keep) {
			out = append(out, sessionexec.SearchCandidate{ID: c.id, Harness: "codex_app", Cwd: c.cwd, Title: c.title, Mtime: c.updated, Path: c.path})
		}
	}
	return out
}

// SearchCandidates is every candidate this node would search, from every source
// (searchClaudeCandidates, searchCodexCandidates, searchCodexAppCandidates); sessionexec.Scan sorts them newest first.
// ctx bounds discovery itself, not just the hit search that follows it — a node with a huge number of transcripts must
// not blow through the whole budget before ever searching one.
func (n *Node) SearchCandidates(ctx context.Context) []sessionexec.SearchCandidate {
	var out []sessionexec.SearchCandidate
	out = append(out, n.searchClaudeCandidates(ctx)...)
	out = append(out, n.searchCodexCandidates(ctx)...)
	out = append(out, n.searchCodexAppCandidates(ctx)...)
	return out
}
