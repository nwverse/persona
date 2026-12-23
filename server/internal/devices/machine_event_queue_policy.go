package devices

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only consecutive snapshots from the same connection can share a slot.
// In particular, dirs accumulate, net.exposed can revoke tunnels, and usage
// and live_rate can be incremental.
func (prev queuedMachineEvent) replaceableBy(next queuedMachineEvent) bool {
	if prev.event != next.event || prev.peer != next.peer || prev.mgrEpoch != next.mgrEpoch {
		return false
	}
	switch next.event {
	case "sessions.changed":
		return replaceableSessionList(prev.params, next.params)
	case proto.EventEnginesChanged:
		var p proto.EnginesChanged
		return json.Unmarshal(next.params, &p) == nil && len(p.Engines) != 0
	case "claude.plugin":
		var p proto.ClaudePlugin
		return json.Unmarshal(next.params, &p) == nil && p.State != ""
	}
	return false
}

// The assistant derives turn edges from successive lists. Only let display
// and progress fields change. Keep membership, status, queued input, errors,
// and even unknown fields as barriers. Skip decoding unchanged rows.
func replaceableSessionList(before, after []byte) bool {
	meta, old, ok := proto.ScanSessionList(before)
	if !ok || len(meta) != 2 {
		return false
	}
	meta, rows, ok := proto.ScanSessionList(after)
	if !ok || len(meta) != 2 || len(rows) != len(old) {
		return false
	}
	type progress struct {
		Title      string         `json:"title"`
		Rev        int64          `json:"rev"`
		LastText   string         `json:"last_text"`
		UpdatedAt  string         `json:"updated_at"`
		ActivityAt string         `json:"activity_at"`
		Other      jsontext.Value `json:",inline"`
	}
	for i, row := range rows {
		if bytes.Equal(old[i], row) {
			continue
		}
		var a, b progress
		if jsonv2.Unmarshal(old[i], &a) != nil || jsonv2.Unmarshal(row, &b) != nil || !bytes.Equal(a.Other, b.Other) {
			return false
		}
	}
	return true
}

func (ev queuedMachineEvent) fullList() bool {
	if ev.event != "sessions.changed" || ev.resync {
		return false
	}
	meta, _, ok := proto.ScanSessionList(ev.params)
	return ok && len(meta) == 2
}

// At the depth limit only remove a whole list if a following patch can
// carry the gap and request resync. Other events have no replay guarantee.
func eventQueueOverflowVictim(queued []queuedMachineEvent, incoming string) int {
	victim := -1
	for i, item := range queued {
		if item.event == nodeproto.EventSessionsPatch && victim >= 0 {
			return victim
		}
		if item.event == "sessions.changed" {
			victim = -1
			if item.fullList() {
				victim = i
			}
		}
	}
	if incoming == nodeproto.EventSessionsPatch {
		return victim
	}
	return -1
}
