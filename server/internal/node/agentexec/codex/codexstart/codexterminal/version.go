package codexterminal

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/transcript"
)

// codexThreadStart is when a rollout's thread began (its session_meta) and the text of its first user message ("" when
// there is none yet). The scanner core lives in codexstart; the node binds its
// zstd-aware rollout opener.
func ThreadStart(path string) (time.Time, string) {
	return codexstart.ThreadStart(path, transcript.OpenRollout)
}

// codexRolloutVersion is the Codex version the rollout at a path names.
var RolloutVersion = codexhome.VersionReader(transcript.OpenRollout)
