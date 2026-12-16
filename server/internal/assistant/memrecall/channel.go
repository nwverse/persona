package memrecall

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// Only the query parser accepts external channel names. The zero value
// uses automatic routing for callers that omit the channel.
type channel struct{ name string }

var (
	routeAuto     = channel{}
	routeWork     = channel{"work"}
	routePortrait = channel{"portrait"}
	routeLife     = channel{"life"}
	routePeople   = channel{"people"}
	routeAll      = channel{"all"}
)

type Query struct {
	tag      string
	channel  channel
	personal bool
}

func Automatic(tag string) Query { return Query{tag: tag} }

func ParseQuery(tag, requested string, personal, projectScoped bool) (Query, bool) {
	q := Automatic(tag)
	q.personal = personal
	switch requested {
	case "", "auto":
	case routeWork.name, routePortrait.name, routeLife.name, routePeople.name, routeAll.name:
		q.channel = channel{requested}
	default:
		return Query{}, false
	}
	if projectScoped {
		q.channel = routeWork
	}
	return q, true
}

func (q Query) Tag() string { return q.tag }

func intent(tag string) channel {
	switch strings.ToLower(strings.Join(strings.Fields(tag), " ")) {
	case "personal", "portrait", "profile", "user profile", "个人", "画像", "用户侧写", "用户画像", "個人", "プロフィール", "ユーザー像": // i18n-ignore
		return routePortrait
	case "life", "personal life", "生活", "日常生活", "暮らし": // i18n-ignore
		return routeLife
	case "people", "人物", "人际关系", "人間関係": // i18n-ignore
		return routePeople
	}
	return routeAuto
}

func (q Query) route(slug, name string) channel {
	if NormalizeProject(slug) != "" || strings.TrimSpace(name) != "" {
		return routeWork
	}
	if q.channel != routeAuto {
		return q.channel
	}
	if c := intent(q.tag); c != routeAuto {
		return c
	}
	if q.personal {
		return routePortrait
	}
	return routeAuto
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
	if !known || space == "" || q.route("", "") != routeAuto {
		return q
	}
	inferred := routeAuto
	for _, e := range entries {
		if !e.matchesSpace("space:" + space) {
			continue
		}
		if slices.Contains(e.tags, "track:work") {
			return q
		}
		if slices.Contains(e.tags, "track:life") {
			inferred = routeLife
		} else if inferred == routeAuto && slices.Contains(e.tags, "track:portrait") {
			inferred = routePortrait
		}
	}
	q.channel = inferred
	return q
}

const renderedCardMax = 768

// Select keeps ordinary searches on the existing scorer and reserves the personal
// budget only after project resolution. Text already includes provenance.
func (q Query) Select(snr bool, entries []RecallEntry, slug, name string, ledger *TurnRecallLedger, session string, budget int, norm func(string) string) []SelectedEntry {
	c := q.route(slug, name)
	var terms, spaces []string
	for _, term := range UniqueQueryTerms(q.tag) {
		if strings.HasPrefix(term, "space:") {
			spaces = append(spaces, term)
		} else {
			terms = append(terms, term)
		}
	}
	if c == routeAuto {
		c = intent(strings.Join(terms, " "))
	}
	personal := c == routePortrait || c == routeLife || c == routePeople
	if personal && intent(strings.Join(terms, " ")) != routeAuto {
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
		if (personal || c == routeAll || portrait || life) && len(e.text) > renderedCardMax {
			continue
		}
		if c == routeWork && (portrait || life && !work) {
			continue
		}
		if personal {
			if project, _ := EntryProjectMatch(e.tags, "", ""); project || work {
				continue
			}
		}
		if personal || c == routeAll {
			hits, _, _ := ScoreEntry(e.MatchText(), e.facet, e.tags, e.categories, terms)
			if len(terms) > 0 && hits == 0 {
				continue
			}
			person := e.facet == "people" || strings.HasPrefix(e.rawID, "person:")
			priority := 0
			if personal && (portrait || life || person) {
				priority++
			}
			if c == routePortrait && portrait || c == routeLife && life || c == routePeople && person {
				priority++
			}
			e.priority = hits*3 + priority
		}
		filtered = append(filtered, e)
	}
	if !personal && c != routeAll {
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
