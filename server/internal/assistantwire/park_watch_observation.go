package assistantwire

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ParkWatchObservation is the assistant-owned durable observation shape. It is distinct from the client projection.
type ParkWatchObservation struct {
	Baseline    string                              `json:"baseline,omitempty"`
	CheckedAt   time.Time                           `json:"checked_at,omitzero"`
	Result      proto.RoutineCheckResult            `json:"result"`
	Failure     *TodoWaitWatchFailure               `json:"failure,omitempty"`
	Failures    int                                 `json:"failures,omitempty"`
	FailureTold bool                                `json:"failure_told,omitempty"`
	Hit         bool                                `json:"hit,omitempty"`
}

// UnmarshalJSON also reads the old string error shape; only storage reads accept it.
func (o *ParkWatchObservation) UnmarshalJSON(data []byte) error {
	type stored ParkWatchObservation
	var next stored
	legacy := struct {
		*stored
		LegacyError string `json:"error"`
	}{stored: &next}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if next.Failure == nil && legacy.LegacyError != "" {
		next.Failure = &TodoWaitWatchFailure{Code: TodoWaitWatchFailureCodeExecutionFailed, Message: legacy.LegacyError}
	}
	*o = ParkWatchObservation(next)
	return nil
}

// Message returns the latest failure detail.
func (o ParkWatchObservation) Message() string {
	if o.Failure == nil {
		return ""
	}
	return o.Failure.Message
}
