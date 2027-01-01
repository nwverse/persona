package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionPresence distinguishes a cached live row from an authoritatively confirmed
// absence and an uncertain state (stale/unlisted connection, node probe failure, or
// live node contradicting a lagging hub cache), as the facts it learned rather than a
// numbered state. Neither fact, the zero value, is unknown.
type sessionPresence struct {
	listed bool // a live row for the session
	absent bool // the session is confirmed gone
}

var (
	sessionPresencePresent = sessionPresence{listed: true}
	sessionPresenceMissing = sessionPresence{absent: true}
	sessionPresenceUnknown = sessionPresence{}
)

// errAgentStateUnknown marks lookup and continuation errors where a session's presence
// could not be confirmed absent. Callers must never restart, replace, close, or declare
// an Agent gone when errors.Is(err, errAgentStateUnknown) is true.
var errAgentStateUnknown = errors.New("agent state unknown")

type agentStateUnknownError struct {
	msg   *i18n.Message
	cause error
}

func (e agentStateUnknownError) Error() string           { return e.msg.Error() }
func (e agentStateUnknownError) Text(l i18n.Lang) string { return e.msg.Text(l) }
func (e agentStateUnknownError) Unwrap() []error {
	if e.cause != nil {
		return []error{errAgentStateUnknown, e.cause}
	}
	return []error{errAgentStateUnknown}
}

func agentStateUnknownErr(machine, id string) error {
	return agentStateUnknownError{
		msg: i18n.ErrEnglish("assistant-tools.agent_state_unknown", i18n.Args{
			"machine": machine,
			"id":      id,
		}).(*i18n.Message),
	}
}

func agentListUnavailableErr(machine, id string, cause error) error {
	return agentStateUnknownError{
		msg: i18n.ErrEnglish("assistant-tools.agent_list_unavailable", i18n.Args{
			"machine": machine,
			"id":      id,
			"error":   cause.Error(),
		}).(*i18n.Message),
		cause: cause,
	}
}

func continuesAgentStateUnknownErr(key, todoID, machine, id string, cause error) error {
	wrapped := agentStateUnknownError{
		msg: i18n.ErrEnglish(key, i18n.Args{
			"todo":    todoID,
			"machine": machine,
			"id":      id,
		}).(*i18n.Message),
		cause: cause,
	}
	return handoffBlockerError{
		code: "agent_state_unknown",
		msg:  wrapped.Error(),
		err:  wrapped,
	}
}

// currentConnectionListed reports whether machine's active node connection has
// reported a session list outside reconnect/reload/warm grace. When no local
// Devices registry is attached (remote hub / fake tests), it returns true so
// callers proceed to the live node probe.
func (s *Service) currentConnectionListed(machine string) bool {
	physical := s.logicalHistory().PhysicalDevices()
	if physical == nil {
		return true
	}
	if live, ok := physical.(logicalhistory.CurrentConnectionListState); ok {
		return live.CurrentConnectionListed(machine)
	}
	sum, known := physical.Summary(machine)
	if !known || !sum.Online {
		return false
	}
	shown, ok := physical.Shown(machine)
	return ok && shown.Listed && shown.Until.IsZero()
}

// probeUnlistedSession verifies whether a session absent from the hub's cached
// list is genuinely absent on machine. It returns sessionConfirmedMissing only
// when the current connection has reported a session list AND the live node
// explicitly confirms absence (via sessions.exists, or sessions.list fallback on
// older nodes). Any live hit, unlisted connection, offline node, timeout, or RPC
// failure returns sessionStateUnknown.
func (s *Service) probeUnlistedSession(ctx context.Context, machine, id string, matchPrefix bool) sessionPresence {
	p, _, _, _, _ := s.probeUnlistedSessionOutcome(ctx, machine, id, matchPrefix, 0)
	return p
}

func (s *Service) probeUnlistedSessionOutcome(ctx context.Context, machine, id string, matchPrefix bool, maxBudget time.Duration) (sessionPresence, bool, []proto.Session, bool, bool) {
	id = strings.TrimSpace(id)
	if machine == "" || id == "" {
		return sessionPresenceUnknown, false, nil, false, false
	}
	physical := s.logicalHistory().PhysicalDevices()
	if physical != nil && !logicalhistory.PhysicalSessionUnlisted(physical, machine, id) {
		return sessionPresenceUnknown, false, nil, false, false
	}
	// Never decide absence from the display cache alone: Shown.Listed can hold a
	// retained pre-reconnect snapshot or lag behind a slow list push. Probe the
	// live node authoritatively within logicalhistory.PhysicalSessionProbeBudget (8s).
	budget := logicalhistory.PhysicalSessionProbeBudget
	if maxBudget > 0 && maxBudget < budget {
		budget = maxBudget
	}
	probeCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if probeCtx.Err() != nil {
		return sessionPresenceUnknown, false, nil, false, false
	}
	// Prefer the non-blocking sessions.exists probe. When physical Devices is
	// attached, check node capability announcement (matching physicalSessionMissing);
	// otherwise (remote hub / fake hub) attempt sessions.exists first and fall back
	// to sessions.list on unknown method.
	tryExists := physical == nil
	if physical != nil {
		if nodes, ok := physical.(nodeAnnouncer); ok && nodes.NodeAnnounced(machine, nodeproto.SessionExists) {
			tryExists = true
		}
	}
	// A node without session_exists_v1 (or one answering unknown method despite its
	// announcement) keeps the full sessions.list fallback.
	call := func(callCtx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if physical != nil {
			return physical.CallNode(callCtx, machine, method, params)
		}
		var raw json.RawMessage
		err := s.call(context.WithValue(callCtx, logicalSourceKey{}, true), machine, method, params, &raw)
		return raw, err
	}
	missing, trip, fb, fbComplete, hasFB := fleetinventory.ProbeNodeSession(probeCtx, id, matchPrefix, tryExists, call, archiveread.IsUnknownNodeMethod)
	if missing {
		return sessionPresenceMissing, trip, fb, fbComplete, hasFB
	}
	return sessionPresenceUnknown, trip, fb, fbComplete, hasFB
}
