package turnfsm

// Round is a monotonic admitted-input generation (the TLA `round`). Zero means
// no turn has been admitted yet.
type Round uint64

// Marker is the generation latch a background/foreground settle leaves behind.
// It is the Go projection of the TypeScript `bgSettledIndex` paired with the
// inputCount generation that owns it. The zero Marker is "no latch" (TLA NoM).
type Marker struct {
	// Step is the transcript step index the settle selected.
	Step int
	// Gen is the round the settle belonged to.
	Gen Round
}

// Active reports whether a settle latch is present.
func (m Marker) Active() bool { return m.Gen != 0 }

// RejectReason is the closed set of typed fence decisions. It doubles as the
// stable reason string emitted in traces and by the node refusal mapping.
type RejectReason string

const (
	// ReasonNone is the zero reason (decision accepted).
	ReasonNone RejectReason = ""
	// ReasonStaleGeneration rejects a completion/apply from an older round.
	ReasonStaleGeneration RejectReason = "stale_generation"
	// ReasonFutureGeneration rejects a completion/apply from a later round
	// than the kernel has admitted (M2 / I5).
	ReasonFutureGeneration RejectReason = "future_generation"
	// ReasonDuplicate is an idempotent replay of an already applied round.
	ReasonDuplicate RejectReason = "duplicate_apply"
)

// ApplyResult is the strongly typed outcome of applying a completion generation.
type ApplyResult struct {
	// Accepted is true when the apply moved state (or was an idempotent replay).
	Accepted bool
	// Duplicate is true when the same round was already applied.
	Duplicate bool
	// Reason is ReasonNone on success, otherwise the rejection family.
	Reason RejectReason
	// Applied is the generation now recorded as applied.
	Applied Round
}

// Completion is the durable `.persona-turn-completion` record projection
// (TLA disk.comp). Its generation must never be ahead of the admitted round.
type Completion struct {
	Step int
	Gen  Round
}

// TurnGeneration is the monotonic generation fence (I2/I3/I5).
//
// The critical invariant is that advancing the round (AdmitFresh/Steer) and
// invalidating the previous settle Marker happen in ONE method call: there is
// no observable intermediate state in which the round moved but the old marker
// survived. That atomic transition is the #35511 fix; a marker left behind is
// exactly the stale `bgSettledIndex` that blocks the next settle.
type TurnGeneration struct {
	current    Round
	marker     Marker
	completion Completion
	// floor remembers the previous marker step so the stale reply is not
	// reselected as the new cycle's cursor floor (lastBgReplyIndex).
	floor   int
	applied Round
}

// NewTurnGeneration starts at generation zero with no marker.
func NewTurnGeneration() *TurnGeneration { return &TurnGeneration{} }

// RestoreGeneration rebuilds the fence after a crash/reconcile. It is the
// recovery counterpart of Snapshot.
func RestoreGeneration(current, applied Round, marker Marker, completion Completion) *TurnGeneration {
	return &TurnGeneration{
		current: current, applied: applied, marker: marker, completion: completion,
		floor: marker.Step,
	}
}

// Current is the admitted generation.
func (g *TurnGeneration) Current() Round { return g.current }

// Marker is the current settle latch.
func (g *TurnGeneration) Marker() Marker { return g.marker }

// Completion is the last durable completion record.
func (g *TurnGeneration) Completion() Completion { return g.completion }

// Floor is the remembered old settle cursor.
func (g *TurnGeneration) Floor() int { return g.floor }

// Applied is the last generation the Go side applied exactly once.
func (g *TurnGeneration) Applied() Round { return g.applied }

// AdmitFresh admits the first/fresh head: it advances the round and clears any
// latch in the same transition (TLA AdmitFresh).
func (g *TurnGeneration) AdmitFresh() Round {
	g.current++
	g.marker = Marker{}
	return g.current
}

// Steer atomically advances to the next generation and invalidates the previous
// settle latch (TLA Steer under FIXED=TRUE / the production steerSent reset).
// The old marker step is retained as the cursor floor.
func (g *TurnGeneration) Steer() Round {
	if g.marker.Active() {
		g.floor = g.marker.Step
	}
	g.current++
	g.marker = Marker{}
	return g.current
}

// Settle records a completion for the CURRENT round. backgroundHeld mirrors the
// TLA `bg = "run"` branch: a background-held settle leaves a marker; a purely
// foreground settle clears it. The durable completion generation is always the
// current round; writing anything else is the M2 future-generation defect.
func (g *TurnGeneration) Settle(step int, backgroundHeld bool) Marker {
	g.completion = Completion{Step: step, Gen: g.current}
	if backgroundHeld {
		g.marker = Marker{Step: step, Gen: g.current}
	} else {
		g.marker = Marker{}
	}
	return g.marker
}

// ApplyRecorded applies the durable completion this kernel last wrote.
func (g *TurnGeneration) ApplyRecorded() ApplyResult {
	return g.Apply(g.completion.Gen)
}

// Apply completes a generation on the Go side exactly once (TLA GoApply).
//
// A generation older than current is stale and rejected; a generation newer
// than current is future and rejected (I5). Re-applying the current generation
// is an accepted idempotent duplicate and never moves state twice.
func (g *TurnGeneration) Apply(gen Round) ApplyResult {
	switch {
	case gen == 0:
		return ApplyResult{Accepted: false, Reason: ReasonStaleGeneration, Applied: g.applied}
	case gen > g.current:
		return ApplyResult{Accepted: false, Reason: ReasonFutureGeneration, Applied: g.applied}
	case gen < g.current:
		return ApplyResult{Accepted: false, Reason: ReasonStaleGeneration, Applied: g.applied}
	case g.applied == gen:
		return ApplyResult{Accepted: true, Duplicate: true, Reason: ReasonDuplicate, Applied: g.applied}
	default:
		g.applied = gen
		return ApplyResult{Accepted: true, Applied: g.applied}
	}
}

// FenceSafe reports the I3/I5 marker invariant for the current state: a present
// marker must belong to the current generation (never a stale or future one).
func (g *TurnGeneration) FenceSafe() bool {
	return !g.marker.Active() || g.marker.Gen == g.current
}
