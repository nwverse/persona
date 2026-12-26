package fastsend

import (
	"encoding/json"
	"sync"
	"time"
)

const (
	contextCacheMaxEntries = 512
	contextCacheTTL        = 30 * time.Minute
)

// perMessageKeys are message-specific or security-sensitive fields that must never be copied from a
// previous turn's cached SendParams output onto a subsequent message.
var perMessageKeys = map[string]bool{
	"text":                      true,
	"images":                    true,
	"client_msg_id":             true,
	"session_id":                true,
	"steer":                     true,
	"interject_background":      true,
	"via":                       true,
	"todo_id":                   true,
	"clear_draft":               true,
	"apply_switch":              true,
	"approval_reply_to":         true,
	"approval_reply_created_at": true,
	"owner_approval_handled":    true,
	"edit_group_id":             true,
	"reuse_images_from_item_id": true,
	"share_delegation":          true,
	"share_authority":           true,
	"content_taint":             true,
	"clear_content_taint":       true,
	"owner_clear":               true,
	"submission":                true,
	"caller":                    true,
}

type cachedContext struct {
	raw json.RawMessage
	at  time.Time
}

// ContextCache retains the last-known reusable SendParams fields per (machine, session) so async
// delivery can degrade cleanly when SendParams times out instead of blocking delivery.
type ContextCache struct {
	mu      sync.Mutex
	entries map[[2]string]cachedContext
}

// Remember snapshots the reusable fields of prepared SendParams output for (machineID, sessionID).
func (c *ContextCache) Remember(machineID, sessionID string, prepared map[string]any) {
	if machineID == "" || sessionID == "" || len(prepared) == 0 {
		return
	}
	filtered := make(map[string]any, len(prepared))
	for k, v := range prepared {
		if perMessageKeys[k] || v == nil {
			continue
		}
		filtered[k] = v
	}
	if len(filtered) == 0 {
		return
	}
	raw, err := json.Marshal(filtered)
	if err != nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[[2]string]cachedContext{}
	}
	if len(c.entries) >= contextCacheMaxEntries {
		for k, entry := range c.entries {
			if now.Sub(entry.at) > contextCacheTTL {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= contextCacheMaxEntries {
			clear(c.entries)
		}
	}
	c.entries[[2]string{machineID, sessionID}] = cachedContext{raw: raw, at: now}
}

// Apply merges cached last-known context fields into params without overwriting any key already
// set on the message. It reports whether a usable cached context was applied.
func (c *ContextCache) Apply(machineID, sessionID string, params map[string]any) bool {
	if machineID == "" || sessionID == "" || params == nil {
		return false
	}
	c.mu.Lock()
	entry, ok := c.entries[[2]string{machineID, sessionID}]
	if ok && time.Since(entry.at) > contextCacheTTL {
		delete(c.entries, [2]string{machineID, sessionID})
		ok = false
	}
	c.mu.Unlock()
	if !ok || len(entry.raw) == 0 {
		return false
	}
	var cached map[string]any
	if err := json.Unmarshal(entry.raw, &cached); err != nil || len(cached) == 0 {
		return false
	}
	for k, v := range cached {
		if perMessageKeys[k] {
			continue
		}
		if _, exists := params[k]; !exists {
			params[k] = v
		}
	}
	return true
}
