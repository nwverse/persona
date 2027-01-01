package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/transcript"
)

// codexHistoryPreviewThread returns the current physical key only when the App and
// the retained history agree. A missing continuation can leave indexed stale rows.
func codexHistoryPreviewThread(src codexdaemon.Source, t appdb.Thread) string {
	if current, ok := codexPaginatedThreadOf(src); ok && current.RolloutPath != t.RolloutPath {
		return ""
	}
	if !codexdesktop.IsContinuationPath(t.RolloutPath) {
		return src.Thread()
	}
	segments, err := codexhistory.Segments(src.Home(), codexhistory.Thread{
		ID: t.ID, Paginated: t.Paginated, RolloutPath: t.RolloutPath,
	}, transcript.OpenRollout)
	if err != nil || len(segments) < 2 {
		return ""
	}
	return segments[len(segments)-1].ID
}
