package store

import (
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// EntryObjectScope keys an explicitly named object in its exact applicability
// scope. Missing scope and a defaulted global scope are equivalent.
func EntryObjectScope(e *entry.Entry) string {
	object := strings.ToLower(strings.TrimSpace(e.Object))
	var scopedObject string
	var scopes []string
	for _, scope := range e.Scopes {
		kind, name := strings.TrimSpace(scope.Kind), strings.ToLower(strings.TrimSpace(scope.Name))
		if kind == entry.ScopeGlobal && e.ScopeDefaulted {
			continue
		}
		if object == "" && kind == entry.ScopeObject && name != "" {
			if scopedObject != "" && scopedObject != name {
				return ""
			}
			scopedObject = name
		}
		scopes = append(scopes, kind+"\x1f"+name)
	}
	if object == "" {
		object = scopedObject
	}
	if object == "" {
		return ""
	}
	slices.Sort(scopes)
	return strings.Join([]string{object, string(e.Facet), e.Person, e.Domain, e.OriginSpace, strings.Join(slices.Compact(scopes), "\x1d")}, "\x1e")
}

// WrongLineageForEntry captures the existing rule/evidence references, exact
// wording and the scope in which close wording can also be rejected.
func WrongLineageForEntry(e *entry.Entry) entry.LineageTombstone {
	ids := []string{e.ID, e.MergedInto}
	ts := entry.NewLineageTombstone(e.LedgerRef, ids, "", "")
	ts.TextFingerprint = norm.Q(e.Text)
	ts.NearScope = EntryObjectScope(e)
	return ts
}

// WrongMembersKeepingParent returns the directly marked members that should be
// detached while the parent stays live. A directly marked parent, or a parent
// whose entire membership is wrong, returns nil and is retired instead.
func WrongMembersKeepingParent(e *entry.Entry, specs []entry.LineageTombstone) []string {
	if e == nil || len(e.Members) == 0 {
		return nil
	}
	targets := map[string]bool{}
	for _, ts := range specs {
		for _, id := range ts.EvidenceIDs {
			targets[stripDeltaIDPrefix(id)] = true
		}
	}
	if targets[stripDeltaIDPrefix(e.ID)] {
		return nil
	}
	var wrong []string
	for _, mid := range e.Members {
		if targets[stripDeltaIDPrefix(mid)] {
			wrong = append(wrong, mid)
		}
	}
	if len(wrong) == 0 || len(wrong) == len(e.Members) {
		return nil
	}
	return wrong
}

func (s *State) RememberWrongLineage(ts entry.LineageTombstone) {
	s.WrongLineages = addUniqueTombstone(slices.Clone(s.WrongLineages), ts)
}

// EventWrongLineages includes the per-entry scopes of explicit targets. Older
// LiveDelta events can recover those scopes from the entries they name.
func (s *State) EventWrongLineages(ev LiveDeltaEvent) []entry.LineageTombstone {
	specs := []entry.LineageTombstone{ev.LineageTombstone()}
	for _, raw := range ev.TargetIDs {
		if e := s.Entries[stripDeltaIDPrefix(raw)]; e != nil {
			spec := WrongLineageForEntry(e)
			spec.MarkedAt = strings.TrimSpace(ev.At)
			specs = addUniqueTombstone(specs, spec)
		}
	}
	return specs
}

// ClearWrongLineages returns the removed tombstones so callers can restore
// the entries those tombstones retired.
func (s *State) ClearWrongLineages(ts entry.LineageTombstone) []entry.LineageTombstone {
	var removed, kept []entry.LineageTombstone
	for _, existing := range s.WrongLineages {
		if existing.MatchesLineage(ts.LedgerRef, ts.EvidenceIDs) || ts.MatchesLineage(existing.LedgerRef, existing.EvidenceIDs) {
			removed = append(removed, existing)
		} else {
			kept = append(kept, existing)
		}
	}
	if len(removed) > 0 {
		s.WrongLineages = kept
	}
	return removed
}

var wrongValueTokens = regexp.MustCompile(`[0-9]+|never|donot|mustnot|cannot|shouldnot|disable|enable|不要|不得|不能|禁止|禁用|开启|关闭|启用`)

func nearWrongText(a, b string) bool {
	if a == "" || b == "" || !slices.Equal(wrongValueTokens.FindAllString(a, -1), wrongValueTokens.FindAllString(b, -1)) {
		return false
	}
	trigrams := func(s string) map[[3]rune]struct{} {
		rs := []rune(s)
		out := make(map[[3]rune]struct{}, len(rs))
		for i := 2; i < len(rs); i++ {
			out[[3]rune{rs[i-2], rs[i-1], rs[i]}] = struct{}{}
		}
		return out
	}
	aa, bb := trigrams(a), trigrams(b)
	if len(aa) < 12 || len(bb) < 12 {
		return false
	}
	shared := 0
	for g := range aa {
		if _, ok := bb[g]; ok {
			shared++
		}
	}
	return 4*shared >= 3*(len(aa)+len(bb)-shared)
}
