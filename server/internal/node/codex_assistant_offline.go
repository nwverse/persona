package node

import (
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
)

const codexAssistantRetry = 5 * time.Second

func (n *Node) resolvedCodexAssistantDir(id, storedCwd string, pass *codexRound) string {
	if storedCwd != "" {
		if n.ownedCodexAssistantDir(storedCwd, n.assistantManagerID.Load(), pass.rolloutFacts().files()) != "" {
			return storedCwd
		}
		return ""
	}
	if n.state == nil || n.codexPool == nil || !validID(id) || n.sessionListingPending.Load() {
		return ""
	}
	current, ok := n.state.Get(id)
	if !ok || !current.CanRestoreCodexAssistant() {
		return ""
	}
	if current.Cwd() != "" {
		return n.resolvedCodexAssistantDir(id, current.Cwd(), pass)
	}
	manager := n.assistantManagerID.Load()
	if manager != nil && *manager == "" || manager == nil && n.sessionScope == nil {
		return ""
	}
	source, _ := n.codexPool.Source(id)
	registry := n.codexPool

	miss, cached := registry.AssistantMiss(id)

	if cached && miss.Source() == codexhome.NewAssistantSource(source.Home(), source.Thread(), source.Path()) && miss.Manager() == manager && time.Now().Before(miss.Until()) {
		return ""
	}

	rollout := n.offlineCodexAssistantSource(id, source, pass.rolloutFacts())
	cwd := n.verifiedCodexAssistantDir(id, rollout, manager, pass)
	if cwd == "" {
		if !pass.rolloutFacts().reads().HomeUnavailable(rollout.Home()) && (rollout.Home() != "" || pass == nil || len(pass.rollouts.UnavailableHomes) == 0) {

			registry.RecordAssistantMiss(id, codexhome.NewAssistantMiss(codexhome.NewAssistantSource(source.Home(), source.Thread(), source.Path()), manager, time.Now().Add(codexAssistantRetry)))

		}
		return ""
	}
	if source.Home() == "" && n.codexPool.RegisterCanonical(rollout.Home(), rollout.Thread(), rollout.Path()) != id {
		return ""
	}
	return n.state.ReuseCodexDirectory(id, cwd, current.CreationID(), current.Incarnation(), current.TodoCreationID(), manager, n.assistantManagerID.Load)
}

func (n *Node) assistantDirScope() codexhome.AssistantDirScope {
	if n.sessionScope != nil {
		return codexhome.NewAssistantDirScope(n.home, n.dir, n.sessionScope.dir, true)
	}
	return codexhome.NewAssistantDirScope(n.home, n.dir, "", false)
}

func assistantDirResolver(pass *sessionlist.Files) func(string) string {
	return func(p string) string { return nodeassistant.ScopePathIn(p, pass.EvalSymlinks) }
}

func (n *Node) checkAssistantDir(cwd string, manager *string) error {
	return codexhome.CheckAssistantDir(cwd, manager, n.assistantDirScope(), assistantDirResolver(nil))
}

func (n *Node) checkLiveAssistantDir(ref nodeassistant.Ref) error {
	idn, ok := n.Assistants().Read(ref)
	if !ok || !idn.Alive {
		return nil
	}
	manager := n.assistantManagerID.Load()
	if manager != nil && *manager == "" {
		return codexhome.ErrAssistantDirectoryUnverified
	}
	if codexhome.IsCodexAssistantAgent(idn.Agent) || manager != nil && identity.IsAssistantDir(idn.Cwd) {
		return n.checkAssistantDir(idn.Cwd, manager)
	}
	return nil
}

func (n *Node) codexAssistantResumeDir(id string, st record.View) (string, error) {
	cwd := st.Cwd()
	if cwd == "" {
		cwd = n.resolvedCodexAssistantDir(id, st.Cwd(), nil)
	}
	return cwd, n.checkAssistantDir(cwd, n.assistantManagerID.Load())
}

func (n *Node) offlineCodexAssistantSource(id string, src codexdaemon.Source, pass *rolloutRound) codexdaemon.Source {
	if src.Home() != "" {
		src = src.WithPath(codexhistory.RolloutPathIn(src.Home(), src.Thread(), pass.reads()))
		return src
	}
	if !strings.HasPrefix(id, "c0de-") {
		src = codexdaemon.NewSource(n.identityReader().LegacyHome(), id, src.Path())
		src = src.WithPath(codexhistory.RolloutPathIn(src.Home(), id, pass.reads()))
		return src
	}
	if path := n.oldCodexTranscriptIn(id, pass); path != "" {
		for _, home := range n.codexPool.Inventory().Homes {
			if codexhome.AssistantRolloutIn(home, path) {
				meta, _ := codexhistory.MetaOfIn(home, path, pass.reads())
				return codexdaemon.NewSource(home, meta.ThreadID, path)
			}
		}
	}
	return src
}

