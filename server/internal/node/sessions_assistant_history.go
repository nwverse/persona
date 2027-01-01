package node

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// assistantRuntimesTimeout bounds what the runtimes together add to one assistant page. It ends before the caller that
// waits least (20 s, durablehistory's quietScanTimeout): a stuck runtime costs its own rows, not the whole page.
const assistantRuntimesTimeout = 12 * time.Second

// assistantSessionsHistory answers sessions.history with assistant:true across Claude, Codex and history runtimes.
func (n *Node) assistantSessionsHistory(ctx context.Context, q historywire.Query, after *sessionhistory.Key, ownedOnly bool, exclude func(*proto.Session) bool) (historywire.Answer, error) {
	claudeItems, claudeState, err := n.claudeAssistantHistory(ctx, q, ownedOnly)
	if err != nil {
		return historywire.Answer{}, err
	}
	codexItems, codexState, err := n.codexAssistantHistory(ctx, q, ownedOnly)
	if err != nil {
		return historywire.Answer{}, err
	}
	parts := []sessionhistory.Part[historywire.Row]{sessionhistory.After(claudeItems, after), sessionhistory.After(codexItems, after)}
	sources := []historywire.SourceState{claudeState, codexState}
	if n.runtimes != nil {
		ctx, cancel := context.WithTimeout(ctx, assistantRuntimesTimeout)
		defer cancel()
		read, states := n.runtimesHistory(ctx, n.runtimes.Ready(), q, exclude, n.assistantHistoryRuntimeKeep)
		parts, sources = append(parts, read...), append(sources, states...)
	}
	return sessionexec.FinalizeAssistantHistoryAnswer(historyread.Answer(parts, sources, q.Limit)), nil
}

// assistantHistoryRuntimeKeep classifies a normalized runtime history row as an assistant conversation.
func (n *Node) assistantHistoryRuntimeKeep(s *proto.Session) bool {
	return sessionexec.AssistantHistoryRuntimeKeep(s, n.runtimeAssistant)
}

// claudeAssistantHistory lists every Claude Code transcript in this node's own assistant/health project
// directories updated in the window, whatever its age or count.
func (n *Node) claudeAssistantHistory(ctx context.Context, q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState, error) {
	state := historywire.SourceState{Source: historywire.SourceClaude, Honored: true, Complete: true}
	ownVal := n.ownPersonaOf()
	own, keep := func() ownPersona { return ownVal }, n.listPolicy.KeepSnapshot()
	type cand struct {
		id, path, base string
		st             os.FileInfo
	}
	newest := map[string]cand{} // an older copy in another config directory is the same session
	for _, p := range n.globProjects("*", "*.jsonl") {
		if err := ctx.Err(); err != nil {
			state.Complete = false
			return nil, state, err
		}
		id, base := strings.TrimSuffix(filepath.Base(p), ".jsonl"), filepath.Base(filepath.Dir(p))
		if !validID(id) || !ownVal.assistantProject(base) { // another Persona manager's assistant project (#22961)
			continue
		}
		st, err := os.Stat(p)
		if err != nil || (!q.Since.IsZero() && st.ModTime().Before(q.Since.Truncate(time.Millisecond))) || (ownedOnly && !n.state.OwnsLaunch(id)) {
			continue
		}
		if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
			continue
		}
		newest[id] = cand{id: id, path: p, base: base, st: st}
	}
	out, err := historyread.CollectBounded(ctx, slices.Collect(maps.Values(newest)), 0, func(c cand) (item sessionhistory.Item[historywire.Row], ok bool) {
		m := n.metaQuick(c.path, c.st)
		updated := lastUsed(m, c.st)
		if !q.In(updated) {
			return item, false
		}
		cwd := n.assistantHome(c.id, m.cwd)
		if !identity.IsAssistantDir(cwd) && !identity.InSpace(cwd) {
			if dir := n.assistantDirOfProject(c.base); dir != "" {
				cwd = dir
			} else {
				cwd = identity.AssistantDir(n.home)
			}
		}
		if !n.sessionScopeAllows(cwd) || n.restBlocked(c.id, cwd, keep) || n.foreignAssistantRow(c.id, "", cwd, own) {
			return item, false
		}
		s := proto.Session{
			SessionID: c.id, Title: m.title, Cwd: cwd, Status: proto.StatusOffline, Model: m.model,
			Agent: "claude", AgentSurface: m.surface, LastText: snippet(m.lastText), UpdatedAt: updated,
			Rev: c.st.Size(), Assistant: true, Capabilities: &proto.SessionCapabilities{Read: true},
		}
		untitled(&s, m)
		return n.historyItem(historywire.Row{Session: s, Source: historywire.SourceClaude, ActiveAt: updated}), true
	})
	if err != nil {
		state.Complete = false
		return nil, state, err
	}
	return sessionhistory.Sorted(out), state, nil
}

// codexAssistantHistory lists Codex assistant rollouts resolved from node state (including archived_sessions).
func (n *Node) codexAssistantHistory(ctx context.Context, q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState, error) {
	state := historywire.SourceState{Source: historywire.SourceCodex, Honored: true, Complete: true}
	if n.state == nil || n.codexPool == nil {
		return nil, state, ctx.Err()
	}
	cwds, keep, pass := n.state.CodexAssistantCwds(), n.listPolicy.KeepSnapshot(), newListRound()
	type cand struct {
		id, cwd, path, home, thread string
		st                          os.FileInfo
		archived                    bool
	}
	cands := make([]cand, 0, len(cwds))
	for id, storedCwd := range cwds {
		if err := ctx.Err(); err != nil {
			state.Complete = false
			return nil, state, err
		}
		cwd := n.resolvedCodexAssistantDir(id, storedCwd, pass.codexFacts())
		if cwd == "" || (ownedOnly && !n.state.OwnsLaunch(id)) || n.codexBlocked(id) || !n.sessionScopeAllows(cwd) || n.restBlocked(id, cwd, keep) {
			continue
		}
		src, ok := n.codexAssistantResumeSource(id, pass.rolloutFacts())
		if !ok || src.Path() == "" {
			continue
		}
		path := src.Path() // the resolved rollout, which may live under archived_sessions
		st, err := pass.files().stat(path)
		if err != nil || !st.Mode().IsRegular() || (!q.Since.IsZero() && st.ModTime().Before(q.Since.Truncate(time.Millisecond))) {
			continue
		}
		cands = append(cands, cand{id, cwd, path, src.Home(), src.Thread(), st, filepath.Base(filepath.Dir(path)) == "archived_sessions"})
	}
	out, err := historyread.CollectBounded(ctx, cands, 0, func(c cand) (item sessionhistory.Item[historywire.Row], ok bool) {
		m := n.metaQuick(c.path, c.st)
		updated := lastUsed(m, c.st)
		if !q.In(updated) {
			return item, false
		}
		s := proto.Session{
			SessionID: c.id, Title: codexhistory.ThreadTitle(c.home, c.thread), Cwd: c.cwd, Status: proto.StatusOffline,
			Model: m.model, LastText: snippet(m.lastText), UpdatedAt: updated, Rev: c.st.Size(),
			AgentName: filepath.Base(c.home), Archived: c.archived, Assistant: true,
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		untitled(&s, m)
		return n.historyItem(historywire.Row{Session: s, Source: historywire.SourceCodex, ActiveAt: updated}), true
	})
	if err != nil {
		state.Complete = false
		return nil, state, err
	}
	return sessionhistory.Sorted(out), state, nil
}
