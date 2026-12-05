package toolfold

import (
	"encoding/json"
	"sort"
	"strings"
)

// Search limits (design section 4.5): the default answer holds five tools, at most ten; a query result's total
// compact JSON stays within 24 KiB; the empty-query group index stays within 6 KiB.
const (
	DefaultSearchLimit   = 5
	MaxSearchLimit       = 10
	SearchResultMaxBytes = 24 * 1024
	GroupIndexMaxBytes   = 6 * 1024
)

// Entry is one searchable tool: its stable name, the stable group name used by the meta-tool description, the
// English description and the portable compact input schema. The caller (the MCP server in ST2) builds entries from
// the session's permitted snapshot; Search is a pure function over them.
type Entry struct {
	name        string
	group       string
	description string
	schema      []byte
}

// NewEntry builds a search entry. The schema is retained as given (the caller passes the Portable compact schema).
func NewEntry(name, group, description string, schema []byte) Entry {
	return Entry{name: name, group: group, description: description, schema: schema}
}

// Name is the canonical tool name.
func (e Entry) Name() string { return e.name }

// Group is the stable grouping name (never a concrete tool name).
func (e Entry) Group() string { return e.group }

// Description is the tool description used for description matches and returned to the model.
func (e Entry) Description() string { return e.description }

// Schema is the compact input schema returned to the model.
func (e Entry) Schema() []byte { return e.schema }

// Search ranks entries for a discovery query.
//
//   - names non-empty: exact-name fetch, in the requested order, duplicates and unknown names skipped;
//   - query empty and names empty: the deterministic group -> names index rows (name/group only, no schemas);
//   - otherwise ranking is deterministic: exact name match > name prefix > every query word found in the name >
//     a query word found in the description; ties break by name ascending.
//
// limit is clamped to [1, MaxSearchLimit] when positive; a non-positive limit uses DefaultSearchLimit. Query and
// exact-name results are additionally truncated so their compact JSON (name, description, schema) is at most
// SearchResultMaxBytes; the group index is bounded by GroupIndexMaxBytes by construction of the index encoding.
func Search(entries []Entry, query string, names []string, limit int) []Entry {
	limit = normalizeLimit(limit)
	if len(names) > 0 {
		return searchNames(entries, names, limit)
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return groupIndexEntries(entries, limit)
	}
	return searchQuery(entries, q, limit)
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		return MaxSearchLimit
	}
	return limit
}

func searchNames(entries []Entry, names []string, limit int) []Entry {
	byName := make(map[string]Entry, len(entries))
	for _, e := range entries {
		if _, exists := byName[e.name]; !exists {
			byName[e.name] = e
		}
	}
	out := make([]Entry, 0, min(len(names), limit))
	seen := map[string]bool{}
	for _, name := range names {
		if len(out) >= limit {
			break
		}
		e, ok := byName[name]
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, e)
	}
	return truncateResultBytes(out, limit)
}

// rankQuery scores one entry. Lower rank is better; -1 means no match.
func rankQuery(e Entry, q string, words []string) int {
	name := strings.ToLower(e.name)
	switch {
	case name == q:
		return 0
	case strings.HasPrefix(name, q):
		return 1
	case allWordsIn(words, name):
		return 2
	case anyWordIn(words, strings.ToLower(e.description)):
		return 3
	default:
		return -1
	}
}

func allWordsIn(words []string, haystack string) bool {
	for _, w := range words {
		if !strings.Contains(haystack, w) {
			return false
		}
	}
	return len(words) > 0
}

func anyWordIn(words []string, haystack string) bool {
	for _, w := range words {
		if strings.Contains(haystack, w) {
			return true
		}
	}
	return false
}

func searchQuery(entries []Entry, q string, limit int) []Entry {
	words := strings.Fields(q)
	type ranked struct {
		e    Entry
		rank int
	}
	var hits []ranked
	for _, e := range entries {
		r := rankQuery(e, q, words)
		if r >= 0 {
			hits = append(hits, ranked{e: e, rank: r})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		return hits[i].e.name < hits[j].e.name
	})
	out := make([]Entry, 0, min(limit, len(hits)))
	for _, h := range hits {
		if len(out) >= limit {
			break
		}
		out = append(out, h.e)
	}
	return truncateResultBytes(out, limit)
}

// groupIndexEntries returns index rows (name and group only, schema/description cleared) sorted by group then name.
// The caller renders them as the group -> names index; EncodeGroupIndex gives the bounded JSON form.
func groupIndexEntries(entries []Entry, limit int) []Entry {
	rows := make([]Entry, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, NewEntry(e.name, e.group, "", nil))
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].group != rows[j].group {
			return rows[i].group < rows[j].group
		}
		return rows[i].name < rows[j].name
	})
	if limit > 0 && len(rows) > limit {
		// The index mode's limit is the caller's requested cap when it sets one; the default index lists all groups'
		// names (the encoding itself is bounded to GroupIndexMaxBytes by EncodeGroupIndex's truncation).
		if limit != DefaultSearchLimit {
			rows = rows[:limit]
		}
	}
	return rows
}

// GroupIndex is the empty-query discovery document: stable group name -> sorted tool names.
type GroupIndex map[string][]string

// BuildGroupIndex builds the deterministic group -> names index from entries.
func BuildGroupIndex(entries []Entry) GroupIndex {
	idx := GroupIndex{}
	for _, e := range entries {
		g := e.group
		if g == "" {
			g = "other"
		}
		idx[g] = append(idx[g], e.name)
	}
	for g := range idx {
		sort.Strings(idx[g])
	}
	return idx
}

// EncodeGroupIndex renders the index as compact JSON and, if it exceeds maxBytes, drops whole groups from the end in
// stable group order until it fits (the index is a navigation aid; the search path always reaches every tool).
func EncodeGroupIndex(entries []Entry, maxBytes int) []byte {
	idx := BuildGroupIndex(entries)
	groups := make([]string, 0, len(idx))
	for g := range idx {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	for len(groups) > 0 {
		candidate := GroupIndex{}
		for _, g := range groups {
			candidate[g] = idx[g]
		}
		raw, err := json.Marshal(candidate)
		if err == nil && len(raw) <= maxBytes {
			return raw
		}
		groups = groups[:len(groups)-1]
	}
	return []byte(`{}`)
}

// resultEntryBytes is the compact JSON size of one returned tool definition as the MCP result carries it.
func resultEntryBytes(e Entry) int {
	raw, err := json.Marshal(struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}{Name: e.name, Description: e.description, InputSchema: e.schema})
	if err != nil {
		return len(e.name) + len(e.description) + len(e.schema)
	}
	return len(raw)
}

// truncateResultBytes keeps entries in rank order while the cumulative compact result stays within
// SearchResultMaxBytes. A single entry larger than the budget is kept (its schema is the caller's Portable schema
// and the ST2 result layer owns any hard transport limit); the byte cap trims the number of entries, not a schema.
func truncateResultBytes(out []Entry, limit int) []Entry {
	if len(out) == 0 {
		return out
	}
	kept := make([]Entry, 0, len(out))
	used := 2 // the enclosing {"tools":[…]} framing is accounted by the caller's result encoder
	for _, e := range out {
		size := resultEntryBytes(e) + 1 // comma separator
		if len(kept) > 0 && used+size > SearchResultMaxBytes {
			break
		}
		kept = append(kept, e)
		used += size
		if len(kept) >= limit {
			break
		}
	}
	return kept
}
