package discussion

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Leave room for the evidence wrapper and newline under the runtime's
// 10,000-character PreCompact stdout limit, even with entirely ASCII input.
const maxBlock = 9900

// Only the six sections travel in the legacy checkpoint. The version and
// physical session binding stay in the node's private session record.
type record struct {
	Version int    `json:"version"`
	Session string `json:"session"`
	sections
}

func decode(id, saved string) (sections, bool) {
	var r record
	if id == "" || saved == "" || len(saved) > assistantwire.DiscussionProfile().Budget() ||
		!utf8.ValidString(saved) || json.Unmarshal([]byte(saved), &r) != nil ||
		r.Version != 1 || r.Session != id ||
		len(r.Question) == 0 || strings.TrimSpace(r.Question[0]) == "" {
		return sections{}, false
	}
	return r.sections, true
}

// Read returns a canonical, escaped checkpoint for the existing recovery
// contract. Missing, incompatible and unrelated records carry no evidence.
func Read(id, saved string) string {
	l, ok := decode(id, saved)
	if !ok {
		return ""
	}
	data, _ := json.Marshal(l)
	if len(data)+len(prefix)+len(suffix) > maxBlock {
		return ""
	}
	return string(data)
}

// Update keeps the original scope and merges source excerpts, never summaries.
// A rescan has the same source lines, so retrying a capture is idempotent.
// Open questions describe the latest branch when the transcript supplies one.
func Update(id, saved string, scan Ledger) string {
	fresh := scan.entries
	if id == "" || id != scan.session || scan.profile != assistantwire.DiscussionProfile() || len(fresh.Question) == 0 || strings.TrimSpace(fresh.Question[0]) == "" {
		return ""
	}
	prior, ok := decode(id, saved)
	if saved != "" && !ok {
		// Leave a newer writer's record intact on downgrade.
		return ""
	}
	if ok {
		fresh.Question = prior.Question
		fresh.Constraints = merge(prior.Constraints, fresh.Constraints)
		fresh.Rejected = merge(prior.Rejected, fresh.Rejected)
		fresh.Evidence = merge(prior.Evidence, fresh.Evidence)
		fresh.Corrections = merge(prior.Corrections, fresh.Corrections)
		if len(fresh.Open) == 0 {
			fresh.Open = prior.Open
		}
	}
	if len(fresh.encode(maxBlock)) == 0 {
		return ""
	}
	encoded, err := json.Marshal(record{1, id, fresh})
	if err != nil || len(encoded) > assistantwire.DiscussionProfile().Budget() {
		return ""
	}
	return string(encoded)
}

// Cached recognizes old unversioned checkpoints and the session-bound
// cache. Never hand a discussion snapshot to a delivery conversation.
func Cached(id, raw string, p assistantwire.CompactionProfile) string {
	var header struct {
		Version int `json:"version"`
	}
	if raw == "" || len(raw) > assistantwire.DiscussionProfile().Budget() || json.Unmarshal([]byte(raw), &header) != nil {
		return ""
	}
	if header.Version == 0 {
		return raw
	}
	if p != assistantwire.DiscussionProfile() {
		return ""
	}
	return Read(id, raw)
}

func merge(older, newer []string) []string {
	// Move overlapping excerpts into transcript order on every full rescan.
	seen := make(map[string]bool, len(newer))
	for _, s := range newer {
		seen[s] = true
	}
	out := older[:0]
	for _, s := range older {
		if !seen[s] {
			out = append(out, s)
		}
	}
	return append(out, newer...)
}

// HookOutput returns nil when the hook should emit nothing.
func HookOutput(id, saved string) any {
	if block := PreCompact(Read(id, saved)); block != "" {
		return block
	}
	return nil
}

// PreCompact returns plain text, never a hook decision. Keep quoted
// transcript data separate from the runtime's own compaction instructions.
func PreCompact(raw string) string {
	block := Render(raw, assistantwire.DiscussionProfile())
	if block == "" || len(block) > maxBlock {
		return ""
	}
	return strings.Replace(block, prefix, `<session-evidence profile="open_discussion" authority="none" source="transcript">`, 1)
}
