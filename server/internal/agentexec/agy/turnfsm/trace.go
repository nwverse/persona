package turnfsm

import (
	"encoding/json"
	"os"
	"sync"
)

// Edge is one transition name, kept byte-for-byte aligned with the action names
// in tla/AgyTurnRecon.tla (the Python edge checker parses both and asserts the
// sets match).
type Edge string

const (
	EdgeEnqueue        Edge = "Enqueue"
	EdgeAdmitFresh     Edge = "AdmitFresh"
	EdgeSteer          Edge = "Steer"
	EdgeFgWork         Edge = "FgWork"
	EdgeFgAlign        Edge = "FgAlign"
	EdgeQuietElapse    Edge = "QuietElapse"
	EdgeTsSettle       Edge = "TsSettle"
	EdgeSkipPoll       Edge = "SkipPoll"
	EdgeGoApply        Edge = "GoApply"
	EdgeBgStart        Edge = "BgStart"
	EdgeBgFinish       Edge = "BgFinish"
	EdgeSendNowDeliver Edge = "SendNowDeliver"
	EdgeSendNowReject  Edge = "SendNowReject"
	EdgeRedeliver      Edge = "Redeliver"
	EdgeCrashTs        Edge = "CrashTs"
	EdgeRestartTs      Edge = "RestartTs"
	EdgeReconcileTs    Edge = "ReconcileTs"
	EdgeCrashGo        Edge = "CrashGo"
	EdgeRestartGo      Edge = "RestartGo"
	EdgeReconcileGo    Edge = "ReconcileGo"
)

// AllEdges is the canonical Go edge set. The checker compares it against the
// TLA Next unions to catch model/code drift.
func AllEdges() []Edge {
	return []Edge{
		EdgeEnqueue, EdgeAdmitFresh, EdgeSteer, EdgeFgWork, EdgeFgAlign,
		EdgeQuietElapse, EdgeTsSettle, EdgeSkipPoll, EdgeGoApply, EdgeBgStart,
		EdgeBgFinish, EdgeSendNowDeliver, EdgeSendNowReject, EdgeRedeliver,
		EdgeCrashTs, EdgeRestartTs, EdgeReconcileTs, EdgeCrashGo, EdgeRestartGo,
		EdgeReconcileGo,
	}
}

// TraceEvent is one JSONL edge record. Fields that do not apply to an edge are
// left zero; the checker interprets only the fields its rules need.
type TraceEvent struct {
	Seq int `json:"seq"`
	// Seed records the rapid seed that produced the event, when known.
	Seed int64 `json:"seed,omitempty"`
	Edge Edge  `json:"edge"`

	GenBefore    Round `json:"gen_before"`
	GenAfter     Round `json:"gen_after"`
	MarkerBefore Round `json:"marker_before"` // marker generation; 0 = none
	MarkerAfter  Round `json:"marker_after"`

	QueueLenBefore int `json:"queue_len_before"`
	QueueLenAfter  int `json:"queue_len_after"`

	AppliedBefore Round `json:"applied_before"`
	AppliedAfter  Round `json:"applied_after"`
	// CompletionGen is the durable completion record generation (TLA disk.comp.g).
	// It is zero on edges that do not write a completion; on TsSettle it equals
	// GenAfter. The checker enforces CGen <= round (I5).
	CompletionGen Round `json:"completion_gen,omitempty"`

	FG string `json:"fg,omitempty"`
	BG string `json:"bg,omitempty"`

	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// TraceRecorder appends JSONL trace events. It is default-off: NewEnvRecorder
// returns nil unless AGY_TRACE_OUT is set, and a nil *TraceRecorder's Record is
// a no-op, so production paths pay no IO and no allocation.
type TraceRecorder struct {
	mu   sync.Mutex
	file *os.File
	seq  int
	seed int64
}

// NewEnvRecorder opens AGY_TRACE_OUT for append. It returns nil when the
// variable is unset/empty so callers can hold a nil recorder safely.
func NewEnvRecorder() *TraceRecorder {
	path := os.Getenv("AGY_TRACE_OUT")
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil
	}
	return &TraceRecorder{file: f}
}

// SetSeed tags subsequent events with the rapid seed.
func (r *TraceRecorder) SetSeed(seed int64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seed = seed
}

// Record writes one event as a single JSON line. It is safe on a nil recorder.
func (r *TraceRecorder) Record(ev TraceEvent) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	ev.Seq = r.seq
	if ev.Seed == 0 {
		ev.Seed = r.seed
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = r.file.Write(b)
}

// Close flushes/closes the underlying file.
func (r *TraceRecorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.file.Close()
}
