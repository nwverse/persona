package dispatchwait

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrRejected marks a request that fails admission: unknown condition kind, missing identity or a revision the
// store does not accept. Callers must fall back to the legacy dispatch path rather than park the task.
var ErrRejected = errors.New("dispatchwait: condition wait rejected")

// ErrConflict marks a durable record whose state or revision does not allow the requested transition. It is a
// normal racing outcome, not a fault: the caller re-reads and recomputes.
var ErrConflict = errors.New("dispatchwait: wait record conflicts with current state")

// Condition kinds the hub may register. They are the whitelist the contract requires: every one names a trusted
// adapter that can read the condition, and nothing here accepts a shell command or arbitrary URL.
const (
	KindPR         = "pr"
	KindCI         = "ci"
	KindDeploy     = "deploy"
	KindBatch      = "batch"
	KindBackground = "background_task"
)

// Triggers decide how an observation compares to the registration baseline.
const (
	TriggerChanged = "changed"
	TriggerMatch   = "match"
)

// Outcomes are the terminal record states. Only OutcomeHit/OutcomeResumed carry a wake; timeout, cancel and
// supersede never wake the worker.
const (
	OutcomeOpen       = ""
	OutcomeHit        = "hit"
	OutcomeTimeout    = "timeout"
	OutcomeCancelled  = "cancelled"
	OutcomeSuperseded = "superseded"
)

// Condition is the trusted reference to one external condition. Reference is an opaque, adapter-owned identifier
// (for example a PR number, CI run id, deploy slot or background task id); the package never interprets it as a
// command or URL.
type Condition struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
	Trigger   string `json:"trigger"`
	// Target is the literal value match requires; ignored for changed.
	Target string `json:"target,omitempty"`
}

// RegisterRequest is the contract boundary the hub assembly passes to Register. All version strings are opaque
// and echoed verbatim; the package only compares them.
type RegisterRequest struct {
	TodoID         string    `json:"todo_id"`
	Revision       string    `json:"revision"`
	ActionKey      string    `json:"action_key"`
	AttemptID      string    `json:"attempt_id,omitempty"`
	Generation     int       `json:"generation"`
	Condition      Condition `json:"condition"`
	BaselineCursor string    `json:"baseline_cursor,omitempty"`
	// BaselineValue is the trusted value observed at registration time (empty when the hub has no value yet).
	// The catch-up read compares against it, so a completion that landed before registration is still caught.
	BaselineValue string    `json:"baseline_value,omitempty"`
	Deadline      time.Time `json:"deadline"`
	Now           time.Time `json:"-"`
}

// Observation is one trusted read of a condition. Cursor is the source's replay position; Value is the current
// comparable state (for match it is compared literally with Target).
type Observation struct {
	Condition Condition `json:"condition"`
	Cursor    string    `json:"cursor,omitempty"`
	Value     string    `json:"value"`
	// Changed reports the adapter's own changed judgement when available; the state machine recomputes from
	// BaselineValue so a caller cannot forge a wake by setting this flag.
	Changed bool `json:"changed,omitempty"`
	// ReadAt is when the observation was taken.
	ReadAt time.Time `json:"read_at"`
}

// Event is a callback, completion notification or sweep check delivered to Resume. SourceEventID is the stable
// identity of the external event used for idempotent consumption.
type Event struct {
	TodoID        string      `json:"todo_id"`
	WaitID        string      `json:"wait_id,omitempty"`
	Key           string      `json:"key,omitempty"`
	Revision      string      `json:"revision,omitempty"`
	ActionKey     string      `json:"action_key,omitempty"`
	Generation    int         `json:"generation"`
	SourceEventID string      `json:"source_event_id,omitempty"`
	Observation   Observation `json:"observation"`
	Now           time.Time   `json:"-"`
}

