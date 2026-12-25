package memoryapp

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/prompts"
)

// StyleHit is one matched KB contact or chat communication-style candidate
// ranked before formatting into the dynamic entity memory section.
type StyleHit struct {
	category   string
	slug       string
	name       string
	style      string
	longestHit int
	relevance  int
}

// NewStyleHit builds a StyleHit candidate for deterministic ranking.
func NewStyleHit(category, slug, name, style string, longestHit, relevance int) StyleHit {
	return StyleHit{
		category:   category,
		slug:       slug,
		name:       name,
		style:      style,
		longestHit: longestHit,
		relevance:  relevance,
	}
}

// FormatStyleHits sorts style candidates deterministically, caps to maxCount,
// and formats them in lang.
func FormatStyleHits(hits []StyleHit, maxCount int, lang string) []string {
	if len(hits) == 0 || maxCount <= 0 {
		return nil
	}
	slices.SortStableFunc(hits, func(x, y StyleHit) int {
		if c := cmp.Compare(y.longestHit, x.longestHit); c != 0 {
			return c
		}
		if c := cmp.Compare(y.relevance, x.relevance); c != 0 {
			return c
		}
		if c := cmp.Compare(x.category, y.category); c != 0 {
			return c
		}
		return cmp.Compare(x.slug, y.slug)
	})
	if len(hits) > maxCount {
		hits = hits[:maxCount]
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		if line := prompts.FormatEntityCommunicationStyle(lang, h.name, h.style); line != "" {
			out = append(out, line)
		}
	}
	return out
}
