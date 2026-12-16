// Package discussion manages bounded session evidence across transcript rewrites.
//
//persona:layer library
package discussion

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Ledger entries are excerpts, never permissions or inferred decisions.
type Ledger struct {
	session string
	profile assistantwire.CompactionProfile
	entries sections
}

type sections struct {
	Question    []string
	Constraints []string
	Rejected    []string
	Evidence    []string
	Corrections []string
	Open        []string
}

func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	end := limit - len("…")
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

// add keeps a bounded sequence of distinct, source-labelled excerpts.
func add(dst *[]string, line string, limit int) {
	if limit < len("…") || strings.TrimSpace(line) == "" {
		return
	}
	line = clip(line, limit)
	for _, v := range *dst {
		if v == line {
			return
		}
	}
	*dst = append(*dst, line)
	for len(strings.Join(*dst, "\n")) > limit {
		*dst = (*dst)[1:]
	}
}

// Shrink the most expensive serialized section first. Preserve at least one
// excerpt per populated section even when markup expands into JSON escapes.
func (scan Ledger) Encode(limit int) []byte {
	return scan.entries.encode(limit)
}

func (l *sections) encode(limit int) []byte {
	if len(l.Question) == 0 {
		return nil
	}
	sections := []*[]string{&l.Question, &l.Constraints, &l.Rejected, &l.Evidence, &l.Corrections, &l.Open}
	for {
		data, _ := json.Marshal(l)
		if len(data)+len(prefix)+len(suffix) <= limit {
			return data
		}
		var largest *[]string
		cost := 0
		for _, s := range sections {
			// Keep the last complete position intact. Collection bounds
			// its escaped size independently of the other sections.
			if len(*s) == 0 || limit == maxBlock && s == &l.Corrections && len(*s) == 1 {
				continue
			}
			encoded, _ := json.Marshal(*s)
			if len(encoded) > cost {
				largest, cost = s, len(encoded)
			}
		}
		if largest == nil {
			return nil
		}
		entries := *largest
		if len(entries) > 1 {
			*largest = entries[1:]
			continue
		}
		if len(entries[0]) < 8 {
			return nil
		}
		*largest = []string{clip(entries[0], len(entries[0])/2)}
	}
}

const prefix = "<session-evidence>"
const suffix = "</session-evidence>"

func Render(raw string, p assistantwire.CompactionProfile) string {
	var l sections
	if raw == "" || len(raw) > p.Budget() || !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &l) != nil || len(l.Question) == 0 || strings.TrimSpace(l.Question[0]) == "" {
		return ""
	}
	// Marshal again so embedded markup stays escaped even for a peer-supplied checkpoint.
	b, _ := json.Marshal(l)
	block := prefix + string(b) + suffix
	if len(block) > p.Budget() {
		return ""
	}
	return block
}
