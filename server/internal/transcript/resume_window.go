package transcript

import (
	"crypto/sha256"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ResumeWindow accepts a bounded suffix without the delivery ID only if
// the latest ordinary prompt is an unambiguous match for the admitted input.
// An earlier identical prompt must not win the normal first-match scan.
func ResumeWindow(items []proto.Item, id string, hash []byte, admitted time.Time) ([]proto.Item, bool) {
	if IsSystemTurnID(id) || len(hash) != sha256.Size || admitted.IsZero() {
		return nil, false
	}
	earliest := admitted.Add(-serverRestartKillSkew)
	match := -1
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.ToolUseID != "" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) ||
			it.From != "" || it.Injected != nil || prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
			continue
		}
		eligible := it.ClientMsgID == "" && it.Kind == proto.KindText && (it.TS.IsZero() || !it.TS.Before(earliest))
		if match < 0 {
			// Only the latest ordinary prompt can be the pending delivery.
			if !eligible || it.FullSize > 0 || !matchesTurnTextHash(it.Text, hash) {
				return nil, false
			}
			match = i
			continue
		}
		if !eligible {
			continue
		}
		if it.FullSize > 0 {
			// Failed and budget-skipped reads are both unresolved. A
			// compatible preview cannot prove that the match is unique.
			if possibleRepeat(it, items[match].Text) {
				return nil, false
			}
		} else if matchesTurnTextHash(it.Text, hash) {
			return nil, false
		}
	}
	if match < 0 {
		return nil, false
	}
	return items[match:], true
}

// Compare only visible user text. A cut inside an automatic handoff
// can leave an empty prefix, which cannot exclude a repeated input.
func possibleRepeat(clip proto.Item, full string) bool {
	prefix, _, _ := strings.Cut(DisplayUserPrompt(clip), clipNoteStart)
	prefix = strings.TrimSpace(prefix)
	return strings.HasPrefix(strings.TrimSpace(full), prefix) ||
		strings.HasPrefix(strings.TrimSpace(StripAutomaticPromptContext(full)), prefix)
}
