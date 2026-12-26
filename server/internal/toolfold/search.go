package toolfold

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"
)

// Search limits (the #23568 design): the default answer holds five tools, at most ten; a full query result's total
// compact JSON stays within 24 KiB; default compact query summaries stay within 8 KiB (below runtime ~10 KB inline
// tool-output truncation thresholds, #26405); the empty-query group index stays within 6 KiB.
const (
	DefaultSearchLimit    = 5
	MaxSearchLimit        = 10
	SearchResultMaxBytes  = 24 * 1024
	CompactSearchMaxBytes = 8 * 1024
	GroupIndexMaxBytes    = 6 * 1024

	compactDescMaxBytes     = 160
	compactPropDescMaxBytes = 80
	compactEnumMaxItems     = 8
	compactEnumMaxBytes     = 120
)

// Entry is one searchable tool: its stable name, the stable group name used by the meta-tool
// description, the English description and the portable compact input schema. The caller (the MCP
// server in the protocol layer) builds entries from the session's permitted snapshot; Search is a
// pure function over them.
type Entry struct {
	name        string
	group       string
	description string
	schema      []byte
	// keywords are optional search aliases/tags in addition to the English
	// description. They carry localized trigger words (e.g. Chinese aggregation
	// verbs) that a word/description match would miss; they never reach the model
	// as tool text and stay out of group-index rows.
	keywords []string
}

// NewEntry builds a search entry. The schema is retained as given (the caller passes the Portable compact schema).
func NewEntry(name, group, description string, schema []byte) Entry {
	return Entry{name: name, group: group, description: description, schema: schema}
}

// WithKeywords returns a copy of e with extra search aliases/tags appended.
func (e Entry) WithKeywords(keywords ...string) Entry {
	e.keywords = append(append([]string{}, e.keywords...), keywords...)
	return e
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
//   - names non-empty: exact-name fetch, in the requested order, duplicates and unknown names skipped; limit is
//     normalized to [1, MaxSearchLimit] with the default five;
//   - query empty and names empty: the deterministic group -> names index rows (name/group only, no schemas).
//     With limit <= 0 the full index is returned; an explicit positive limit truncates the sorted rows to that
//     many (a clear contract, independent of the query default);
//   - otherwise ranking is deterministic: exact name match > name prefix > every query word found in the name >
//     a query word found in the description; ties break by name ascending. limit is normalized to [1, MaxSearchLimit]
//     with the default five.
//
// Query and exact-name results are additionally truncated so their compact JSON (name, description, schema) is at
// most SearchResultMaxBytes; the group index is bounded by GroupIndexMaxBytes via EncodeGroupIndex.
func Search(entries []Entry, query string, names []string, limit int) []Entry {
	rows, _ := SearchWithMore(entries, query, names, limit, false)
	return rows
}

// SearchCompact ranks like Search and returns compact descriptions and input schemas within CompactSearchMaxBytes.
func SearchCompact(entries []Entry, query string, names []string, limit int) []Entry {
	rows, _ := SearchWithMore(entries, query, names, limit, true)
	return rows
}

// SearchWithMore also reports how many ranked matches the count and byte limits omitted.
// Exact-name requests and group indexes have no "more" hint.
func SearchWithMore(entries []Entry, query string, names []string, limit int, compact bool) ([]Entry, int) {
	var rows []Entry
	var total int
	if len(names) > 0 {
		rows = matchNames(entries, names, normalizeLimit(limit))
	} else if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
		rows, total = matchQuery(entries, q, normalizeLimit(limit))
	} else {
		rows = groupIndexEntries(entries)
		if limit > 0 && limit < len(rows) {
			rows = rows[:limit]
		}
		return rows, 0
	}
	maxBytes := SearchResultMaxBytes
	if compact {
		maxBytes = CompactSearchMaxBytes
		for i, e := range rows {
			rows[i] = CompactEntry(e)
		}
	}
	rows = truncateResultBytes(rows, maxBytes)
	return rows, max(0, total-len(rows))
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

func matchNames(entries []Entry, names []string, limit int) []Entry {
	byName := make(map[string]int, len(entries))
	for i, e := range entries {
		if _, exists := byName[e.name]; !exists {
			byName[e.name] = i
		}
	}
	out := make([]Entry, 0, min(len(names), limit))
	for _, name := range names {
		if len(out) >= limit {
			break
		}
		if i, ok := byName[name]; ok {
			out = append(out, entries[i])
			delete(byName, name)
		}
	}
	return out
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
	case keywordsMatch(e.keywords, q):
		// Localized/alias trigger words outrank a generic description word match so
		// Chinese aggregation queries surface the dedicated tool.
		return 2
	case anyWordIn(words, strings.ToLower(e.description)):
		return 3
	default:
		return -1
	}
}

