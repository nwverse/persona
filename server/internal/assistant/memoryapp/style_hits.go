package memoryapp

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/prompts"
)

// StyleHit is one matched KB contact or chat communication-style candidate
// ranked before formatting into the dynamic entity memory section.
type StyleHit struct {
	Category   string
	Slug       string
	Name       string
	Style      string
	LongestHit int
	Relevance  int
}

// FormatStyleHits sorts style candidates deterministically, caps to maxCount,
// and formats them in lang.
func FormatStyleHits(hits []StyleHit, maxCount int, lang string) []string {
	if len(hits) == 0 || maxCount <= 0 {
		return nil
	}
	slices.SortStableFunc(hits, func(x, y StyleHit) int {
		if c := cmp.Compare(y.LongestHit, x.LongestHit); c != 0 {
			return c
		}
		if c := cmp.Compare(y.Relevance, x.Relevance); c != 0 {
			return c
		}
		if c := cmp.Compare(x.Category, y.Category); c != 0 {
			return c
		}
		return cmp.Compare(x.Slug, y.Slug)
	})
	if len(hits) > maxCount {
		hits = hits[:maxCount]
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		if line := prompts.FormatEntityCommunicationStyle(lang, h.Name, h.Style); line != "" {
			out = append(out, line)
		}
	}
	return out
}
