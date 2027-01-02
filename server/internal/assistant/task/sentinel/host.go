// Package sentinel is the supervised task's sentinel recovery (#18675): the bounded automatic resume of an Agent whose
// turn ended with the runtime's whole-reply "No response requested." stand-in while its task is still open. It owns the
// durable recovery budget (the assistant.sentinel_recovery setting, or process memory on a storeless hub), the in-flight
// nudge deliveries and their shutdown drain; no other package can reach its locks or its document. It reads the turn
// ledger and writes through the judging gate it is built with, and takes the rest of the assistant through its Host
// (docs/server/architecture.md "The assistant root package").
//
//persona:layer application
package sentinel

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the sentinel recovery takes from the rest of the assistant: the platform's base, and the settings, the
// shutdown flag and the narrow supervision operations the root's sentinel_wire.go implements.
type Host interface {
	platform.Base

	// SentinelConfig is the recovery's settings as they are now: whether it is on, and the cap on automatic resume
	// nudges per episode (MaxNudges of the saved setting).
	SentinelConfig(ctx context.Context) (enabled bool, maxNudges int)
	// Stopping says whether the shutdown drain has begun. It is read under the in-flight lock, so it must not block or
	// call back into the component.
	Stopping() bool
	// ReporterStopped says whether reporting conversation origin was stopped and the user has not talked in it since.
	ReporterStopped(ctx context.Context, origin string) bool
	// ResumeStoppedTaskAgent resumes t's stopped Agent target with prompt through the guarded supervisor resume, its
	// session.start carrying msgID; an error when the resume is not allowed or failed.
	ResumeStoppedTaskAgent(ctx context.Context, t todobook.Todo, target proto.Session, prompt, msgID string) (string, error)
	// EmitSignal queues a supervision signal for the task's supervisor.
	EmitSignal(g supervisequeue.Signal)
}

// Component is the sentinel recovery on its Host. Its two locks are leaves: nothing is called under either that takes
// another supervision lock, and neither is held while the other is taken.
type Component struct {
	host    Host
	turns   *turns.Ledger
	judging *roundbind.Judging

	gap          time.Duration // the minimum spacing between automatic nudges
	notReadyMost int           // the consecutive unreadable sweeps that escalate

	sentinelMu sync.Mutex // serializes read-modify-write of the #18675 sentinel recovery budget document
	// sentinelMem is the process-memory fallback for the sentinel budget when the Service has no Store
	// (storeless build). The published map is treated as immutable after publication: loadSentinelRecovery
	// copies it under the atomic pointer and mutateSentinelDoc builds a new map and publishes it via save, so a
	// lock-free sweep read cannot race an off-loop nudge worker's settlement write under `go test -race`
	// (#19627 ARK R10 P2, inline 4813936924). sentinelMu still serializes the load-mutate-save RMW.
	sentinelMem atomic.Pointer[sentinelRecoveryDoc]
	// sentinelInflight tracks tasks whose bounded nudge delivery (a stopped-agent resume can take minutes plus
	// compaction) is running on a worker goroutine, so a later 30 s sweep does not dispatch a duplicate attempt while
	// the first delivery is still out (#19627 ARK R6 P2). Guarded by sentinelInflightMu; sentinelWg drains the
	// workers (WaitInflight).
	sentinelInflightMu sync.Mutex
	sentinelInflight   map[string]struct{}
	sentinelWg         sync.WaitGroup
}

// New is the sentinel recovery on host, reading judged turns from turns and writing its budget through judging.
func New(turns *turns.Ledger, judging *roundbind.Judging, host Host) *Component {
	return &Component{host: host, turns: turns, judging: judging,
		gap: sentinelRecoveryGapDefault, notReadyMost: sentinelNotReadyMostDefault}
}

// MaxNudges is the nudge cap of a saved setting: the default when it was never set, else the value clamped to [1,3].
func MaxNudges(saved *int) int {
	if saved == nil {
		return sentinelRecoveryMaxNudgesDefault
	}
	return min(max(*saved, 1), 3)
}

// Enabled reports whether the bounded recovery is on. The setting is unset means on (like the transient retry switch);
// an explicit false disables the deterministic classification and the planner, restoring the historical model-judged
// supervisequeue.SigUnjudged behavior.
func (c *Component) Enabled(ctx context.Context) bool {
	enabled, _ := c.host.SentinelConfig(ctx)
	return enabled
}

// WaitInflight waits for the nudge deliveries under way. The shutdown drain sets the flag behind Host.Stopping first:
// passing through the in-flight lock here puts every dispatch on one side of the wait, either counted already or
// refused by that flag, so no Add can race the Wait (#19627 ARK R11 P3).
func (c *Component) WaitInflight() {
	c.sentinelInflightMu.Lock()
	c.sentinelInflightMu.Unlock()
	c.sentinelWg.Wait()
}

// A Sweep is one supervision tick's view of the recovery: the budget is one shared settings row, read once for all the
// tick's tasks.
type Sweep struct {
	c   *Component
	doc sentinelRecoveryDoc
}

// StartSweep reads the budget for one supervision tick.
func (c *Component) StartSweep(ctx context.Context) Sweep {
	return Sweep{c: c, doc: c.loadSentinelRecovery(ctx)}
}

// Plan sends task t's next bounded resume nudge or, at the cap, its one-time escalation, when the tick's budget has an
// episode for it. agents are its active Agents' sessions as listed in this tick; reachable says whether every machine
// hosting one of them answered its session list.
func (w Sweep) Plan(ctx context.Context, t todobook.Todo, agents []proto.Session, reachable bool, now time.Time) {
	w.c.maybeSentinelRecoveryDoc(ctx, t, agents, reachable, now, w.doc)
}

// Prune drops the episodes of tasks that are not in openIDs; nil openIDs drops none.
func (w Sweep) Prune(ctx context.Context, openIDs map[string]bool) {
	w.c.pruneSentinelRecovery(ctx, openIDs)
}
