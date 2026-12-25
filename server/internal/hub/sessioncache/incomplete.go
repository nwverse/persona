package sessioncache

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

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

// MergeIncompleteMetadata carries forward muted session IDs and space-order
// entries belonging to rows retained across an incomplete fleet.sessions merge,
// while applying incoming metadata for every row present in incoming.
func MergeIncompleteMetadata(
	incoming, kept []proto.Session,
	incomingMuted, prevMuted []string,
	incomingSpaces, prevSpaces []assistantwire.FleetSpace,
) ([]string, []assistantwire.FleetSpace) {
	if len(prevMuted) == 0 && len(prevSpaces) == 0 {
		return incomingMuted, incomingSpaces
	}
	incomingIDs := make(map[string]struct{}, len(incoming))
	for i := range incoming {
		if id := incoming[i].SessionID; id != "" {
			incomingIDs[id] = struct{}{}
		}
	}
	var retainedIDs map[string]struct{}
	var retainedGroups map[string]struct{}
	for i := range kept {
		row := &kept[i]
		id := row.SessionID
		if id == "" || row.IsDeleted() {
			continue
		}
		if _, ok := incomingIDs[id]; ok {
			continue
		}
		if retainedIDs == nil {
			retainedIDs = make(map[string]struct{})
		}
		retainedIDs[id] = struct{}{}
		if !row.Assistant && !row.Archived && !row.HiddenByDirectory() && row.State != proto.StateOffline {
			if retainedGroups == nil {
				retainedGroups = make(map[string]struct{})
			}
			retainedGroups[cmp.Or(row.SpaceID, row.WorkspaceID)] = struct{}{}
		}
	}
	return mergeIncompleteMuted(incomingMuted, prevMuted, retainedIDs),
		mergeIncompleteSpaces(incomingSpaces, prevSpaces, retainedGroups)
}

func mergeIncompleteMuted(incomingMuted, prevMuted []string, retainedIDs map[string]struct{}) []string {
	if len(prevMuted) == 0 || len(retainedIDs) == 0 {
		return incomingMuted
	}
	seen := make(map[string]struct{}, len(incomingMuted))
	for _, id := range incomingMuted {
		seen[id] = struct{}{}
	}
	var carried []string
	for _, id := range prevMuted {
		if _, retained := retainedIDs[id]; !retained {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		carried = append(carried, id)
	}
	if len(carried) == 0 {
		return incomingMuted
	}
	merged := make([]string, 0, len(incomingMuted)+len(carried))
	merged = append(merged, incomingMuted...)
	return append(merged, carried...)
}

func mergeIncompleteSpaces(incomingSpaces, prevSpaces []assistantwire.FleetSpace, retainedGroups map[string]struct{}) []assistantwire.FleetSpace {
	if len(prevSpaces) == 0 || len(retainedGroups) == 0 {
		return incomingSpaces
	}
	seen := make(map[string]struct{}, len(incomingSpaces))
	for _, sp := range incomingSpaces {
		seen[sp.Group] = struct{}{}
	}
	var carried []assistantwire.FleetSpace
	for _, sp := range prevSpaces {
		if _, retained := retainedGroups[sp.Group]; !retained {
			continue
		}
		if _, dup := seen[sp.Group]; dup {
			continue
		}
		seen[sp.Group] = struct{}{}
		carried = append(carried, sp)
	}
	if len(carried) == 0 {
		return incomingSpaces
	}
	merged := make([]assistantwire.FleetSpace, 0, len(incomingSpaces)+len(carried))
	merged = append(merged, incomingSpaces...)
	merged = append(merged, carried...)
	slices.SortFunc(merged, func(a, b assistantwire.FleetSpace) int {
		return cmp.Or(strings.Compare(a.Key, b.Key), strings.Compare(a.Group, b.Group))
	})
	return merged
}

// KeepFleetMetadata updates a machine's reported muted sessions and space order,
// carrying forward metadata for rows retained across an incomplete merge, and
// reports whether the machine's space order changed.
func KeepFleetMetadata(
	mutedByMachine map[string][]string,
	spacesByMachine map[string][]assistantwire.FleetSpace,
	machine string,
	incoming, kept []proto.Session,
	muted []string,
	spaces []assistantwire.FleetSpace,
	incomplete bool,
) (map[string][]string, map[string][]assistantwire.FleetSpace, bool) {
	if incomplete {
		muted, spaces = MergeIncompleteMetadata(incoming, kept, muted, mutedByMachine[machine], spaces, spacesByMachine[machine])
	}
	changed := !slices.Equal(spacesByMachine[machine], spaces)
	if mutedByMachine == nil {
		mutedByMachine = map[string][]string{}
	}
	if spacesByMachine == nil {
		spacesByMachine = map[string][]assistantwire.FleetSpace{}
	}
	mutedByMachine[machine] = muted
	spacesByMachine[machine] = spaces
	return mutedByMachine, spacesByMachine, changed
}
