package routinecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

var errInvalidWatchResult = parkwatch.ErrInvalidResult

// ErrWatchUnavailable reports that the computer cannot run this observation.
var ErrWatchUnavailable = parkwatch.ErrUnavailable

// RequireWatchCapabilities checks the features needed by the condition before calling the node.
func RequireWatchCapabilities(w *db.ParkWatchCondition, devices any) error {
	nodes, announced := devices.(interface {
		NodeAnnounced(id, capability string) bool
	})
	if !announced || !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatch) {
		return ErrWatchUnavailable
	}
	if (w.Trigger == "match_any" || w.Trigger == "match_regex") && !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchPatterns) {
		return fmt.Errorf("%w: upgrade the node for %s", ErrWatchUnavailable, w.Trigger)
	}
	if strings.Contains(w.Command, ">") && !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchSinkRedirects) {
		return fmt.Errorf("%w: upgrade the node for watch output redirection", ErrWatchUnavailable)
	}
	return nil
}

// RunWatch sends one bounded observation request to the selected node.
func RunWatch(ctx context.Context, w *db.ParkWatchCondition, call func(context.Context, string, string, any, any) error) (proto.RoutineCheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(w.Timeout+3)*time.Second)
	defer cancel()
	var result proto.RoutineCheckResult
	err := call(ctx, w.Machine, proto.MethodWatchCheck, proto.RoutineCheckParams{Command: w.Command, Timeout: w.Timeout, Match: w.Match, MatchAny: w.MatchAny, MatchRegex: w.MatchRegex}, &result)
	return result, err
}

// WatchPermission binds approval to one exact command and computer.
type WatchPermission struct {
	WhyOwner  string `json:"why_owner,omitempty"`
	Machine   string `json:"machine"`
	Command   string `json:"command"`
	Scope     string `json:"scope,omitempty"`
	Requester string `json:"requester,omitempty"`
	Reviewer  string `json:"reviewer,omitempty"`
	TodoID    string `json:"todo_id,omitempty"`
}

const (
	WatchScopeReviewer = "reviewer"
	WatchScopeOwner    = "owner"
)

// ReviewerAllowed recognizes a current internal approval of a read-only query.
func (p WatchPermission) ReviewerAllowed(ix proto.Interaction, r proto.Resolution) bool {
	return r.AnsweredBy == proto.AnsweredByAssistant && r.Allow != nil && *r.Allow && !r.Late && !r.Dismiss && !r.Cancel &&
		!ix.DecisionClass.Valid() && p.Scope == WatchScopeReviewer && p.Reviewer != "" &&
		p.Requester == ix.SessionID && p.Reviewer != p.Requester
}

// ValidateWatch checks the condition and fills in default timing.
func ValidateWatch(w *db.ParkWatchCondition) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	risk, interval, timeout, err := parkwatch.ValidateNewMatch(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ValidateStoredWatch preserves the literal match semantics of existing watches.
func ValidateStoredWatch(w *db.ParkWatchCondition) error {
	risk, interval, timeout, err := parkwatch.Validate(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ObserveWatch evaluates only a successful execution. The first changed result establishes the baseline.
func ObserveWatch(w db.ParkWatchCondition, prev db.ParkWatchObservation, result proto.RoutineCheckResult, runErr error, now time.Time) db.ParkWatchObservation {
	v := parkwatch.Observe(w.Trigger, w.ExitCode, prev.Baseline, result, runErr)
	next := prev
	next.CheckedAt, next.Result, next.Hit = now, result, v.Hit()
	if v.FailureCode() != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: v.FailureCode(), Message: v.FailureMessage()}
		next.Failures++
		return next
	}
	next.Failure, next.Failures, next.FailureTold = nil, 0, false
	if v.Baseline() != "" {
		next.Baseline = v.Baseline()
	}
	return next
}