func (n *Node) codexAssistantResumeSource(id string, pass *rolloutRound) (codexdaemon.Source, bool) {
	if n.codexPool == nil || !validID(id) || n.CodexBlocked(id) {
		return codexdaemon.Source{}, false
	}
	src, known := n.codexPool.Source(id)
	if known {
		if path, err := resolveCodexRolloutPath(src.Path(), pass.files()); err == nil {
			src = src.WithPath(path)
		} else {
			src = src.WithPath(codexhistory.RolloutPathIn(src.Home(), src.Thread(), pass.reads()))
		}
	} else {
		src = n.offlineCodexAssistantSource(id, src, pass)
	}
	if src.Home() == "" || !codexrewrite.IsUUID(src.Thread()) || !n.codexPool.MatchesSourceID(id, src) ||
		!codexhome.AssistantRolloutIn(src.Home(), src.Path()) || !n.scopedTranscript(src.Path()) {
		return codexdaemon.Source{}, false
	}
	if info, err := pass.files().Stat(src.Path()); err != nil || !info.Mode().IsRegular() ||
		codexhistory.RolloutThreadIDIn(src.Home(), src.Path(), pass.reads()) != src.Thread() {
		return codexdaemon.Source{}, false
	}
	if n.codexPool.RegisterCanonical(src.Home(), src.Thread(), src.Path()) != id {
		return codexdaemon.Source{}, false
	}
	return src, true
}

func (n *Node) verifiedCodexAssistantDir(id string, src codexdaemon.Source, manager *string, pass *codexRound) string {
	if src.Path() == "" || !n.codexPool.MatchesSourceID(id, src) || n.CodexBlocked(id) ||
		filepath.Base(filepath.Dir(src.Path())) == "archived_sessions" ||
		!sessionScopeWithin(filepath.Join(src.Home(), "sessions"), src.Path()) || !n.scopedTranscript(src.Path()) {
		return ""
	}
	if info, err := pass.rolloutFacts().files().Stat(src.Path()); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	meta, ok := codexhistory.ReadRolloutMeta(src.Path())
	if !ok || !meta.Valid || meta.ThreadID != src.Thread() || meta.Sub {
		return ""
	}
	// Backfilling a stored directory uses the current link target.
	cwd := n.ownedCodexAssistantDir(meta.Cwd, manager, nil)
	if cwd == "" {
		return ""
	}
	origin := codexdesktop.ReadOriginNow(src.Path())
	if origin.Originator() != codexAssistantClient || origin.CLI() || origin.Source() == "cli" || origin.Source() == "tui" ||
		origin.Exec() || origin.Guardian() || origin.Sub() || origin.AgentCreated() || desktopOriginThread(origin, src, pass) {
		return ""
	}
	if n.codexAssistantOwnedElsewhere(id, src) {
		return ""
	}
	return cwd
}

func (n *Node) ownedCodexAssistantDir(cwd string, manager *string, pass *sessionlist.Files) string {
	return codexhome.OwnedAssistantDir(cwd, manager, n.assistantDirScope(), assistantDirResolver(pass))
}

func (n *Node) codexAssistantOwnedElsewhere(id string, src codexdaemon.Source) bool {
	n.mu.Lock()
	_, agent := n.panes.View().AgentOK(id)
	proc := n.processes.Has(id)
	cachedPath := n.localTranscripts.Paths().Path(id)
	n.mu.Unlock()
	if agent || proc || n.paneOf(id) != "" || n.processes.ExternalStartPending(id) ||
		stream.IsClaudeTranscript(cachedPath, id) || n.processes.RoundParent(n.state, id) != "" {
		return true
	}
	if _, _, known := n.runtimes.Belongs(id); known || n.runtimes.CodexThreads()[src.Thread()].Session != "" {
		return true
	}
	held := n.codexPool.LiveRollout(id) != ""
	if _, _, err := n.codexPool.SourceOwner(src); held || !errors.Is(err, codexdaemon.ErrNoOwner) {
		return true
	}
	return n.handoff().OS.Held(src, n.inspectRound(nil)) || n.handoff().HeldNow(src.Path()) || len(n.globProjects("*", id+".jsonl")) > 0
}

// codexAssistantRecord checks saved ownership and the registered transcript before falling back to runtime discovery.
func (n *Node) codexAssistantRecord(id string, st record.View, pass *listRound) (bool, string) {
	if cwd := n.resolvedCodexAssistantDir(id, st.Cwd(), pass.codexFacts()); cwd != "" {
		if st.Cwd() == "" {
			return true, cwd
		}
		return true, ""
	}
	if st.CanRestoreCodexAssistant() && (st.OriginKnown() || identity.IsAssistantDir(st.Cwd())) {
		if _, known := n.codexPool.Source(id); known || st.Launcher() == "codex" || strings.HasPrefix(id, "c0de-") {
			return true, ""
		}
	}
	return false, ""
}
