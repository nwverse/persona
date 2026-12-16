package memrecall

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// Channel applies only to explicit extension recall. Visibility is checked before selection.
type Channel string

const (
	Auto     Channel = "auto"
	Work     Channel = "work"
	Portrait Channel = "portrait"
	Life     Channel = "life"
	People   Channel = "people"
	All      Channel = "all"
)

func (c Channel) Valid() bool {
	switch c {
	case "", Auto, Work, Portrait, Life, People, All:
		return true
	}
	return false
}

type Query struct {
	Tag      string
	Channel  Channel
	Personal bool
}

func intent(tag string) Channel {
	switch strings.ToLower(strings.Join(strings.Fields(tag), " ")) {
	case "personal", "portrait", "profile", "user profile", "个人", "画像", "用户侧写", "用户画像", "個人", "プロフィール", "ユーザー像": // i18n-ignore
		return Portrait
	case "life", "personal life", "生活", "日常生活", "暮らし": // i18n-ignore
		return Life
	case "people", "人物", "人际关系", "人間関係": // i18n-ignore
		return People
	}
	return Auto
}

func (q Query) route(slug, name string) Channel {
	if NormalizeProject(slug) != "" || strings.TrimSpace(name) != "" {
		return Work
	}
	if q.Channel != "" && q.Channel != Auto {
		return q.Channel
	}
	if c := intent(q.Tag); c != Auto {
		return c
	}
	if q.Personal {
		return Portrait
	}
	return Auto
}

var spaceSelector = regexp.MustCompile(`^space:[a-z0-9][a-z0-9-]{0,63}$`)

func (e RecallEntry) WithOrigin(space string) RecallEntry {
	e.origin = space
	return e
}

func (e RecallEntry) matchesSpace(term string) bool {
	return spaceSelector.MatchString(term) && (e.origin == strings.TrimPrefix(term, "space:") || slices.Contains(e.tags, term))
}

// InSpace infers a default only from visible, exactly scoped evidence.
// Mixed spaces retain ordinary ranking. Explicit queries and bindings win.
func (q Query) InSpace(space string, known bool, entries []RecallEntry) Query {
	if !known || space == "" || q.route("", "") != Auto {
		return q
	}
	inferred := Auto
	for _, e := range entries {
		if !e.matchesSpace("space:" + space) {
			continue
		}
		if slices.Contains(e.tags, "track:work") {
			return q
		}
		if slices.Contains(e.tags, "track:life") {
			inferred = Life
		} else if inferred == Auto && slices.Contains(e.tags, "track:portrait") {
			inferred = Portrait
		}
	}
	q.Channel = inferred
	return q
}

const renderedCardMax = 768

// Select keeps ordinary searches on the existing scorer and reserves the personal
// budget only after project resolution. Text already includes provenance.
func (q Query) Select(snr bool, entries []RecallEntry, slug, name string, ledger *TurnRecallLedger, session string, budget int, norm func(string) string) []SelectedEntry {
	c := q.route(slug, name)
	var terms, spaces []string
	for _, term := range UniqueQueryTerms(q.Tag) {
		if strings.HasPrefix(term, "space:") {
			spaces = append(spaces, term)
		} else {
			terms = append(terms, term)
		}
	}
	if c == Auto {
		c = intent(strings.Join(terms, " "))
	}
	personal := c == Portrait || c == Life || c == People
	if personal && intent(strings.Join(terms, " ")) != Auto {
		terms = nil
	}
	var filtered []RecallEntry
	for _, e := range entries {
		if slices.ContainsFunc(spaces, func(s string) bool { return !e.matchesSpace(s) }) {
			continue
		}
		portrait := strings.HasPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(e.rawID)), memoryExtensionIDPrefix), "portrait:") || slices.Contains(e.tags, "track:portrait")
		life := slices.Contains(e.tags, "track:life")
		work := slices.Contains(e.tags, "track:work")
		if (personal || c == All || portrait || life) && len(e.text) > renderedCardMax {
			continue
		}
		if c == Work && (portrait || life && !work) {
			continue
		}
		if personal {
			if project, _ := EntryProjectMatch(e.tags, "", ""); project || work {
				continue
			}
		}
		if personal || c == All {
			hits, _, _ := ScoreEntry(e.MatchText(), e.facet, e.tags, e.categories, terms)
			if len(terms) > 0 && hits == 0 {
				continue
			}
			person := e.facet == "people" || strings.HasPrefix(e.rawID, "person:")
			priority := 0
			if personal && (portrait || life || person) {
				priority++
			}
			if c == Portrait && portrait || c == Life && life || c == People && person {
				priority++
			}
			e.priority = hits*3 + priority
		}
		filtered = append(filtered, e)
	}
	if !personal && c != All {
		return SelectRecallOrRecent(snr, filtered, strings.Join(terms, " "), slug, name, ledger, session, budget, norm)
	}
	slices.SortStableFunc(filtered, func(a, b RecallEntry) int {
		return cmp.Or(cmp.Compare(b.priority, a.priority), cmp.Compare(b.rank, a.rank))
	})
	if norm == nil {
		norm = defaultNormText
	}
	var out []SelectedEntry
	ledger.selectAndCommitWithSubjects(session, func(delivered func(string, string, []string) bool, commit func(string, string)) {
		for _, e := range filtered {
			n := norm(e.text)
			if len(e.text) > budget || delivered(e.id, n, recallEntrySubjects(e)) {
				continue
			}
			out = append(out, SelectedEntry{entry: e, layer: ClassifyLayer(e.rawID, e.facet)})
			budget -= len(e.text)
			commit(e.id, n)
		}
	})
	return out
}
