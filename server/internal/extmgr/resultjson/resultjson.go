// Package resultjson formats model-facing tool results: it drops media and avatar noise and cuts long answers so
// they fit in the model's context.
//
//persona:layer library
package resultjson

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// CompactJSON drops media / avatar noise and cuts long answers so they fit in the model's context.
func CompactJSON(raw json.RawMessage, max int) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return textfmt.Clip(string(raw), max)
	}
	v = prune(v)
	b, _ := json.Marshal(v)
	if len(b) > max {
		return textfmt.CutBytes(string(b), max) + "\u2026(cut; narrow the query or page)"
	}
	return string(b)
}

// prune drops what a tool result does not need: avatars, thumbnails, highlights, emoji keys and empty values.
func prune(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "avatar") || strings.HasSuffix(lk, "thumbnail") || lk == "highlights" || lk == "emojikey" {
				delete(t, k)
				continue
			}
			if val == nil || val == "" || val == false {
				delete(t, k)
				continue
			}
			t[k] = prune(val)
		}
	case []any:
		for i := range t {
			t[i] = prune(t[i])
		}
	}
	return v
}
