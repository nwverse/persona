package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
)

// ListedCodexQueueTexts is the wire text of each entry the session list shows.
func ListedCodexQueueTexts(entries []CodexQueueEntry) []string {
	texts := make([]string, 0, len(entries))
	for _, e := range entries {
		if text := e.Text(); codexqueue.Listed(text) {
			texts = append(texts, text)
		}
	}
	return texts
}

// CodexQueueRevision binds the displayed positions to the persistent submissions.
// A text-only optimistic projection cannot authorize a destructive edit.
func CodexQueueRevision(thread string, entries []CodexQueueEntry) string {
	ids := []string{thread}
	seen := make(map[string]bool)
	for _, e := range entries {
		if e.ID() == "" || seen[e.ID()] {
			return ""
		}
		seen[e.ID()] = true
		if codexqueue.Listed(e.Text()) {
			ids = append(ids, e.ID())
		}
	}
	if len(ids) == 1 {
		return ""
	}
	raw, _ := json.Marshal(ids)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PlanCodexQueueEdit maps visible positions to persistent entries. Unlisted
// inputs (including standalone images) are never selected for deletion.
func PlanCodexQueueEdit(entries []CodexQueueEntry, keep []int) (queue []string, images [][]proto.Image, drop []int, ok bool) {
	var listed []int
	var shown []CodexQueueEntry
	for i, e := range entries {
		if text := e.Text(); codexqueue.Listed(text) {
			listed, shown = append(listed, i), append(shown, e)
			queue = append(queue, codexqueue.DisplayText(text))
		}
	}
	images = CodexQueueImages(shown)
	kept := make([]bool, len(listed))
	for _, k := range keep {
		if k < 0 || k >= len(listed) || kept[k] {
			return queue, images, nil, false
		}
		kept[k] = true
	}
	for i, index := range listed {
		if !kept[i] {
			drop = append(drop, index)
		}
	}
	return queue, images, drop, true
}