// Each word from strings.Fields(q) is already a substring of q. Matching the whole
// query also finds aliases inside unsegmented text and phrases spanning words.
func keywordsMatch(keywords []string, q string) bool {
	for _, keyword := range keywords {
		if k := strings.ToLower(strings.TrimSpace(keyword)); k != "" && strings.Contains(q, k) {
			return true
		}
	}
	return false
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

func matchQuery(entries []Entry, q string, limit int) ([]Entry, int) {
	words := strings.Fields(q)
	type ranked struct {
		e    *Entry
		rank int
	}
	var hits []ranked
	for i, e := range entries {
		if r := rankQuery(e, q, words); r >= 0 {
			hits = append(hits, ranked{e: &entries[i], rank: r})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		return hits[i].e.name < hits[j].e.name
	})
	out := make([]Entry, min(limit, len(hits)))
	for i := range out {
		out[i] = *hits[i].e
	}
	return out, len(hits)
}

// CompactEntry returns a copy of e with a shortened description and a compact top-level input schema summary.
func CompactEntry(e Entry) Entry {
	return NewEntry(e.name, e.group, CompactDescription(e.description), CompactSchema(e.schema)).WithKeywords(e.keywords...)
}

// CompactDescription normalizes whitespace and trims long tool descriptions to a concise single-line summary.
func CompactDescription(desc string) string {
	return trimSummary(desc, compactDescMaxBytes)
}

func trimSummary(s string, maxBytes int) string {
	clean := strings.Join(strings.Fields(s), " ")
	if len(clean) <= maxBytes {
		return clean
	}
	// Prefer a sentence boundary if one lands cleanly inside the budget.
	if dot := strings.Index(clean[:maxBytes], ". "); dot >= 40 {
		return clean[:dot+1]
	}
	cut := maxBytes - 3
	if cut < 1 {
		cut = maxBytes
	}
	for cut > 0 && !utf8.ValidString(clean[:cut]) {
		cut--
	}
	// Avoid cutting mid-word when a space is nearby.
	if sp := strings.LastIndexByte(clean[:cut], ' '); sp >= cut/2 {
		cut = sp
	}
	return strings.TrimRight(clean[:cut], " ,;:") + "..."
}

// CompactSchema reduces a JSON Schema object to its top-level type, required list, and compact property summaries
// (type, short string enum, array item type/required, nested object required, and concise description). If the
// input is not a JSON object or the compact form is not smaller, raw is returned unchanged.
func CompactSchema(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	out := map[string]any{}
	if t, ok := obj["type"].(string); ok && t != "" {
		out["type"] = t
	}
	if req := compactStringSlice(obj["required"]); len(req) > 0 {
		out["required"] = req
	}
	if ap, ok := obj["additionalProperties"].(bool); ok && !ap {
		out["additionalProperties"] = false
	}
	if props, ok := obj["properties"].(map[string]any); ok && len(props) > 0 {
		cprops := make(map[string]any, len(props))
		for k, v := range props {
			cprops[k] = compactProperty(v)
		}
		out["properties"] = cprops
	}
	encoded, err := json.Marshal(out)
	if err != nil || len(encoded) >= len(raw) {
		return raw
	}
	return encoded
}

func compactProperty(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return map[string]any{}
	}
	out := map[string]any{}
	if t, ok := m["type"].(string); ok && t != "" {
		out["type"] = t
	}
	if enum := compactEnum(m["enum"]); len(enum) > 0 {
		out["enum"] = enum
	}
	if req := compactStringSlice(m["required"]); len(req) > 0 {
		out["required"] = req
	}
	if items, ok := m["items"].(map[string]any); ok && items != nil {
		ci := map[string]any{}
		if it, ok := items["type"].(string); ok && it != "" {
			ci["type"] = it
		}
		if ireq := compactStringSlice(items["required"]); len(ireq) > 0 {
			ci["required"] = ireq
		}
		if len(ci) > 0 {
			out["items"] = ci
		}
	}
	if d, ok := m["description"].(string); ok && strings.TrimSpace(d) != "" {
		out["description"] = trimSummary(d, compactPropDescMaxBytes)
	}
	return out
}

func compactStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func compactEnum(v any) []string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 || len(arr) > compactEnumMaxItems {
		return nil
	}
	out := make([]string, 0, len(arr))
	total := 0
	for _, item := range arr {
		s, ok := item.(string)
		if !ok || s == "" {
			return nil
		}
		total += len(s) + 3
		if total > compactEnumMaxBytes {
			return nil
		}
		out = append(out, s)
	}
	return out
}

// groupIndexEntries returns index rows (name and group only, schema/description cleared) sorted by group then name.
// The caller renders them as the group -> names index; EncodeGroupIndex gives the bounded JSON form.
func groupIndexEntries(entries []Entry) []Entry {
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
	return rows
}

// BuildGroupIndex builds the deterministic group -> sorted tool names index. It returns a plain map (no named map
// type, so the domain named-type ratchets have nothing to count); callers must treat it as read-only.
func BuildGroupIndex(entries []Entry) map[string][]string {
	idx := map[string][]string{}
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
	for i := len(groups) - 1; i >= 0; i-- {
		raw, err := json.Marshal(idx)
		if err == nil && len(raw) <= maxBytes {
			return raw
		}
		delete(idx, groups[i])
	}
	return []byte(`{}`)
}

// resultEntryBytes is the compact JSON size of one returned tool definition as the MCP result carries it.
func resultEntryBytes(e Entry) int {
	return DefinitionBytes(e.name, e.description, e.schema)
}

// truncateResultBytes keeps entries in rank order while the cumulative compact result stays within maxBytes. A
// single entry larger than the budget is kept (its schema is the caller's Portable schema and the ST2 result layer
// owns any hard transport limit); the byte cap trims the number of entries, not a schema.
func truncateResultBytes(out []Entry, maxBytes int) []Entry {
	used := 2 // the enclosing {"tools":[…]} framing is accounted by the caller's result encoder
	for i, e := range out {
		used += resultEntryBytes(e) + 1 // comma separator
		if i > 0 && used > maxBytes {
			clear(out[i:])
			return out[:i]
		}
	}
	return out
}
