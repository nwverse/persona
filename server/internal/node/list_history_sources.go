package node

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ClaudeHistory lists the Claude Code transcripts updated in the window, whatever their age, with the live list's
// filters on whose they are (scope, blocked directories, other platforms' and programs' runs, probes that never said
// anything). The assistant's conversations are not Agents' sessions: left out.
func (source claudeCLI) ClaudeHistory(ctx context.Context, q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], error) {
	n := source.n
	type cand struct {
		id, path string
		st       os.FileInfo
	}
	n.mu.Lock()
	forked := maps.Clone(n.forked)
	n.mu.Unlock()
	own, persona, unlisted := n.ownPersonaOf(), n.personaProjectDirs(), n.runtimes.UnlistedTranscripts()
	newest := map[string]cand{} // an older copy in another config directory is the same session
	for _, p := range n.globProjects("*", "*.jsonl") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) || (ownedOnly && !n.state.OwnsLaunch(id)) {
			continue
		}
		st, err := os.Stat(p)
		if err != nil || st.ModTime().UnixMilli() < q.Since.UnixMilli() || (st.Size() < 2048 && !forked[id] && !ownedOnly) {
			continue // a record last written before the window was not used in it
		}
		// The assistant's conversations are not Agents' work, this node's nor another Persona's on the computer (#22961).
		base := filepath.Base(filepath.Dir(p))
		if own.assistantProject(base) || assistantShapedProject(base) || (!forked[id] && (n.listPolicy.Filtered(n.home, "claude", p) || !unlisted[id] && n.oneShotRun(id, base, p, st, persona))) {
			continue
		}
		if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
			continue
		}
		newest[id] = cand{id, p, st}
	}
	keep := n.listPolicy.KeepSnapshot()
	out, err := historyread.CollectBounded(ctx, slices.Collect(maps.Values(newest)), 0, func(c cand) (item sessionhistory.Item[historywire.Row], ok bool) {
		m := n.metadata().Quick(c.path, c.st)
		updated := metadata.LastUsed(m, c.st)
		if !q.In(updated) || isLauncherCheckRun(c.path, m) || !n.sessionScopeAllows(m.Tail().Cwd) || n.restBlocked(c.id, m.Tail().Cwd, keep) ||
			(m.Tail().LastText == "" && m.Tail().LastTextAt.IsZero() && m.Tail().Title == "" && !forked[c.id] && c.st.Size() <= metadata.QuickTail) {
			return item, false
		}
		s := proto.Session{
			SessionID: c.id, Title: m.Tail().Title, Cwd: m.Tail().Cwd, Status: proto.StatusOffline, Model: m.Tail().Model,
			Agent: "claude", AgentSurface: m.Tail().Surface, LastText: metadata.Snippet(m.Tail().LastText), UpdatedAt: updated,
			Rev: c.st.Size(), Capabilities: &proto.SessionCapabilities{Read: true},
		}
		metadata.Untitled(&s, m)
		return n.publisher().HistoryItem(historywire.Row{Session: s, Source: historywire.SourceClaude, ActiveAt: updated}), true
	})
	if err != nil {
		return nil, err
	}
	return sessionhistory.Sorted(out), nil
}

// CodexHistory lists the Codex rollouts (every configured home, archived ones too) updated in the window, whatever
// their age: the conversations only, not their subagents' threads or programs' one-shot runs (codex exec), with the
// live list's filters on whose they are. The assistant's conversations are left out.
func (source codexCLI) CodexHistory(ctx context.Context, q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], error) {
	n := source.n
	if n.codexPool == nil {
		return nil, ctx.Err()
	}
	type cand struct {
		id, home, path, thread string
		st                     os.FileInfo
		archived               bool
	}
	newest, deadline := map[string]cand{}, time.Now().Add(n.CodexHomeListBudget())
	for _, home := range n.codexPool.Inventory().Homes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !n.CodexHomeReadable(home, deadline) {
			continue
		}
		live, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl"))
		archived, _ := filepath.Glob(filepath.Join(home, "archived_sessions", "rollout-*.jsonl"))
		for i, p := range append(live, archived...) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			thread := codexrewrite.RolloutID(p)
			if thread == "" {
				continue
			}
			st, err := os.Stat(p)
			if err != nil || st.ModTime().UnixMilli() < q.Since.UnixMilli() {
				continue
			}
			if meta := codexhistory.MetaOf(home, p); meta.Sub || identity.IsAssistantDir(meta.Cwd) || readCodexOriginIn(p, nil).Exec() {
				continue
			}
			id := n.codexPool.PublicID(home, thread)
			if ownedOnly && !n.state.OwnsLaunch(id) {
				continue
			}
			if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
				continue
			}
			newest[id] = cand{id, home, p, thread, st, i >= len(live)}
		}
	}
	keep := n.listPolicy.KeepSnapshot()
	out, err := historyread.CollectBounded(ctx, slices.Collect(maps.Values(newest)), 0, func(c cand) (item sessionhistory.Item[historywire.Row], ok bool) {
		if n.isAssistantSession(c.id) || n.listPolicy.Filtered(n.home, "codex", c.path) && !keep[c.id] || n.CodexBlocked(c.id) {
			return item, false
		}
		m := n.metadata().Quick(c.path, c.st)
		updated := metadata.LastUsed(m, c.st)
		if !q.In(updated) || !n.sessionScopeAllows(m.Tail().Cwd) || n.restBlocked(c.id, m.Tail().Cwd, keep) {
			return item, false
		}
		s := proto.Session{
			SessionID: c.id, Agent: "codex", SourceKind: "codex_history", SourceThreadID: c.thread, Status: proto.StatusOffline,
			Cwd: m.Tail().Cwd, Model: m.Tail().Model, LastText: metadata.Snippet(m.Tail().LastText), UpdatedAt: updated, Rev: c.st.Size(),
			AgentSurface: m.Tail().Surface, Title: codexhistory.ThreadTitle(c.home, c.thread), AgentName: filepath.Base(c.home),
			Archived: c.archived, Capabilities: &proto.SessionCapabilities{Read: true},
		}
		if m.Tail().Surface == transcript.SurfaceT3Code {
			s.AgentName = "T3 Code"
		}
		metadata.Untitled(&s, m)
		return n.publisher().HistoryItem(historywire.Row{Session: s, Source: historywire.SourceCodex, ActiveAt: updated}), true
	})
	if err != nil {
		return nil, err
	}
	return sessionhistory.Sorted(out), nil
}

