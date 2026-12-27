package kb

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// ProjectFactCheck resolves coarse project references against a single read
// of the local decision ledger. A tombstone or replacement invalidates the
// old revision even if the provider still has it. Never cache across turns.
func (s *Store) ProjectFactCheck(slug string) func(string) (time.Time, bool) {
	deny := func(string) (time.Time, bool) { return time.Time{}, false }
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	p, ok, err := s.ProjectStrict(slug)
	if err != nil || !ok || p.Slug != slug || !p.Live() || p.Status == "ignored" || p.referenceOnly() || p.LocalOnly || len(p.SensitiveCategories) != 0 {
		return deny
	}
	s.mu.Lock()
	rows, _, err := s.projectMemoryRecordsLocked(slug)
	s.mu.Unlock()
	if err != nil {
		return deny
	}
	normalize := func(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), " ")) }
	choices := map[string]string{}
	superseded := map[string]bool{}
	for _, r := range rows {
		if r.Type == ProjectMemoryDecision {
			choices[r.ID] = normalize(r.Decision)
		}
		if r.SupersedesID != "" {
			superseded[r.SupersedesID] = true
		}
	}
	if len(choices) == 0 {
		return func(string) (time.Time, bool) { return time.Time{}, true }
	}
	current := map[string]kbwire.DurableSourceRef{}
	err = visitCurrentDecisions(p, rows, func(id string, m kbwire.RetainMaterial) error {
		current[normalize(m.Content)] = m.Ref
		current[choices[id]] = m.Ref
		return nil
	})
	if err != nil {
		return deny
	}
	var obsolete []string
	for id, choice := range choices {
		if superseded[id] && choice != "" {
			obsolete = append(obsolete, choice)
		}
	}
	summary := normalize(s.Summary(KindProject, slug))
	return func(text string) (time.Time, bool) {
		key := normalize(text)
		if ref, found := current[key]; found {
			known, err := s.hasSourceRef(ref)
			return ref.ObservedAt, known && err == nil
		}
		// Legacy results carry no revision. Once a decision is revoked, only
		// independently verifiable summary or published log text can pass.
		if len(obsolete) == 0 {
			return time.Time{}, true
		}
		for _, choice := range obsolete {
			if strings.Contains(key, choice) {
				return time.Time{}, false
			}
		}
		if key != "" && strings.Contains(summary, key) {
			return time.Time{}, true
		}
		m, err := s.projectLogMaterialLocked(slug, "", "")
		if err != nil || m.Ref.SourceID == "" || normalize(m.Content) != key {
			return time.Time{}, false
		}
		known, err := s.matchSourceRef(m.Ref, true)
		return m.Ref.ObservedAt, known && err == nil
	}
}
