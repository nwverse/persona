package node

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agysubagent"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Antigravity background-task reconciliation. The pure step→task state machine
// (reconcile, restart/inventory/status/subagent rules, timer parsing, log-path
// validation) lives in node/agentexec/agy. This file keeps the Node-coupled companion
// row decoding, runtime registry read and transcript-log projection.

const agyBackgroundEndedLimit = agy.BackgroundEndedLimit

func agyStopped(status string) bool { return agy.BackgroundStopped(status) }

// agyRowExtras is what the Antigravity companion says on its rows beyond what the apps see.

// background: the tasks it hides on ACP history rows for a live pane (agy_pane_background).

// native: the rows whose conversation Persona neither started nor continued (agy_native, agyexited.go).

// acpActive says whether the companion itself has this conversation loaded or is running a turn.
// An absent entry means the companion did not report its own activity.

// ACP child PID, verified against the local companion before sampling CPU.

// agyRowExtrasFrom reads the companion-specific fields of a runtime.sessions push.
func agyRowExtrasFrom(params json.RawMessage) runtimewire.AgyRowExtras {
	var rows runtimewire.AgyRowExtras
	rows.Background, rows.Native, rows.ACPActive, rows.ACPPIDs = agysubagent.DecodeCompanionRows(params, runtimeowner.ValidID, func(tasks []proto.BackgroundTask) []proto.BackgroundTask {
		return runtimeBackground(tasks, maxRuntimeBackground, true)
	})
	return rows
}

// agyPaneRuntimeRow reads the companion row and its pane inventory from the same list update.

// Runtime metadata cannot grant access to node-local files. Use the local transcript
// for log paths and identify daemons before judging the remaining commands.
func (n *Node) agyRuntimeTaskLogs(s *proto.Session, conversation string, pass *agyRound) {
	if len(s.Background) == 0 && len(s.BackgroundEnded()) == 0 {
		return
	}
	meta, ok := n.agyTranscriptMetaForList(conversation, pass)
	if !ok {
		return
	}
	agy.AttachBackgroundMetadata(s, meta.Background().Running(), meta.Background().Ended())
	n.setAgyBackgroundWait(s, conversation, meta.Background(), time.Now())
}
