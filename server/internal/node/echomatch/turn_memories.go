package echomatch

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	turnMemoryTTL     = 2 * time.Hour
	turnMemoryMaxSize = 512
)

type turnMemoryEntry struct {
	items proto.TurnMemoryInjections
	at    time.Time
}

type turnMemoryStore struct {
	mu      sync.Mutex
	entries map[string]turnMemoryEntry
}

var recordedTurnMemories turnMemoryStore

func (s *turnMemoryStore) set(clientMsgID string, mem proto.TurnMemoryInjections, now time.Time) {
	id := strings.TrimSpace(clientMsgID)
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(mem) == 0 {
		delete(s.entries, id)
		return
	}
	if s.entries == nil {
		s.entries = make(map[string]turnMemoryEntry)
	}
	s.entries[id] = turnMemoryEntry{items: mem.Clone(), at: now}
	s.pruneLocked(now)
}

func (s *turnMemoryStore) pruneLocked(now time.Time) {
	for k, v := range s.entries {
		if now.Sub(v.at) > turnMemoryTTL {
			delete(s.entries, k)
		}
	}
	for len(s.entries) > turnMemoryMaxSize {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, v := range s.entries {
			if first || v.at.Before(oldestAt) {
				oldestKey, oldestAt, first = k, v.at, false
			}
		}
		delete(s.entries, oldestKey)
	}
}

func (s *turnMemoryStore) lookup(ids []string, now time.Time) map[string][]proto.TurnMemoryInjection {
	if len(ids) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) == 0 {
		return nil
	}
	var out map[string][]proto.TurnMemoryInjection
	for _, id := range ids {
		e, ok := s.entries[id]
		if !ok {
			continue
		}
		if now.Sub(e.at) > turnMemoryTTL {
			delete(s.entries, id)
			continue
		}
		if out == nil {
			out = make(map[string][]proto.TurnMemoryInjection, len(ids))
		}
		out[id] = e.items.Clone()
	}
	return out
}

func (s *turnMemoryStore) rememberContext(clientMsgID string, raw json.RawMessage, now time.Time) {
	id := strings.TrimSpace(clientMsgID)
	if id == "" || len(raw) == 0 {
		return
	}
	var env struct {
		MemoryInjections proto.TurnMemoryInjections `json:"memory_injections,omitempty"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return
	}
	s.set(id, env.MemoryInjections, now)
}

func (s *turnMemoryStore) apply(items []proto.Item, now time.Time) []proto.Item {
	if len(items) == 0 {
		return items
	}
	var ids []string
	for _, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText || it.ClientMsgID == "" || len(it.MemoryInjections) > 0 {
			continue
		}
		if !slices.Contains(ids, it.ClientMsgID) {
			ids = append(ids, it.ClientMsgID)
		}
	}
	if len(ids) == 0 {
		return items
	}
	return ApplyMemoryInjections(items, s.lookup(ids, now))
}

// RememberContextMemories decodes memory_injections from an assistant.context payload and caches
// them keyed by clientMsgID for live echo attachment. Empty arrays clear any stale prior read.
func RememberContextMemories(clientMsgID string, raw json.RawMessage) {
	recordedTurnMemories.rememberContext(clientMsgID, raw, time.Now())
}

// ApplyRecordedMemoryInjections attaches cached per-turn reference memories onto matching user
// text items without mutating the input slice when nothing changes.
func ApplyRecordedMemoryInjections(items []proto.Item) []proto.Item {
	return recordedTurnMemories.apply(items, time.Now())
}