// Wake is the single authorization to resume a worker. The hub executes it (deliver the wake message or resume the
// session); the package never touches a session. WakeEventID is stable across retries of the same transition.
type Wake struct {
	Key     string    `json:"key"`
	WaitID  string    `json:"wait_id"`
	EventID string    `json:"event_id"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
}

// Guidance codes the hub renders and localizes. They are stable machine codes, not user-facing prose.
const (
	CodeWaiting         = "waiting"
	CodeAlreadyWaiting  = "already_waiting"
	CodeSatisfied       = "satisfied"
	CodeRejected        = "rejected"
	CodeStaleGeneration = "stale_generation"
	CodeStaleRevision   = "stale_revision"
)

// RegisterResult is the outcome of an atomic registration attempt.
type RegisterResult struct {
	WaitID     string `json:"wait_id"`
	Key        string `json:"key"`
	Generation int    `json:"generation"`
	// State is waiting, already_waiting, satisfied or rejected.
	State string `json:"state"`
	// Code is the stable guidance code.
	Code string `json:"code"`
	// Wake is set exactly when this call authorizes the one resume; nil otherwise.
	Wake   *Wake   `json:"wake,omitempty"`
	Record *Record `json:"record,omitempty"`
}

// ResumeResult reports whether this call produced the single wake.
type ResumeResult struct {
	WaitID    string `json:"wait_id"`
	Key       string `json:"key"`
	Woke      bool   `json:"woke"`
	Outcome   string `json:"outcome"`
	EventID   string `json:"event_id,omitempty"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

// Record is the durable wait state. The hub store persists it atomically; the package owns every transition.
type Record struct {
	WaitID         string    `json:"wait_id"`
	Key            string    `json:"key"`
	TodoID         string    `json:"todo_id"`
	Revision       string    `json:"revision"`
	ActionKey      string    `json:"action_key"`
	AttemptID      string    `json:"attempt_id,omitempty"`
	Generation     int       `json:"generation"`
	Condition      Condition `json:"condition"`
	BaselineCursor string    `json:"baseline_cursor,omitempty"`
	BaselineValue  string    `json:"baseline_value,omitempty"`
	Cursor         string    `json:"cursor,omitempty"`
	Deadline       time.Time `json:"deadline"`
	Outcome        string    `json:"outcome"`
	WakeEventID    string    `json:"wake_event_id,omitempty"`
	WakeAt         time.Time `json:"wake_at,omitempty"`
	RegisteredAt   time.Time `json:"registered_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// LastFault records the latest trusted-read observation fault. It is health evidence only and never changes
	// the outcome: an unavailable source must not be judged as condition failure.
	LastFault string `json:"last_fault,omitempty"`
	// ConsumedEvents records source event ids already applied, bounded by the store; the state machine itself
	// fences duplicates through WakeEventID and the outcome transition.
	ConsumedEvents []string `json:"consumed_events,omitempty"`
}

// KeyMaterial is the stable identity input. The key must survive restart and replay unchanged.
type KeyMaterial struct {
	TodoID     string
	Revision   string
	ActionKey  string
	Generation int
	Condition  Condition
	Baseline   string
}

// Key derives the deterministic wait key per the contract: task, revision, action key, generation, trusted
// condition reference and baseline. Two registrations of the same logical wait collide; a changed generation or
// condition is a new wait.
func Key(m KeyMaterial) string {
	raw, _ := json.Marshal(struct {
		TodoID     string `json:"todo_id"`
		Revision   string `json:"revision"`
		ActionKey  string `json:"action_key"`
		Generation int    `json:"generation"`
		Kind       string `json:"kind"`
		Reference  string `json:"reference"`
		Trigger    string `json:"trigger"`
		Target     string `json:"target"`
		Baseline   string `json:"baseline"`
	}{m.TodoID, m.Revision, m.ActionKey, m.Generation, m.Condition.Kind, m.Condition.Reference,
		m.Condition.Trigger, m.Condition.Target, m.Baseline})
	sum := sha256.Sum256(raw)
	return "dw1_" + hex.EncodeToString(sum[:16])
}

// WaitID returns the per-registration identity: key plus generation is already in the key, and the id carries the
// same stable digest so stores can key rows without a separate sequence.
func WaitID(m KeyMaterial) string { return Key(m) }

// ValidateRequest checks admission shape and the whitelist. It never inspects credentials or commands.
func ValidateRequest(r RegisterRequest) error {
	if strings.TrimSpace(r.TodoID) == "" {
		return fmt.Errorf("%w: todo_id is required", ErrRejected)
	}
	if strings.TrimSpace(r.Revision) == "" {
		return fmt.Errorf("%w: revision is required", ErrRejected)
	}
	if strings.TrimSpace(r.ActionKey) == "" {
		return fmt.Errorf("%w: action_key is required", ErrRejected)
	}
	if r.Generation < 0 {
		return fmt.Errorf("%w: generation must be nonnegative", ErrRejected)
	}
	if err := ValidateCondition(r.Condition); err != nil {
		return err
	}
	if r.Deadline.IsZero() {
		return fmt.Errorf("%w: deadline is required", ErrRejected)
	}
	return nil
}

// ValidateCondition enforces the trusted-condition whitelist and trigger shape.
func ValidateCondition(c Condition) error {
	switch c.Kind {
	case KindPR, KindCI, KindDeploy, KindBatch, KindBackground:
	default:
		return fmt.Errorf("%w: condition kind %q is not in the trusted whitelist", ErrRejected, c.Kind)
	}
	if strings.TrimSpace(c.Reference) == "" || len(c.Reference) > 512 {
		return fmt.Errorf("%w: condition reference is required and bounded to 512 bytes", ErrRejected)
	}
	switch c.Trigger {
	case TriggerChanged:
		return nil
	case TriggerMatch:
		if c.Target == "" || len(c.Target) > 2048 {
			return fmt.Errorf("%w: match requires a nonempty target of at most 2048 bytes", ErrRejected)
		}
		return nil
	default:
		return fmt.Errorf("%w: trigger must be changed or match", ErrRejected)
	}
}

// Evaluate reports whether an observation satisfies the condition against the stored baseline.
// For changed, any difference from BaselineValue (or the adapter cursor advancing with a non-empty value when no
// baseline value exists) counts; for match, the value contains/equals the target according to the literal rule.
// Match is a literal substring, matching the hub watch semantics; callers needing regex must use a trusted adapter
// that already evaluates it and reports the boolean value.
func Evaluate(c Condition, baseline string, obs Observation) bool {
	switch c.Trigger {
	case TriggerMatch:
		return strings.Contains(obs.Value, c.Target)
	case TriggerChanged:
		if baseline == "" {
			// No baseline value: the first read establishes it and cannot itself prove a change unless the
			// adapter reports an explicit cursor advance beyond the registration cursor.
			return obs.Changed && obs.Cursor != ""
		}
		return obs.Value != baseline
	default:
		return false
	}
}

// Terminal reports whether outcome ends the wait without a wake.
func Terminal(outcome string) bool {
	switch outcome {
	case OutcomeTimeout, OutcomeCancelled, OutcomeSuperseded:
		return true
	}
	return false
}

// Wakes reports whether outcome is a wake-producing terminal state.
func Wakes(outcome string) bool { return outcome == OutcomeHit }
