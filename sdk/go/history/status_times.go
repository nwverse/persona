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
			return nil, 0, err
		}
	}
	for _, key := range []string{"pace", "local_pace"} {
		var quietErr error
		if err := object(fields, key, func(m map[string]json.RawMessage) {
			fix(m, "not_before", "paused_since", "last_call", "watch_until", "next_long_rest")
			if value, ok := m["quiet"]; ok {
				var periods [][2]json.RawMessage
				if quietErr = json.Unmarshal(value, &periods); quietErr != nil {
					return
				}
				for i := range periods {
					for j, value := range periods[i] {
						var at time.Time
						if len(value) == 0 || json.Unmarshal(value, &at) != nil {
							periods[i][j] = json.RawMessage(`null`)
							repaired++
						}
					}
				}
				m["quiet"], _ = json.Marshal(periods)
			}
		}); err != nil {
			return nil, 0, err
		}
		if quietErr != nil {
			return nil, 0, quietErr
		}
	}
	if err := object(fields, "chats", func(chats map[string]json.RawMessage) {
		for key := range chats {
			// Unknown chat shapes remain a normal decoding error.
			_ = object(chats, key, func(m map[string]json.RawMessage) { fix(m, "updated_at") })
		}
	}); err != nil {
		return nil, 0, err
	}
	if repaired == 0 {
		return raw, 0, nil
	}
	out, err := json.Marshal(fields)
	return out, repaired, err
}
