package sessioncache

import "github.com/nwverse/persona/server/internal/proto"

// ArchivedIndex maps each session ID to its first position in list, matching
// sequential lookup order when an ID appears more than once.
func ArchivedIndex(list []proto.Session) map[string]int {
	at := make(map[string]int, len(list))
	for i := range list {
		if _, ok := at[list[i].SessionID]; !ok {
			at[list[i].SessionID] = i
		}
	}
	return at
}

// RawsByID indexes raw encoded session bytes by session ID for a matching list.
// Duplicate IDs map to "" so they are always re-encoded from the decoded struct.
func RawsByID(list []proto.Session, raws []string) map[string]string {
	if len(raws) != len(list) || len(list) == 0 {
		return nil
	}
	byID := make(map[string]string, len(list))
	for i, raw := range raws {
		id := list[i].SessionID
		if _, twice := byID[id]; twice {
			raw = "" // named twice, which no manager does: encoded every time
		}
		byID[id] = raw
	}
	return byID
}

// MergeIncompleteArchived merges an incomplete fleet.archived snapshot into the
// previously known archived rows for the same manager without evicting unlisted
// archived sessions. Incoming rows always win for their session IDs.
func MergeIncompleteArchived(incoming, existing []proto.Session) []proto.Session {
	if len(existing) == 0 {
		return incoming
	}
	seen := make(map[string]struct{}, len(incoming))
	for i := range incoming {
		if id := incoming[i].SessionID; id != "" {
			seen[id] = struct{}{}
		}
	}
	var retained []proto.Session
	for i := range existing {
		id := existing[i].SessionID
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		retained = append(retained, existing[i])
	}
	if len(retained) == 0 {
		return incoming
	}
	merged := make([]proto.Session, 0, len(incoming)+len(retained))
	merged = append(merged, incoming...)
	return append(merged, retained...)
}

// MergeIncompleteMachineLists merges an incomplete fleet.sessions snapshot into
// the hub's existing live and archived lists without evicting previously known
// sessions absent from the partial snapshot. Incoming rows always win for their
// session IDs, any restored or deleted incoming row is removed from preserved
// archived rows, and previously known live rows already archived or tombstoned
// are not resurrected. When any existing row is retained, raws is cleared so
// retained rows encode freshly from their current state (such as unknown).
func MergeIncompleteMachineLists(
	incoming []proto.Session,
	raws []string,
	existing []proto.Session,
	archived []proto.Session,
	archivedAt map[string]int,
) ([]proto.Session, []string, []proto.Session, map[string]int) {
	seen := make(map[string]struct{}, len(incoming))
	var unarchive map[string]struct{}
	for i := range incoming {
		id := incoming[i].SessionID
		if id == "" {
			continue
		}
		seen[id] = struct{}{}
		if len(archivedAt) > 0 && (!incoming[i].Archived || incoming[i].IsDeleted()) {
			if _, wasArchived := archivedAt[id]; wasArchived {
				if unarchive == nil {
					unarchive = make(map[string]struct{})
				}
				unarchive[id] = struct{}{}
			}
		}
	}
	if len(unarchive) > 0 {
		nextArchived := make([]proto.Session, 0, len(archived))
		for i := range archived {
			if _, drop := unarchive[archived[i].SessionID]; !drop {
				nextArchived = append(nextArchived, archived[i])
			}
		}
		archived = nextArchived
		archivedAt = ArchivedIndex(archived)
	}
	var retained []proto.Session
	for i := range existing {
		id := existing[i].SessionID
		if id == "" || existing[i].IsDeleted() {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		if _, isArchived := archivedAt[id]; isArchived {
			continue
		}
		seen[id] = struct{}{}
		retained = append(retained, existing[i])
	}
	if len(retained) == 0 {
		return incoming, raws, archived, archivedAt
	}
	merged := make([]proto.Session, 0, len(incoming)+len(retained))
	merged = append(merged, incoming...)
	merged = append(merged, retained...)
	return merged, nil, archived, archivedAt
}
