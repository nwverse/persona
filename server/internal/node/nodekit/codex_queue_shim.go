package nodekit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexqueue"
)

var codexHomeTags sync.Map // home string -> 12-char sha256 hex prefix

// CodexHomeTag returns the memoized 12-character hex SHA-256 prefix for a Codex home directory path.
func CodexHomeTag(home string) string {
	if tag, ok := codexHomeTags.Load(home); ok {
		return tag.(string)
	}
	h := sha256.Sum256([]byte(home))
	tag := hex.EncodeToString(h[:6])
	codexHomeTags.Store(home, tag)
	return tag
}

// ParseCodexSourceObject parses a Codex session_meta / state DB subagent JSON source object.
func ParseCodexSourceObject(raw json.RawMessage) (parent string, guardian, sub bool) {
	var top struct {
		Subagent json.RawMessage `json:"subagent"`
	}
	if json.Unmarshal(raw, &top) != nil || len(top.Subagent) == 0 || bytes.Equal(top.Subagent, []byte("null")) {
		return "", false, false
	}
	var spawn struct {
		ThreadSpawn struct {
			Parent string `json:"parent_thread_id"`
		} `json:"thread_spawn"`
		Other string `json:"other"`
	}
	if top.Subagent[0] == '{' && json.Unmarshal(top.Subagent, &spawn) == nil {
		parent, guardian = spawn.ThreadSpawn.Parent, spawn.Other == "guardian"
	}
	return parent, guardian, true
}

// PickLatestCodexQueueDB returns the highest-numbered queue_<N>.sqlite path inside home from directory entry names.
// The pure selection moved to agentexec/codex/codexqueue.
func PickLatestCodexQueueDB(home string, names []string) string {
	return codexqueue.PickLatestDB(home, names)
}

// CloneCodexNativeQueue returns a deep copy of a per-thread queued prompt map.
func CloneCodexNativeQueue(in map[string][]string) map[string][]string {
	return codexqueue.Clone(in)
}

// CodexNativeQueueCache caches decoded queue_*.sqlite rows per Codex home validated by file stamp.
// The implementation lives in agentexec/codex/codexqueue; this alias keeps nodekit callers and
// tests on the local name.
type CodexNativeQueueCache = codexqueue.NativeCache

// NewCodexNativeQueueCache constructs an empty native queue cache.
func NewCodexNativeQueueCache() *CodexNativeQueueCache {
	return codexqueue.NewNativeCache()
}
