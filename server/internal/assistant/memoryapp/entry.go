package memoryapp

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The bounds of one MemoryEntry, as memory.schema.json states them. They are
// exported so the assistant root package's wire tests pin the same limits.
const (
	EntryTextMost       = 4096
	EntryCategoriesMost = 8
	EntrySubjectsMost   = 16
	EntrySubjectMost    = 80
	EntryRankMost       = 1000
)

// Entry is one validated memory.entries entry as the assistant's wire layer
// takes it: the trimmed text, the normalized subjects-as-tags and the decoded
// applicability triple. The root assembler adapts it to its own entry DTO.
type Entry struct {
	ID          string
	Text        string
	OriginSpace string
	Categories  []string
	Tags        []string
	Facet       string
	Standing    bool
	Rank        int
	Where       *proto.AssistantEntryWhere
	Who         *proto.AssistantEntryWho
	When        *proto.AssistantEntryWhen
}

// DecodeEntry validates w against the MemoryEntry rules and maps it to Entry.
// It is ok only when the entry is active and holds to every schema rule (id and
// text bounds, space slug, category/rank bounds, normalized subjects and the
// optional applicability blocks). One that breaks a rule returns ok=false so the
// caller drops that entry alone, never the page.
func DecodeEntry(w wire.MemoryEntry) (Entry, bool) {
	text := strings.TrimSpace(w.Text)
	switch {
	case w.Status != "active", !entryIDPattern.MatchString(w.ID), text == "",
		utf8.RuneCountInString(w.Text) > EntryTextMost,
		w.OriginSpace != "" && !entrySpacePattern.MatchString(w.OriginSpace),
		len(w.Categories) > EntryCategoriesMost, w.Rank < 0, w.Rank > EntryRankMost:
		return Entry{}, false
	}
	where, who, when, ok := Decode(w)
	if !ok {
		return Entry{}, false
	}
	var tags []string
	for _, s := range w.Subjects {
		s = strings.Join(strings.Fields(s), " ")
		if s == "" || utf8.RuneCountInString(s) > EntrySubjectMost || slices.Contains(tags, s) {
			continue
		}
		if tags = append(tags, s); len(tags) == EntrySubjectsMost {
			break
		}
	}
	return Entry{ID: w.ID, Text: text, OriginSpace: w.OriginSpace, Categories: slices.Clone(w.Categories),
		Tags: tags, Facet: w.Facet, Standing: w.Standing, Rank: w.Rank, Where: where, Who: who, When: when}, true
}