// ClaudeAssistantHistory lists every Claude Code transcript in this node's own assistant/health project
// directories updated in the window, whatever its age or count.
func (source claudeCLI) ClaudeAssistantHistory(ctx context.Context, q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState, error) {
	n := source.n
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
		m := n.metadata().Quick(c.path, c.st)
		updated := metadata.LastUsed(m, c.st)
		if !q.In(updated) {
			return item, false
		}
		cwd := n.assistantHome(c.id, m.Tail().Cwd)
		if !identity.IsAssistantDir(cwd) && !identity.InSpace(cwd) {
			if dir := sessionexec.AssistantProjectOf(n.home, c.base); dir != "" {
				cwd = dir
			} else {
				cwd = identity.AssistantDir(n.home)
			}
		}
		if !n.sessionScopeAllows(cwd) || n.restBlocked(c.id, cwd, keep) || n.foreignAssistantRow(c.id, "", cwd, own) {
			return item, false
		}
		s := proto.Session{
			SessionID: c.id, Title: m.Tail().Title, Cwd: cwd, Status: proto.StatusOffline, Model: m.Tail().Model,
			Agent: "claude", AgentSurface: m.Tail().Surface, LastText: metadata.Snippet(m.Tail().LastText), UpdatedAt: updated,
			Rev: c.st.Size(), Assistant: true, Capabilities: &proto.SessionCapabilities{Read: true},
		}
		metadata.Untitled(&s, m)
		return n.publisher().HistoryItem(historywire.Row{Session: s, Source: historywire.SourceClaude, ActiveAt: updated}), true
	})
	if err != nil {
		state.Complete = false
		return nil, state, err
	}
	return sessionhistory.Sorted(out), state, nil
}

// CodexAssistantHistory lists Codex assistant rollouts resolved from node state (including archived_sessions).
func (source codexCLI) CodexAssistantHistory(ctx context.Context, q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState, error) {
	n := source.n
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
		if cwd == "" || (ownedOnly && !n.state.OwnsLaunch(id)) || n.CodexBlocked(id) || !n.sessionScopeAllows(cwd) || n.restBlocked(id, cwd, keep) {
			continue
		}
		src, ok := n.codexAssistantResumeSource(id, pass.rolloutFacts())
		if !ok || src.Path() == "" {
			continue
		}
		path := src.Path() // the resolved rollout, which may live under archived_sessions
		st, err := pass.files().Stat(path)
		if err != nil || !st.Mode().IsRegular() || (!q.Since.IsZero() && st.ModTime().Before(q.Since.Truncate(time.Millisecond))) {
			continue
		}
		cands = append(cands, cand{id, cwd, path, src.Home(), src.Thread(), st, filepath.Base(filepath.Dir(path)) == "archived_sessions"})
	}
	out, err := historyread.CollectBounded(ctx, cands, 0, func(c cand) (item sessionhistory.Item[historywire.Row], ok bool) {
		m := n.metadata().Quick(c.path, c.st)
		updated := metadata.LastUsed(m, c.st)
		if !q.In(updated) {
			return item, false
		}
		s := proto.Session{
			SessionID: c.id, Title: codexhistory.ThreadTitle(c.home, c.thread), Cwd: c.cwd, Status: proto.StatusOffline,
			Model: m.Tail().Model, LastText: metadata.Snippet(m.Tail().LastText), UpdatedAt: updated, Rev: c.st.Size(),
			AgentName: filepath.Base(c.home), Archived: c.archived, Assistant: true,
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		metadata.Untitled(&s, m)
		return n.publisher().HistoryItem(historywire.Row{Session: s, Source: historywire.SourceCodex, ActiveAt: updated}), true
	})
	if err != nil {
		state.Complete = false
		return nil, state, err
	}
	return sessionhistory.Sorted(out), state, nil
}
