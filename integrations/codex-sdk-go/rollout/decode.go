package rollout

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// envelope is the outer line shape. Some writers add "ordinal" next to
// timestamp/type. Timestamp stays raw so absent, empty or unparseable values
// decode to the zero time instead of failing the whole line.
type envelope struct {
	Timestamp json.RawMessage `json:"timestamp"`
	Type      string          `json:"type"`
	Ordinal   int64           `json:"ordinal"`
	Payload   json.RawMessage `json:"payload"`
}

// Decode parses one complete rollout line into an Event. A line that is not a
// JSON object or that fails to parse returns an error; callers scanning a
// live file decide whether to skip malformed lines. Decode never panics on
// unknown or null payloads.
func Decode(line []byte, offset int64) (*Event, error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("rollout: line must be a JSON object")
	}
	var env envelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	ev := &Event{
		Offset:    offset,
		Timestamp: parseRolloutTimestamp(env.Timestamp),
		Type:      env.Type,
		Ordinal:   env.Ordinal,
		Payload:   env.Payload,
	}
	if len(env.Payload) == 0 || string(env.Payload) == "null" {
		// Some records (world_state) carry fields at the outer level or no
		// payload at all; the envelope itself is still a valid event.
		return ev, nil
	}
	if err := decodePayload(ev, env.Payload); err != nil {
		// A payload shape this version cannot model must not lose the event:
		// the raw payload is retained and the typed fields stay zero.
		return ev, nil
	}
	return ev, nil
}

// parseRolloutTimestamp decodes an optional RFC3339/RFC3339Nano timestamp
// string. Absent, empty or unparseable values (including non-string JSON)
// yield the zero time.
func parseRolloutTimestamp(raw json.RawMessage) time.Time {
	s := strings.TrimSpace(parseRolloutString(raw))
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// parseRolloutString returns the decoded value when raw is a JSON string, and
// "" when the value is absent or not a string.
func parseRolloutString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return ""
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return ""
	}
	return s
}

func decodePayload(ev *Event, raw json.RawMessage) error {
	var head struct {
		Type json.RawMessage `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return err
	}
	ev.PayloadType = parseRolloutString(head.Type)

	switch ev.Type {
	case TypeSessionMeta:
		var m SessionMeta
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
		ev.Session = &m
	case TypeTurnContext:
		var c TurnContext
		if err := json.Unmarshal(raw, &c); err != nil {
			return err
		}
		ev.Context = &c
	case TypeTokenUsage:
		var u UsageRecord
		if err := json.Unmarshal(raw, &u); err != nil {
			return err
		}
		ev.UsageRecord = &u
	case TypeHistoryMutation:
		var hm HistoryMutation
		if err := json.Unmarshal(raw, &hm); err != nil {
			return err
		}
		for i := range hm.DisplayCompletions {
			if hm.DisplayCompletions[i].TurnID == "" {
				hm.DisplayCompletions[i].TurnID = hm.TurnID
			}
			if hm.DisplayCompletions[i].Item != nil {
				hydrateItem(hm.DisplayCompletions[i].Item)
			}
		}
		ev.HistoryMutation = &hm
	case TypeResponseItem:
		var it Item
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		hydrateItem(&it)
		ev.Item = &it
	case TypeEventMsg:
		switch ev.PayloadType {
		case PayloadItemCompleted, PayloadItemStarted:
			var m MessageEvent
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			if m.Item != nil {
				hydrateItem(m.Item)
			}
			ev.Message = &m
			ev.Item = m.Item
		case PayloadTokenCount:
			var m MessageEvent
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			ev.Message = &m
		default:
			var m MessageEvent
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			ev.Message = &m
		}
	}
	return nil
}

// hydrateItem fills convenience slices and text fields from structured shapes
// (reasoning "summary" arrays and tool output payloads).
func hydrateItem(it *Item) {
	if len(it.SummaryText) == 0 {
		for _, s := range it.Summary {
			if s.Text != "" {
				it.SummaryText = append(it.SummaryText, s.Text)
			}
		}
	}
	if it.Text == "" && len(it.Output) > 0 {
		it.Text = extractOutputText(it.Output)
	}
	if !it.IsError && len(it.Output) > 0 && outputIndicatesError(it.Output) {
		it.IsError = true
	}
}

// SessionID returns the event's best-known session/thread id across the
// envelope shapes.
func (e *Event) SessionID() string {
	if e == nil {
		return ""
	}
	if e.Session != nil {
		if e.Session.ID != "" {
			return e.Session.ID
		}
		return e.Session.SessionID
	}
	if e.UsageRecord != nil {
		if e.UsageRecord.ThreadID != "" {
			return e.UsageRecord.ThreadID
		}
		return e.UsageRecord.SessionID
	}
	if e.Message != nil {
		return e.Message.ThreadID
	}
	return ""
}
