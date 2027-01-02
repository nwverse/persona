package node

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/localpath"
	agytext "github.com/nwverse/persona/server/internal/node/agentexec/agy/agyfulltext"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// Antigravity transcript reading. The read itself, with its stripes, snapshots, revisions and projection, is the agy
// owner's (agentexec/agy/read.go); this file passes it the node's checkpoint cache and keeps the names the other files
// of the node use for the transcript model.

// The AGY transcript read model lives in the execution-domain package. These
// aliases keep the node kernel and its tests on the same names while the
// substantive parse/project/summarize logic is owned by node/agentexec/agy/transcript.
type (
	agyStep            = agytranscript.AgyStep
	agyTranscriptUsage = agytranscript.AgyTranscriptUsage
	agyHistory         = agytranscript.AgyHistory
	agyTurnEvidence    = agytranscript.AgyTurnEvidence
	agyMedia           = agytranscript.AgyMedia
	agyPreview         = agytranscript.AgyPreview

	agyPaneFiles = agytranscript.PaneFiles
)

// agyRead reads a conversation through the agy owner with the node's checkpoint cache.
func (n *Node) agyRead(root *os.Root, key, conversation string, previous *agyPaneFiles) (agyHistory, *agyPaneFiles, error) {
	return n.agyLocal.Read(agyCheckpoints{}, root, key, conversation, previous)
}

// agyCheckpoints is the node's process-wide transcript-index cache, opened on first use. Without a private cache
// directory nothing is found or kept in it.
type agyCheckpoints struct{}

func (agyCheckpoints) store() agytranscript.CheckpointStore {
	dir, err := localpath.PrivateCacheDir("transcript-index")
	if err != nil {
		return nil
	}
	store, err := transcriptindex.Default(filepath.Join(dir, "antigravity"))
	if err != nil {
		return nil
	}
	return store
}

func (c agyCheckpoints) Load(key string) ([]byte, diskindex.Meta, bool) {
	if s := c.store(); s != nil {
		return s.Load(key)
	}
	return nil, diskindex.Meta{}, false
}

func (c agyCheckpoints) Save(key string, meta diskindex.Meta, payload []byte) error {
	if s := c.store(); s != nil {
		return s.Save(key, meta, payload)
	}
	return nil
}

func (c agyCheckpoints) Delete(key string) {
	if s := c.store(); s != nil {
		s.Delete(key)
	}
}

// Wire-path constants shared by the node's AGY readers.
const (
	agyTranscriptPath     = agytranscript.TranscriptPath
	agyFullTranscriptPath = agytranscript.FullTranscriptPath
)

func agyBrain(dir, id string) (*os.Root, error) { return agytranscript.Brain(dir, id) }
func agyReadFile(brain *os.Root, path string) ([]byte, error) {
	return agytranscript.ReadFile(brain, path)
}

func agyUserText(text string) string   { return compat.CleanAgyUserText(text) }
func agyToolOutput(text string) string { return agytext.ToolOutput(text) }
func agyAttachedImagePaths(text string) map[string]bool {
	return agytext.AttachedImagePaths(text)
}
