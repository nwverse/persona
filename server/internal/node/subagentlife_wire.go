package node

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// subagentFile opens "<parent>@<agent>" as a transcript, including a workflow run's agent.
func (n *Node) SubagentFile(id string) (*transcript.File, error) {
	parent, agent, ok := subagentlife.SplitID(id)
	if !ok {
		return nil, fmt.Errorf("bad subagent id %q", id)
	}
	dir := subagentlife.Directory(n.TranscriptPath(parent))
	if dir == "" {
		return nil, stream.NotFound(parent)
	}
	p := filepath.Join(dir, "agent-"+agent+".jsonl")
	if _, err := os.Stat(p); err != nil {
		if p = subagentlife.WorkflowAgentFile(dir, agent); p == "" {
			return nil, fmt.Errorf("subagent %s not found", agent)
		}
	}
	return transcript.NewSubagentFile(p), nil
}

func (n *Node) subagentsInPass(parent string, pass *sessionlist.Files) []proto.Subagent {
	dir := subagentlife.Directory(n.TranscriptPath(parent))
	var listDir func(string) ([]string, error)
	if pass != nil {
		listDir = pass.DirNames
	}
	return subagentlife.List(parent, dir, listDir, n.subagentRunning(n.TranscriptPath(parent)))
}

// subagentRunning adapts the background transcript scan's per-subagent ended verdict under its own lock.
func (n *Node) subagentRunning(path string) func(id, toolUseID string) (bool, bool) {
	sc := n.metadata().BackgroundScan(path)
	return func(id, toolUseID string) (bool, bool) {
		if sc == nil {
			return false, false // no scan verdict: keep the file-age verdict
		}
		return !sc.SubagentEnded(id, toolUseID), true
	}
}

// setBackground fills s's background work from the session meta: the listed workflows and the tasks still running.
func (n *Node) setBackground(s *proto.Session, m metadata.Meta) {
	s.Workflows = subagentlife.Workflows(subagentlife.Directory(n.TranscriptPath(s.SessionID)), s.SessionID, m.Workflows(), m.Scripts())
	subagentlife.ApplyBackground(s, m.Background(), m.Ended())
}
