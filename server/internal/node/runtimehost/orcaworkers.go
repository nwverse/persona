package runtimehost

import "maps"

// setOrcaChats keeps the Orca chats the bridge lists (Orca session id → Persona session id) for the session list, and
// has the list pushed again when they changed: a worker an Orca chat dispatched folds under that chat's row.
func (rh *Host) setOrcaChats(chats map[string]string) {
	if len(chats) == 0 {
		chats = nil
	}
	var next *map[string]string
	if chats != nil {
		snapshot := maps.Clone(chats)
		next = &snapshot
	}
	if old := rh.orcaChats.Swap(next); old == next || old != nil && next != nil && maps.Equal(*old, *next) {
		return
	}
	if n := rh.current(); n != nil {
		n.lists.NotifySessionsSoon()
	}
	if next == nil {
		rh.tellOrcaBots() // the bridge is gone: no bot's row names a session until it lists them again
	}
}

// OrcaChatSessions are the Orca chats the bridge lists now, Orca session id → Persona session id; nil without an Orca
// bridge. The map is never changed once published.
func (rh *Host) OrcaChatSessions() map[string]string {
	if rh == nil {
		return nil
	}
	if m := rh.orcaChats.Load(); m != nil {
		return maps.Clone(*m)
	}
	return nil
}
