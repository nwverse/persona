package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c codexCLI) rewindsRow(s *proto.Session, st record.View, pass *listRound) (supported, anyPoint bool) {
	return !c.n.assistantRewindForbidden(s.SessionID, s.Cwd, st, pass), false
}

func (c codexCLI) rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	n := c.n
	defer n.assistantExec().Life().Take(id)()
	p, err := n.processes.Recoveries().ForRewind(&n.processes, id)
	if err != nil {
		return nil, err
	}
	return o.request().Codex(ctx, id, p, n.state, n)
}

func (n *Node) VerifyCodexProfile(ctx context.Context, p *nodeassistant.Process) error {
	if err := n.checkLiveAssistantDir(nodeassistant.RefTo(p)); err != nil {
		return err
	}
	refreshCodexTasks(ctx, p, false, false)
	return nil
}

func (n *Node) ResumeCodexForRewind(ctx context.Context, id, launcher string, st record.View, requested modelswitch.Execution) (*nodeassistant.Process, error) {
	if err := n.managed.Ensure(ctx, launcher, n); err != nil {
		return nil, err
	}
	execution := modelExecution{Execution: requested}
	execution.IsMain = execution.IsMain || n.commands.Policy().HasLaunch(id)
	if execution.PersistedModel && execution.Model != "" {
		n.sanitizePersistedModel(ctx, id, launcher, st, &execution, false, st.IsMain() || st.FollowsSetting(), "")
	}
	if execution.Effort != "" && validModesFor("codex", "", execution.Effort) != nil {
		execution.Effort = ""
	}

	return n.spawnAssistantAppServer("codex", id, st.Cwd(), launcher, true, false, n.codexPermissionMode(id), execution)
}

func (n *Node) TrackRevertedRollout(id, newPath string) {
	n.mu.Lock()
	oldPath := n.localTranscripts.Paths().Path(id)
	n.localTranscripts.Paths().Set(id, newPath, time.Now())
	if oldPath != newPath {
		n.localTranscripts.Files().Delete(id)
		n.transcriptMetaCache.Metas().Delete(oldPath)
	}
	n.mu.Unlock()
}

func (n *Node) RefreshRevertedThread(id string) string {
	if n.CodexAppHistoryDir() != "" {
		if source, ok := n.codexPool.Source(id); ok {
			invalidateCodexPaginated(source.Home())
			_ = n.RefreshCodexAppHistory(id)
		}
	}

	history := ""
	if f, ferr := n.files().Open(id); ferr == nil {
		_ = n.output().Refresh(id, f)
		history = f.End().History
	}
	n.emitDelta(id, "")
	n.notifySessionsSoon()

	return history
}
