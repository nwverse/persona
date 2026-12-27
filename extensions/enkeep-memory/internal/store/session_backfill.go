package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
)

// CurrentSessionBackfillVersion is the independent SeenSessions backfill
// schema version stored on State.SessionBackfillVersion (never mutates State.Version).
const CurrentSessionBackfillVersion = 2

// SessionBackfillObservation carries optional per-session platform or replay
// evidence supplied to BackfillSeenSessions. All fields are optional.
type SessionBackfillObservation struct {
	HasAuthoritativeOrigin bool               `json:"has_authoritative_origin,omitempty"`
	StartedByPersona       bool               `json:"started_by_persona,omitempty"`
	FirstMsgOrigin         string             `json:"first_msg_origin,omitempty"` // "user" | "notice"
	FirstMsgRelay          string             `json:"first_msg_relay,omitempty"`  // "persona_strong" | "persona_weak"
	FirstMsgText           string             `json:"first_msg_text,omitempty"`   // never echoed in reports/audits
	Cwd                    string             `json:"cwd,omitempty"`
	SuggestedClass         entry.SessionClass `json:"suggested_class,omitempty"`
	ExplicitOverride       bool               `json:"explicit_override,omitempty"`
	ExplicitClass          entry.SessionClass `json:"explicit_class,omitempty"`
	ExplicitByPersona      bool               `json:"explicit_by_persona,omitempty"`
	ExplicitReason         string             `json:"explicit_reason,omitempty"`
}

// SessionBackfillOptions controls BackfillSeenSessions.
type SessionBackfillOptions struct {
	DryRun                      bool
	Observations                map[string]SessionBackfillObservation // keyed by SeenSessions key ("<machine>/<session>")
	Rules                       *entry.SessionProvenanceRules         // optional local rules from stateDir
	RevokeUnverifiedDirectHuman bool                                  // kept for CLI compatibility; v2 classifies all unverified legacy direct_human
}

// SeenSessionSnapshot stores only provenance fields (no titles, paths, or quotes) for CAS rollback.
type SeenSessionSnapshot struct {
	SessionClass       entry.SessionClass `json:"session_class,omitempty"`
	SessionClassReason string             `json:"session_class_reason,omitempty"`
	FirstMsgOrigin     string             `json:"first_msg_origin,omitempty"`
	FirstMsgRelay      string             `json:"first_msg_relay,omitempty"`
	ByPersona          bool               `json:"by_persona,omitempty"`
	Last               string             `json:"last,omitempty"`
}

// SessionBackfillJournalEntry records before/after provenance snapshots for one updated session.
type SessionBackfillJournalEntry struct {
	SessionID string              `json:"session_id"`
	Before    SeenSessionSnapshot `json:"before"`
	After     SeenSessionSnapshot `json:"after"`
}

// SessionBackfillJournal is a content-free rollback journal written before/with apply.
type SessionBackfillJournal struct {
	Version     int                           `json:"version"`
	VersionFrom int                           `json:"version_from"`
	VersionTo   int                           `json:"version_to"`
	SHA256      string                        `json:"sha256"`
	Entries     []SessionBackfillJournalEntry `json:"entries"`
}

// SessionRollbackReport summarizes a conflict-safe rollback pass (zero user content).
type SessionRollbackReport struct {
	DryRun             bool     `json:"dry_run"`
	JournalEntries     int      `json:"journal_entries"`
	Restored           int      `json:"restored"`
	AlreadyRolledBack  int      `json:"already_rolled_back"`
	SkippedConflict    int      `json:"skipped_conflict"`
	SkippedMissing     int      `json:"skipped_missing"`
	ConflictSessionIDs []string `json:"conflict_session_ids,omitempty"`
}

func snapshotOfSeen(ss *SeenSession) SeenSessionSnapshot {
	return SeenSessionSnapshot{ss.SessionClass, ss.SessionClassReason, ss.FirstMsgOrigin, ss.FirstMsgRelay, ss.ByPersona, ss.Last}
}

