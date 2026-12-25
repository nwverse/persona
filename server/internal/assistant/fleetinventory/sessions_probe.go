package fleetinventory

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ParseSessionsListProbe decodes a node or manager sessions.list JSON reply for
// unlisted-session presence checks. It reports whether id (or a prefix when
// matchPrefix is true) appears in the reply, whether the reply declared
// incomplete=true, and whether the payload parsed cleanly. Any malformed
// payload returns valid=false so callers fail closed to unknown.
func ParseSessionsListProbe(raw json.RawMessage, id string, matchPrefix bool) (listed, incomplete, valid bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, false, false
	}
	rawSessions, ok := fields["sessions"]
	if !ok {
		return false, false, false
	}
	if rawIncomplete, has := fields["incomplete"]; has && len(rawIncomplete) > 0 && string(rawIncomplete) != "null" {
		if err := json.Unmarshal(rawIncomplete, &incomplete); err != nil {
			return false, false, false
		}
	}
	var sessions []proto.Session
	if len(rawSessions) > 0 && string(rawSessions) != "null" {
		if err := json.Unmarshal(rawSessions, &sessions); err != nil {
			return false, false, false
		}
	}
	for _, row := range sessions {
		if proto.SessionNamesID(row, id) || (matchPrefix && strings.HasPrefix(row.SessionID, id)) {
			return true, incomplete, true
		}
	}
	return false, incomplete, true
}

// MarshalSessionsListReply encodes a local sessions.list reply preserving row
// order for muted IDs and propagating incomplete=true whenever the underlying
// snapshot is incomplete.
func MarshalSessionsListReply(list []proto.Session, muted map[string]bool, complete bool) (json.RawMessage, error) {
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
