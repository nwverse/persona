package devicewire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// UsageWrite is one node's "usage" notification to store (PutUsage's arguments).
type UsageWrite struct {
	Machine     wireids.MachineID
	Buckets     []proto.UsageBucket
	ReplaceFrom time.Time
	Add         bool // runtime-only deltas, never reconstructed by a file scan
	// Dirs: what the node resolved directories to (the notification's "dirs"), kept before the buckets.
	Dirs []proto.UsageDir
	// Directions is indexed like Buckets. An absent partition leaves the entire bucket not split.
	Directions [][]UsageAllocation
	// SessionShards is indexed like Buckets. Each map is the node's local-session
	// decomposition of that bucket (proto.UsageReportBucket.Sessions), persisted
	// for task attribution. It is a split of the parent totals, never extra
	// counts. Nil means the notification carried no session partition.
	SessionShards []map[wireids.SessionID]proto.UsageCounts
	// OwnerLookup resolves a session's direction and role for per-session delta
	// attribution during shard-aware replay. Nil disables shard delta replay.
	OwnerLookup func(machine wireids.MachineID, session wireids.SessionID, minute int64) UsageOwner
	// DeferOwnership preserves the last confirmed parts and shard checkpoint on a lookup error.
	DeferOwnership bool
}

// UsageRow is one model and launcher's usage over a step (Minute: the step's start).
type UsageRow = proto.UsageBucket

// UsageBy is how UsageSpans splits a span's tokens: every machine's and agent's together, or by machine, by agent or by
// model.
type UsageBy int

const (
	UsageSum UsageBy = iota
	UsageByMachine
	UsageByAgent
	UsageByModel
)

// UsageSpan is the tokens of one span of UsageSpans' bounds: every machine's, or one machine's, agent's or model's.
type UsageSpan struct {
	Span       int               // bounds[Span] to bounds[Span+1]
	Machine    wireids.MachineID // UsageByMachine's; "" otherwise
	Agent      string            // UsageByAgent's ("" for the rows stored before agents were kept apart); "" otherwise
	Model      string            // UsageByModel's, as the Agent named it ("" when it named none); "" otherwise
	Input      int64             // not from the cache
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// UsageDirRow is one machine's latest resolution of one directory (usage_dirs; docs/server/machines.md "Token usage by
// project").
type UsageDirRow struct {
	Machine wireids.MachineID
	proto.UsageDir
}

// UsageDirSpan is the tokens of one span of UsageDirSpans' bounds of one machine's directory, and with detail of one
// agent, model and launcher there.
type UsageDirSpan struct {
	Span                         int // bounds[Span] to bounds[Span+1]
	Machine                      wireids.MachineID
	Dir                          string
	Agent, Model, Launcher       string // UsageDirSpans' detail; "" otherwise
	Input, CacheWrite, CacheRead int64
	Output                       int64
	Requests                     int
}

// UsageBackfill is how far a machine's backfill of an agent got (usage_backfill, docs/server/machines.md "Backfill").
type UsageBackfill struct {
	Through time.Time // the start of the last hour sent; zero: none yet
	Done    time.Time // when the scan finished; zero: not yet
	Hours   int       // hours stored
}

// UsageDirectionSpan includes the original counts so legacy usage can be
// reconciled without assigning a directory to a direction.
type UsageDirectionSpan struct {
	Model, Launcher, Agent string
	Total                  UsageTokens
	Parts                  []UsageAllocation
}

// UsageBucketRow is one raw machine_usage row as stored (minute/ten-minute/hour
// rollups coexist by step). Unlike UsageSpans it keeps the bucket start so the
// task-attribution core can match binding intervals per bucket. The caller must
// not sum across steps: rollup deletes the finer rows it folds, so within a
// window every fact appears once at its current step.
type UsageBucketRow struct {
	MachineID  wireids.MachineID
	Ts         time.Time
	Step       int16
	Model      string
	Launcher   string
	Agent      string
	Dir        string
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// UsageSessionShardRow is one persisted node session decomposition of a minute
// bucket (usage_session_shards). It carries the session identity the aggregated
// machine_usage row lacks; task attribution matches it to todo_agents.
type UsageSessionShardRow struct {
	MachineID  wireids.MachineID
	Ts         time.Time
	Model      string
	Launcher   string
	Agent      string
	Dir        string
	SessionID  wireids.SessionID
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}
