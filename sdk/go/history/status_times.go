package history

import (
	"encoding/json"
	"time"
)

// RepairStatusTimes clears malformed known timestamps in one source's status.
// It preserves counters, controls, valid timestamps and unknown fields. Callers
// log only the repair count, never the input or parser errors containing it.
func RepairStatusTimes(raw []byte) ([]byte, int, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, 0, err
	}
	repaired := 0
	fix := func(m map[string]json.RawMessage, keys ...string) {
		for _, key := range keys {
			if value, ok := m[key]; ok {
				var at time.Time
				if json.Unmarshal(value, &at) != nil {
					m[key] = json.RawMessage(`null`)
					repaired++
				}
			}
		}
	}
	object := func(parent map[string]json.RawMessage, key string, edit func(map[string]json.RawMessage)) error {
		value, ok := parent[key]
		if !ok {
			return nil
		}
		var child map[string]json.RawMessage
		if err := json.Unmarshal(value, &child); err != nil {
			return err
		}
		edit(child)
		parent[key], _ = json.Marshal(child)
		return nil
	}
	fix(fields, "since", "until", "slow_until")
	for _, key := range []string{"last_call", "last_slow", "last_pause", "last_stop", "remote_last_slow", "local_last_slow"} {
		if err := object(fields, key, func(m map[string]json.RawMessage) { fix(m, "at") }); err != nil {
			delete(fields, key)
			repaired++
		}
	}
	for _, key := range []string{"pace", "local_pace"} {
		if err := object(fields, key, func(m map[string]json.RawMessage) {
			fix(m, "not_before", "paused_since", "last_call", "watch_until", "next_long_rest")
			if value, ok := m["quiet"]; ok {
				var periods [][]json.RawMessage
				if json.Unmarshal(value, &periods) != nil {
					delete(m, "quiet")
					repaired++
					return
				}
				kept := periods[:0]
				for _, period := range periods {
					valid := len(period) == 2
					var ends [2]time.Time
					for j, value := range period {
						if j >= 2 {
							break
						}
						if json.Unmarshal(value, &ends[j]) != nil || ends[j].IsZero() {
							valid = false
							repaired++
						}
					}
					if valid && ends[1].After(ends[0]) {
						kept = append(kept, period)
					} else if valid || len(period) != 2 {
						repaired++
					}
				}
				m["quiet"], _ = json.Marshal(kept)
			}
		}); err != nil {
			return nil, 0, err
		}
	}
	if err := object(fields, "chats", func(chats map[string]json.RawMessage) {
		for key := range chats {
			// Unknown chat shapes remain a normal decoding error.
			if object(chats, key, func(m map[string]json.RawMessage) { fix(m, "updated_at") }) != nil {
				delete(chats, key)
				repaired++
			}
		}
	}); err != nil {
		delete(fields, "chats")
		repaired++
	}
	if repaired == 0 {
		return raw, 0, nil
	}
	out, err := json.Marshal(fields)
	return out, repaired, err
}
