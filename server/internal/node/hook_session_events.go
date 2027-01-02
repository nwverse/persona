package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ultracode"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// RememberTranscript keeps the transcript path a hook names for its session.
func (n *Node) RememberTranscript(in hookwire.Input) {
	if in.TranscriptPath == "" || !validID(string(in.SessionID)) {
		return
	}
	n.localTranscripts.Paths().SetNow(string(in.SessionID), in.TranscriptPath)
}

// DrivesPane: a hook's pane is one this machine's hosts can drive (an Orca or Tern pane only where the set enables
// that host: both name the pane in every terminal of theirs, driven or not).
func (n *Node) DrivesPane(pane string) bool {
	switch host.ParsePane(pane).Kind {
	case host.Orca:
		return n.hostEnabled(proto.EngineOrca)
	case host.Tern:
		return n.hostEnabled(proto.EngineTern)
	case host.Rex:
		return n.hostEnabled(proto.EngineRex)
	}
	return true
}

func (n *Node) MaskedPane(pane, sid string) bool {
	sess := n.paneHerdrSession(pane)
	if n.herdrSessionBlocked(sess) && !n.isAssistantSession(sid) && !n.listPolicy.KeepHas(sid) {
		n.noteHerdrSessionID(sid, sess)
		return true
	}
	return false
}
func (n *Node) HasRecord(sid string) bool { _, ok := n.state.Get(sid); return ok }
func (g bashGate) TaskForm(sid string) (string, string) {
	st, _ := g.n.state.Get(sid)
	return st.TaskInstructionChannel(), st.TaskInstructions()
}
func (n *Node) ObserveProcess(in hookwire.Input, resume bool) {
	if ultracode.StartsProcess(in, resume) {
		n.RememberTranscript(in)
		n.ultraSwitches().Hooked(in)
	}
}
func (n *Node) ViewStop(ctx context.Context, reportOnly bool, in hookwire.Input) hooks.EventOutput {
	return hooks.Event(nodeassistant.ViewStopCheck(ctx, n.peer, n.isAssistantSession, reportOnly, in.HookEventName, string(in.AgentID), in.StopHookActive, string(in.SessionID), in.LastAssistantMessage))
}
func (n *Node) Checkpoint(ctx context.Context, in hookwire.Input, owns func(string) bool) hooks.EventOutput {
	sid := string(in.SessionID)
	st, ok := n.state.Get(sid)
	if guest, _, _, _, _ := n.guests(nil).Resolve(sid, in.Cwd); ok && !guest {
		return hooks.Event(nodeassistant.NewCheckpoints(n.state, n.dir, n.logger).PreCompact(ctx, sid, st, owns, n.checkpointPath))
	}
	return hooks.EventOutput{}
}
func (n *Node) IdleCompact(sid, path string) bool { return !n.claudeTranscriptOpen(sid, path, nil) }
func (n *Node) CompactDiscussion(sid string) bool {
	st, _ := n.state.Get(sid)
	return st.CompactProfile() == compaction.Discussion()
}
func (n *Node) Recovery(ctx context.Context, req sockRequest, in hookwire.Input) hooks.EventOutput {
	if recovery := n.compactRecoveryStart(ctx, req, in); recovery != nil {
		return hooks.Event(recovery)
	}
	return hooks.EventOutput{}
}
func (n *Node) Probe() []proto.Session {
	rows, at := n.inventory.Probe()
	if time.Since(at) > sessionexec.SessionProbeInventoryMaxAge {
		return nil
	}
	return rows
}
func (n *Node) PostToolWrites(in hookwire.Input) {
	sid, toolInput := string(in.SessionID), json.RawMessage(in.ToolInput)
	if events, noRef := larkgateport.PostToolLarkWriteEvents(in.ToolName, toolInput, []byte(in.ToolResponse), sid); n.peer != nil {
		if len(events) > 0 {
			gp := n.commandLink().Proxy()
			for _, sent := range events {
				go gp.ReportSent(n.commandLink(), sent)
			}
		}
		if noRef {
			n.logf("assistant: doc_cli_write_no_ref")
		}
	}
}