// SessionBackfillAudit is a strictly content-free audit row (no quote, title,
// cwd, or message body) emitted whenever a SeenSession's class or ByPersona changes.
type SessionBackfillAudit struct {
	SessionID    string             `json:"session_id"`
	OldClass     entry.SessionClass `json:"old_class,omitempty"`
	NewClass     entry.SessionClass `json:"new_class,omitempty"`
	OldByPersona bool               `json:"old_by_persona,omitempty"`
	NewByPersona bool               `json:"new_by_persona,omitempty"`
	Reason       string             `json:"reason"`
}

// SessionBackfillReport summarizes one historical SeenSessions backfill pass without
// exposing any user content, titles, paths, or message bodies.
type SessionBackfillReport struct {
	DryRun             bool                    `json:"dry_run"`
	VersionFrom        int                     `json:"version_from"`
	VersionTo          int                     `json:"version_to"`
	Scanned            int                     `json:"scanned"`
	Updated            int                     `json:"updated"`
	CorrectedFromValid int                     `json:"corrected_from_valid"` // sessions that already held a valid SessionClass and were corrected
	ByTransition       map[string]int          `json:"by_transition,omitempty"`
	ByReason           map[string]int          `json:"by_reason,omitempty"`
	Audits             []SessionBackfillAudit  `json:"audits,omitempty"`
	Journal            *SessionBackfillJournal `json:"-"`
	OwnerQuotesDefault entry.OwnerQuoteCounts  `json:"owner_quotes_default"`
	OwnerQuotesStrict  entry.OwnerQuoteCounts  `json:"owner_quotes_strict"`
}

// BackfillSeenSessions runs the historical session-level backfill over
// st.SeenSessions.
//
// Invariants:
//   - NEVER mutates st.Entries or any entry.Evidence row.
//   - NEVER bumps st.Version (only updates st.SessionBackfillVersion when !DryRun).
//   - CAN correct sessions that already hold a valid but mislabeled SessionClass
//     (for example legacy migrate_v05 "direct_human" sessions backed by strong
//     automated signals, or false "dispatched_task" rows revoked by authoritative
//     platform origin or explicit override).
//   - Strictly idempotent and dry-run safe (zero state mutation when DryRun==true).
//   - Content-free report and audits (zero quotes, titles, or bodies).
func BackfillSeenSessions(st *State, opts SessionBackfillOptions) SessionBackfillReport {
	rep := SessionBackfillReport{
		DryRun:       opts.DryRun,
		ByTransition: map[string]int{},
		ByReason:     map[string]int{},
	}
	if st == nil {
		return rep
	}
	rep.VersionFrom = st.SessionBackfillVersion
	rep.VersionTo = st.SessionBackfillVersion

	// Operate on a shadow copy of SeenSessions during dry-run so we can compute
	// exact post-backfill bucketed owner-quote counts without mutating st.
	workSessions := st.SeenSessions
	if opts.DryRun {
		workSessions = make(map[string]*SeenSession, len(st.SeenSessions))
		for k, v := range st.SeenSessions {
			if v != nil {
				cp := *v
				workSessions[k] = &cp
			}
		}
	}

	keys := make([]string, 0, len(workSessions))
	for k := range workSessions {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var journalEntries []SessionBackfillJournalEntry
	for _, sid := range keys {
		ss := workSessions[sid]
		if ss == nil {
			continue
		}
		rep.Scanned++
		obs, old := opts.Observations[sid], *ss
		changed, reason := applySessionBackfillOne(sid, ss, obs, opts.Rules)
		if !changed {
			continue
		}
		rep.Updated++
		if old.SessionClass.Valid() && old.SessionClass != ss.SessionClass {
			rep.CorrectedFromValid++
		}
		rep.ByTransition[sessionClassLabel(old.SessionClass)+"->"+sessionClassLabel(ss.SessionClass)]++
		if reason != "" {
			rep.ByReason[reason]++
		}
		if old.SessionClass != ss.SessionClass || old.ByPersona != ss.ByPersona {
			rep.Audits = append(rep.Audits, SessionBackfillAudit{
				SessionID: sid, OldClass: old.SessionClass, NewClass: ss.SessionClass,
				OldByPersona: old.ByPersona, NewByPersona: ss.ByPersona, Reason: reason,
			})
		}
		if beforeSnap, afterSnap := snapshotOfSeen(&old), snapshotOfSeen(ss); beforeSnap != afterSnap {
			journalEntries = append(journalEntries, SessionBackfillJournalEntry{SessionID: sid, Before: beforeSnap, After: afterSnap})
		}
	}

	if rep.VersionTo < CurrentSessionBackfillVersion {
		rep.VersionTo = CurrentSessionBackfillVersion
	}
	if !opts.DryRun {
		st.SessionBackfillVersion = rep.VersionTo
	}
	if len(journalEntries) > 0 {
		raw, _ := json.Marshal(journalEntries)
		sum := sha256.Sum256(raw)
		rep.Journal = &SessionBackfillJournal{
			Version: 1, VersionFrom: rep.VersionFrom, VersionTo: rep.VersionTo,
			SHA256: hex.EncodeToString(sum[:]), Entries: journalEntries,
		}
	}

	// Compute bucketed owner-quote counts over live entries using the post-backfill SeenSessions view.
	view := &State{SeenSessions: workSessions}
	rep.OwnerQuotesDefault, rep.OwnerQuotesStrict = countStateOwnerQuotes(st, view.QuoteHintLookup())

	if len(rep.ByTransition) == 0 {
		rep.ByTransition = nil
	}
	if len(rep.ByReason) == 0 {
		rep.ByReason = nil
	}
	return rep
}

func sessionClassLabel(c entry.SessionClass) string {
	if c == "" {
		return "unclassified"
	}
	return string(c)
}

func isExplicitOverrideBackfillReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return r == "explicit_override" || strings.HasPrefix(r, "explicit_override:")
}

func isProtectedBackfillReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return isExplicitOverrideBackfillReason(r) || r == "platform_started_by_persona_false_user_first"
}

func normalizeBackfillOverrideReason(reason string) string {
	r := strings.TrimSpace(reason)
	if r == "" || r == "explicit_override" {
		return "explicit_override"
	}
	if strings.HasPrefix(r, "explicit_override:") {
		return r
	}
	return "explicit_override:" + r
}

func applySessionBackfillOne(sid string, ss *SeenSession, obs SessionBackfillObservation, rules *entry.SessionProvenanceRules) (bool, string) {
	before := *ss
	prevProtected := isProtectedBackfillReason(before.SessionClassReason)
	prevProtectedHuman := prevProtected && !before.ByPersona &&
		before.SessionClass != entry.SessionDispatchedTask &&
		before.SessionClass != entry.SessionScheduled

	// 1. Copy observational metadata (cwd, first_msg_origin, first_msg_relay) when supplied.
	if cwd := strings.TrimSpace(obs.Cwd); cwd != "" && ss.Cwd == "" {
		ss.Cwd = cwd
	}
	obsOrigin := strings.TrimSpace(obs.FirstMsgOrigin)
	hasFirstText := strings.TrimSpace(obs.FirstMsgText) != ""
	obsRelay := strings.TrimSpace(obs.FirstMsgRelay)
	if obsRelay == "" && hasFirstText {
		obsRelay = relay.FirstMsgRelayTag(obs.FirstMsgText)
	}
	if !prevProtectedHuman || obs.ExplicitOverride {
		if obsOrigin != "" && (ss.FirstMsgOrigin == "" || hasFirstText || obs.HasAuthoritativeOrigin || obs.ExplicitOverride) {
			ss.FirstMsgOrigin = obsOrigin
		}
		if hasFirstText {
			ss.FirstMsgRelay = obsRelay
		} else if obsRelay != "" && (ss.FirstMsgRelay == "" || (obsRelay == relay.RelayPersonaStrong && ss.FirstMsgRelay != relay.RelayPersonaStrong)) {
			ss.FirstMsgRelay = obsRelay
		}
	}

	effOrigin := strings.ToLower(strings.TrimSpace(ss.FirstMsgOrigin))
	if obsOrigin != "" {
		effOrigin = strings.ToLower(obsOrigin)
	}
	effRelay := strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay))
	if hasFirstText || obsRelay != "" {
		effRelay = strings.ToLower(obsRelay)
	}

	var reason string

	// 2. Explicit operator/supervisor override always wins (correction exit 1).
	if obs.ExplicitOverride {
		reason = normalizeBackfillOverrideReason(obs.ExplicitReason)
		ss.SessionClass = obs.ExplicitClass
		ss.ByPersona = obs.ExplicitByPersona
		ss.SessionClassReason = reason
		if !ss.ByPersona && ss.SessionClass != entry.SessionDispatchedTask && ss.SessionClass != entry.SessionScheduled {
			if strings.EqualFold(strings.TrimSpace(ss.FirstMsgOrigin), "notice") {
				ss.FirstMsgOrigin = ""
			}
			if r := strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay)); r == relay.RelayPersonaStrong || r == relay.Persona {
				ss.FirstMsgRelay = ""
			}
		}
		return *ss != before, reason
	}

	// 3. Authoritative platform origin started_by_persona=false + user first message (correction exit 2).
	if !isExplicitOverrideBackfillReason(before.SessionClassReason) &&
		obs.HasAuthoritativeOrigin && !obs.StartedByPersona &&
		effOrigin == "user" && effRelay != relay.RelayPersonaStrong && effRelay != relay.Persona {
		hadAutomatedSignal := before.ByPersona ||
			before.SessionClass == entry.SessionDispatchedTask ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgOrigin), "notice") ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgRelay), relay.RelayPersonaStrong) ||
			strings.EqualFold(strings.TrimSpace(before.FirstMsgRelay), relay.Persona)
		if hadAutomatedSignal {
			ss.ByPersona = false
			ss.FirstMsgOrigin = "user"
			if r := strings.ToLower(strings.TrimSpace(ss.FirstMsgRelay)); r == relay.RelayPersonaStrong || r == relay.Persona {
				ss.FirstMsgRelay = ""
			}
			newCls := obs.SuggestedClass
			if newCls == entry.SessionDispatchedTask {
				newCls = ""
			}
			ss.SessionClass = newCls
			reason = "platform_started_by_persona_false_user_first"
			ss.SessionClassReason = reason
			return *ss != before, reason
		}
	}

	// Protected corrected sessions must not be reverted by subsequent non-override strong signals.
	if prevProtected {
		ss.ByPersona = before.ByPersona
		ss.SessionClass = before.SessionClass
		ss.SessionClassReason = before.SessionClassReason
		if prevProtectedHuman {
			ss.FirstMsgOrigin = before.FirstMsgOrigin
			ss.FirstMsgRelay = before.FirstMsgRelay
		}
		if *ss == before {
			return false, ""
		}
		return true, "metadata_enriched"
	}

	// 4. Unified structural classification shared with live collection and legacy migration.
	if obs.HasAuthoritativeOrigin && obs.StartedByPersona {
		ss.ByPersona = true
	}
	cls, structReason := entry.ClassifySessionStructural(entry.SessionStructuralInput{
		SessionID:      sid,
		Title:          ss.Title,
		Project:        ss.Project,
		Cwd:            ss.Cwd,
		FirstMsgOrigin: effOrigin,
		FirstMsgRelay:  effRelay,
		ByPersona:      ss.ByPersona,
	}, rules)
	if obs.HasAuthoritativeOrigin && obs.StartedByPersona && cls == entry.SessionDispatchedTask {
		structReason = "platform_registry"
	}
	isLegacyUnverifiedDH := before.SessionClass == entry.SessionDirectHuman &&
		(before.SessionClassReason == "" || before.SessionClassReason == "direct_human")
	switch {
	case cls == entry.SessionScheduled:
		if ss.SessionClass != entry.SessionScheduled || ss.SessionClassReason == "" {
			ss.SessionClass, ss.SessionClassReason, reason = cls, structReason, structReason
		}
	case cls == entry.SessionDispatchedTask || cls == entry.SessionMetaDev:
		if ss.SessionClass != entry.SessionScheduled && (ss.SessionClass != cls || ss.SessionClassReason == "") {
			ss.SessionClass, ss.SessionClassReason, reason = cls, structReason, structReason
		}
	case cls == entry.SessionDirectHuman && structReason == "legacy_personal_flow_space":
		// Structural-only personal flow restoration: old unstructural meta_dev/coding_agent/empty does not block.
		if before.SessionClass != entry.SessionDispatchedTask && before.SessionClass != entry.SessionScheduled &&
			(ss.SessionClass != entry.SessionDirectHuman || ss.SessionClassReason == "") {
			ss.SessionClass, ss.SessionClassReason, reason = cls, structReason, structReason
		}
	case isLegacyUnverifiedDH:
		ss.SessionClass, ss.SessionClassReason, reason = cls, structReason, structReason
	}

	if *ss == before {
		return false, ""
	}
	if reason == "" {
		reason = "metadata_enriched"
	}
	return true, reason
}

