package fleetinventory

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// DecodeSessionsListProbe decodes a node or manager sessions.list JSON reply into its
// sessions slice and incomplete flag. Any malformed payload returns valid=false so
// callers fail closed to unknown.
func DecodeSessionsListProbe(raw json.RawMessage) (sessions []proto.Session, incomplete, valid bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false, false
	}
	rawSessions, ok := fields["sessions"]
	if !ok {
		return nil, false, false
	}
	if rawIncomplete, has := fields["incomplete"]; has && len(rawIncomplete) > 0 && string(rawIncomplete) != "null" {
		if err := json.Unmarshal(rawIncomplete, &incomplete); err != nil {
			return nil, false, false
		}
	}
	if len(rawSessions) > 0 && string(rawSessions) != "null" {
		if err := json.Unmarshal(rawSessions, &sessions); err != nil {
			return nil, false, false
		}
	}
	return sessions, incomplete, true
}

// ParseSessionsListProbe decodes a node or manager sessions.list JSON reply for
// unlisted-session presence checks. It rejects empty or whitespace-only id with
// valid=false, reports whether id (or a prefix when matchPrefix is true) appears in
// the reply, whether the reply declared incomplete=true, and whether the payload
// parsed cleanly. Any malformed payload returns valid=false so callers fail closed.
func ParseSessionsListProbe(raw json.RawMessage, id string, matchPrefix bool) (listed, incomplete, valid bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, false, false
	}
	sessions, incomplete, valid := DecodeSessionsListProbe(raw)
	if !valid {
		return false, false, false
	}
	for _, row := range sessions {
		if proto.SessionNamesID(row, id) || (matchPrefix && strings.HasPrefix(row.SessionID, id)) {
			return true, incomplete, true
		}
	}
	return false, incomplete, true
}

// ProbeNodeSession probes a live node for session id using sessions.exists when
// tryExists is true, falling back to sessions.list on unknown-method errors.
// It returns:
//   - missing: true only when absence is authoritatively confirmed
//   - tripMachine: true when the node failed, timed out, or returned malformed data
//   - fallback / fallbackComplete / hasFallback: populated when the sessions.list
//     fallback succeeded so callers can reuse one full list per machine per pass.
func ProbeNodeSession(
	ctx context.Context,
	id string,
	matchPrefix bool,
	tryExists bool,
	call func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error),
	isUnknownMethod func(err error, method string) bool,
) (missing, tripMachine bool, fallback []proto.Session, fallbackComplete, hasFallback bool) {
	id = strings.TrimSpace(id)
	if id == "" || call == nil {
		return false, false, nil, false, false
	}
	if ctx.Err() != nil {
		return false, true, nil, false, false
	}
	if tryExists {
		params, _ := json.Marshal(map[string]string{"session_id": id})
		raw, err := call(ctx, devicewire.MethodSessionsExists, params)
		if err == nil {
			var answer struct {
				Exists *bool `json:"exists"`
			}
			if ctx.Err() != nil || json.Unmarshal(raw, &answer) != nil || answer.Exists == nil {
				return false, true, nil, false, false
			}
			if *answer.Exists {
				return false, false, nil, false, false
			}
			return true, false, nil, false, false
		}
		if isUnknownMethod == nil || !isUnknownMethod(err, devicewire.MethodSessionsExists) {
			return false, true, nil, false, false
		}
	}
	if ctx.Err() != nil {
		return false, true, nil, false, false
	}
	raw, err := call(ctx, assistantwire.DeviceSessionsList, json.RawMessage(`{}`))
	if err != nil || ctx.Err() != nil {
		return false, true, nil, false, false
	}
	sessions, incomplete, valid := DecodeSessionsListProbe(raw)
	if !valid {
		return false, true, nil, false, false
	}
	if incomplete {
		return false, false, sessions, false, true
	}
	for _, row := range sessions {
		if proto.SessionNamesID(row, id) || (matchPrefix && strings.HasPrefix(row.SessionID, id)) {
			return false, false, sessions, true, true
		}
	}
	return true, false, sessions, true, true
}

// MarshalSessionsListReply encodes a local sessions.list reply preserving row
// order for muted IDs and propagating incomplete=true whenever the underlying
// snapshot is incomplete.
func MarshalSessionsListReply(list []proto.Session, muted map[string]bool, complete bool) (json.RawMessage, error) {
	if list == nil {
		list = []proto.Session{}
	}
	mutedIDs := []string{}
	for _, sess := range list {
		if muted[sess.SessionID] {
			mutedIDs = append(mutedIDs, sess.SessionID)
		}
	}
	payload := map[string]any{
		"sessions": list,
		"muted":    mutedIDs,
	}
	if !complete {
		payload["incomplete"] = true
	}
	return json.Marshal(payload)
}
