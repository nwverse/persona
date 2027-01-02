package node

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter"
)

const runtimeUsageMaxCount = 1_000_000_000

type runtimeUsageReports = runtimeextras.UsageReports

type runtimeUsageReport struct {
	SessionID  string    `json:"session_id"`
	TS         time.Time `json:"ts"`
	Model      string    `json:"model"`
	RequestID  string    `json:"request_id"`
	Input      int64     `json:"input"`
	Output     int64     `json:"output"`
	CacheRead  int64     `json:"cache_read"`
	CacheWrite int64     `json:"cache_write"`
	Reasoning  int64     `json:"reasoning"`
}

func (n *Node) runtimeUsageReport(h *runtimeowner.Conn, params json.RawMessage, now time.Time) {
	var p runtimeUsageReport
	if json.Unmarshal(params, &p) != nil || n.peer == nil || n.runtimes == nil {
		return
	}
	minute := p.TS.Truncate(time.Minute)
	if minute.Before(now.Truncate(time.Minute).Add(-usageledger.Window)) || p.TS.After(now.Add(time.Minute)) || p.Model == "" || len(p.Model) > 256 || len(p.RequestID) > 512 {
		return
	}
	// Real requests fit comfortably below this ceiling. Reasoning is already in output.
	total := int64(0)
	for _, v := range []int64{p.Input, p.Output, p.CacheRead, p.CacheWrite} {
		if v < 0 || v > runtimeUsageMaxCount {
			return
		}
		total += v
	}
	if total == 0 || p.Reasoning < 0 || p.Reasoning > p.Output {
		return
	}
	agent := n.runtimes.UsageAgent(h, p.SessionID)
	if !runtimeowner.ValidID(agent) || usagemeter.FileMetered(agent) {
		return
	}
	st, _ := n.state.Get(p.SessionID)
	dir := ""
	if dirs := n.usageDirs.Load(); dirs != nil { // a manager that keeps directories (usage_dirs.go)
		cwd := st.Cwd()
		if cwd == "" && n.runtimes != nil {
			if row, _, ok := n.runtimes.RowOf(p.SessionID); ok {
				cwd = row.Cwd
			}
		}
		dir = usageledger.DirKey(cwd, n.home, dirs.Temps)
		dirs.Want(dir)
	}
	n.runtimeUsage.Record(h.Serial(), p.SessionID, p.RequestID, now, p.TS, proto.UsageBucket{
		Minute: minute.Unix(), Model: p.Model, Launcher: st.Launcher(), Agent: agent, Dir: dir,
		Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Requests: 1,
	})
}

func (n *Node) flushRuntimeUsage() {
	if n.peer == nil {
		return
	}
	dirs := n.usageDirs.Load()
	n.runtimeUsage.Flush(dirs != nil && dirs.Sessions, func(buckets []proto.UsageReportBucket) error {
		return n.peer.Notify("usage", map[string]any{"add": true, "buckets": buckets})
	})
}

// Resolve ownership, the listed row and its authorized attribution at one registry snapshot.