// RollbackSeenSessions reverts a previous backfill journal using per-session CAS checks:
// sessions modified online since backfill are skipped and listed in ConflictSessionIDs.
func RollbackSeenSessions(st *State, journal SessionBackfillJournal, dryRun bool) SessionRollbackReport {
	rep := SessionRollbackReport{DryRun: dryRun, JournalEntries: len(journal.Entries)}
	if st == nil {
		return rep
	}
	for _, je := range journal.Entries {
		ss := st.SeenSessions[je.SessionID]
		if ss == nil {
			rep.SkippedMissing++
			continue
		}
		switch snapshotOfSeen(ss) {
		case je.After:
			if !dryRun {
				ss.SessionClass, ss.SessionClassReason = je.Before.SessionClass, je.Before.SessionClassReason
				ss.FirstMsgOrigin, ss.FirstMsgRelay, ss.ByPersona = je.Before.FirstMsgOrigin, je.Before.FirstMsgRelay, je.Before.ByPersona
			}
			rep.Restored++
		case je.Before:
			rep.AlreadyRolledBack++
		default:
			rep.SkippedConflict++
			rep.ConflictSessionIDs = append(rep.ConflictSessionIDs, je.SessionID)
		}
	}
	if !dryRun && rep.Restored > 0 && rep.SkippedConflict == 0 && st.SessionBackfillVersion == journal.VersionTo {
		st.SessionBackfillVersion = journal.VersionFrom
	}
	sort.Strings(rep.ConflictSessionIDs)
	return rep
}

func countStateOwnerQuotes(st *State, lookup entry.SessionHintLookup) (defCounts, strictCounts entry.OwnerQuoteCounts) {
	if st == nil {
		return
	}
	st.ForEachEntryEvidence(
		func(e *entry.Entry) bool { return e.Live() },
		func(_ *entry.Entry, evs []entry.Evidence) {
			for _, ev := range evs {
				hint := entry.LookupSessionHint(lookup, ev.Ref)
				defCounts.Add(entry.ClassifyOwnerQuote(ev, hint, entry.ProfileDefault))
				strictCounts.Add(entry.ClassifyOwnerQuote(ev, hint, entry.ProfileStrict))
			}
		},
	)
	return defCounts, strictCounts
}
