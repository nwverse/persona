package kb

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// tagItemBodyPreviewRunes bounds the opening text included for each item in a tagging call.
const tagItemBodyPreviewRunes = 500

// tagPromptItem builds the model's view of one item. Tagging starts with metadata-only list rows, so only the current
// batch pays for full body reads; the stored row used for change detection remains untouched.
func (e *Engine) tagPromptItem(it *Item, key string, at time.Time, where string) prompts.KBItem {
	view := prompts.KBItem{
		Pinned:    it.Pinned,
		Key:       key,
		Kind:      it.Kind,
		Title:     it.Title,
		At:        at,
		Where:     where,
		Signals:   slices.Clone(it.Signals),
		BodyBytes: it.BodyBytes,
	}
	body := it.Content
	if it.contentOmitted {
		if full, ok := e.Store.Item(it.Kind, it.ID); ok {
			body = full.Content
			view.BodyBytes = full.BodyBytes
		}
	}
	if body != "" {
		// Reserve one rune for the ellipsis appended by clipRunes when the body is longer than the budget.
		view.BodyPreview = clipRunes(body, tagItemBodyPreviewRunes-1)
		view.BodyBytes = max(view.BodyBytes, len(body))
	}
	return view
}
