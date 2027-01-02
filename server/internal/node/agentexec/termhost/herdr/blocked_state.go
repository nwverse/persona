package herdr

import (
	"maps"
	"slices"
)

// BlockedState is the connection-owned blocked named-session list and the remembered
// session-id -> named-session mappings.
//
// The caller serializes updates to the list and the remembered IDs. Names,
// IDs and Disk return copies that can be used after the owner releases its lock.
type BlockedState struct {
	names []string
	ids   map[string]string
}

// Empty reports whether no named session is blocked, without copying the list.
func (b *BlockedState) Empty() bool { return len(b.names) == 0 }

// Names returns a copy of the blocked named sessions.
func (b *BlockedState) Names() []string {
	return slices.Clone(b.names)
}

// Has reports whether name is currently blocked.
func (b *BlockedState) Has(name string) bool {
	return slices.Contains(b.names, name)
}

// SetNames replaces the list after the caller's pane/id recording step.
func (b *BlockedState) SetNames(names []string) {
	b.names = names
}

// ID returns the remembered named session for a session id ("" when unknown).
func (b *BlockedState) ID(sid string) string {
	return b.ids[sid]
}

// NoteID remembers a session-id -> named-session mapping and bounds the map.
func (b *BlockedState) NoteID(sid, sess string) (changed bool) {
	if sid == "" || sess == "" || b.ids[sid] == sess {
		return false
	}
	if b.ids == nil {
		b.ids = map[string]string{}
	}
	b.ids[sid] = sess
	TrimBlockedIDs(b.ids)
	return true
}

// IDs returns a copy of the remembered mappings.
func (b *BlockedState) IDs() map[string]string {
	if b.ids == nil {
		return map[string]string{}
	}
	return maps.Clone(b.ids)
}

// Load replaces both lists from a decoded disk record.
func (b *BlockedState) Load(blocked []string, ids map[string]string) {
	b.names = blocked
	b.ids = ids
}

// Disk returns the persisted shape with copied fields.
func (b *BlockedState) Disk() BlockedSessionsDisk {
	return BlockedSessionsDisk{
		Blocked:  slices.Clone(b.names),
		Sessions: b.IDs(),
	}
}
