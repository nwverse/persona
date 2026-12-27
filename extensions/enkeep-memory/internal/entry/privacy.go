package entry

import (
	"math/bits"
	"slices"
	"strings"
)

// PrivacyTier is the closed privacy classification shared across all exits.
// Zero value (PrivacyUnset) is ALWAYS denied by AllowInScene so unclassified items fail closed.
type PrivacyTier uint8

const (
	PrivacyUnset PrivacyTier = iota
	PrivacyWorkOrGeneral
	PrivacyOwnerLife
	PrivacyOwnerHealth
)

func MaxPrivacyTier(a, b PrivacyTier) PrivacyTier {
	if a > b {
		return a
	}
	return b
}

// Closed set of canonical platform caller scenes (empty/unrecognized fail closed).
const (
	SceneOwnerMain         = "owner_main"
	SceneOwnerLeader       = "owner_leader"
	SceneOwnerPrivateSpace = "owner_private_space"
	SceneWorkSpace         = "work_space"
	SceneDevAgentHandoff   = "dev_agent_handoff"
	SceneOutward           = "outward"
	SceneLockscreenPush    = "lockscreen_push"
	SceneThirdPartyExt     = "third_party_ext"
)

// InjectMode distinguishes automatic per-turn standing injection from on-demand recall/reads.
type InjectMode uint8

const (
	InjectOnDemand InjectMode = iota
	InjectStanding
)

// LegacyFallbackForVersion reports whether stock relabeling (#43227) has not yet completed.
func LegacyFallbackForVersion(relabelVer int) bool { return relabelVer < 1 }

// PrivacyInput holds all inputs to the single ClassifyPrivacy entry point.
type PrivacyInput struct {
	Domain, PortraitDim         string
	Categories, OriginSpaces    []string
	WorkMethod, GuardrailExempt bool
	LegacyHealthFallback        bool     // derived from State.DomainRelabelVersion < 1
	Texts, Entities             []string // populated ONLY by memory.recall when LegacyHealthFallback is true
}

// SceneRequest carries the caller-side context for AllowInScene.
type SceneRequest struct {
	CallerScene, Domain            string
	IsOwnerPrivateSpace, AllowLife bool
	AuthorizedTiers                []string
	Mode                           InjectMode
}

var (
	healthTagExact = map[string]bool{
		"health": true, "medical": true, "clinical": true, "medical_clinic": true,
		"symptom": true, "diagnos": true, "health_lifestyle": true, "健康": true, "医疗": true,
	}
	lifeCatExact = map[string]bool{
		"finance": true, "relationships": true, "relationship": true, "emotion": true, "legal_id": true,
		"legal": true, "family": true, "personal": true, "life": true,
		"spouse": true, "wife": true, "husband": true, "parent": true, "child": true,
		"sibling": true, "brother": true, "sister": true, "relative": true, "friend": true, "alumni": true,
		"family_of": true, "spouse_of": true, "wife_of": true, "husband_of": true, "parent_of": true,
		"child_of": true, "sibling_of": true, "brother_of": true, "sister_of": true, "relative_of": true,
		"friend_of": true, "alumni_of": true, "personal_of": true,
		"财务": true, "金融": true, "关系": true, "情感": true, "情绪": true, "证件": true, "家庭": true, "生活": true, "私人": true,
	}
	healthSpaceASCII = map[string]bool{"health": true, "medical": true, "clinical": true}
	healthSpaceCJK   = []string{"健康", "医疗"}
	lifeSpaceASCII   = map[string]bool{"life": true, "personal": true, "family": true, "visa": true, "private": true}
	lifeSpaceCJK     = []string{"生活", "私人", "家庭"}

	// Pre-relabel transitional health-text guard (12 ASCII + 8 CJK markers; body text scanned ONLY in memory.recall while DomainRelabelVersion < 1).
	healthASCIIMarkers = []string{
		"apple health", "blood pressure", "heart rate", "resting heart", "blood oxygen", "medication",
		"prescription", "clinic visit", "medical record", "sleep stage", "biometric", "diagnosis",
	}
	healthCJKTextMarkers = []string{
		"心率", "血氧", "血压", "医疗",
		"医院", "吃药", "睡眠分期", "慢性病",
	}
	healthTextFirstByte, healthTextSecondByte [256]uint32
)

func init() {
	for i, kw := range healthASCIIMarkers {
		bit := uint32(1) << uint(i)
		healthTextFirstByte[kw[0]] |= bit
		healthTextFirstByte[kw[0]-('a'-'A')] |= bit
		healthTextSecondByte[kw[1]] |= bit
		healthTextSecondByte[kw[1]-('a'-'A')] |= bit
	}
	for i, kw := range healthCJKTextMarkers {
		bit := uint32(1) << (uint(len(healthASCIIMarkers)) + uint(i))
		healthTextFirstByte[kw[0]] |= bit
		healthTextSecondByte[kw[1]] |= bit
	}
}

func hasPrefixHealthMarkerFold(s, lower string) bool {
	if len(s) < len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		c := s[i]
		if lower[i] == ' ' {
			if c != ' ' && c != '-' && c != '_' {
				return false
			}
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// MatchesLegacyHealthText reports whether hay hits the pre-relabel health markers.
func MatchesLegacyHealthText(hay string) bool {
	n, nASCII := len(hay), len(healthASCIIMarkers)
	for i := 0; i < n-5; i++ {
		for mask := healthTextFirstByte[hay[i]] & healthTextSecondByte[hay[i+1]]; mask != 0; mask &= mask - 1 {
			tz := bits.TrailingZeros32(mask)
			if tz < nASCII && hasPrefixHealthMarkerFold(hay[i+2:], healthASCIIMarkers[tz][2:]) {
				return true
			}
			if tz >= nASCII && strings.HasPrefix(hay[i+2:], healthCJKTextMarkers[tz-nASCII][2:]) {
				return true
			}
		}
	}
	return false
}

func matchesSpaceToken(sp string, asciiExact map[string]bool, cjkTokens []string) bool {
	s := strings.ToLower(strings.TrimSpace(sp))
	if s == "" {
		return false
	}
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == ':' || r == ' ' || r == '\t'
	}) {
		if asciiExact[seg] {
			return true
		}
	}
	for _, tok := range cjkTokens {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

func IsHealthTag(s string) bool { return healthTagExact[strings.ToLower(strings.TrimSpace(s))] }

func IsKnownPublicDomain(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", Work, General, "workspace":
		return true
	}
	return false
}

// BaseEntryID strips any trailing "@ref" / "@ref@day" sighting suffix from a backing ID.
func BaseEntryID(raw string) string {
	s := strings.TrimSpace(raw)
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// PortraitBackingIDs filters out self/ledger-ref link tokens (claimID, ledgerRef) that
// portrait/build.go prepends to Claim.EvidenceIDs so ClassifyBackingIDs inspects only store entry IDs.
func PortraitBackingIDs(evidenceIDs []string, claimID, ledgerRef string) []string {
	cid, lref := BaseEntryID(claimID), BaseEntryID(ledgerRef)
	return slices.DeleteFunc(slices.Clone(evidenceIDs), func(raw string) bool {
		b := BaseEntryID(raw)
		return b == "" || (cid != "" && b == cid) || (lref != "" && b == lref)
	})
}

func isUnknownBackingEntry(e *Entry) bool {
	return e == nil || e.Deleted || (len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong")
}

// ClassifyPrivacy is the SINGLE privacy classification entry point across all exits.
func ClassifyPrivacy(in PrivacyInput) PrivacyTier {
	tier := PrivacyWorkOrGeneral
	switch strings.ToLower(strings.TrimSpace(in.PortraitDim)) {
	case PortraitDimHealthLifestyle:
		return PrivacyOwnerHealth
	case PortraitDimNonWorkInterests, PortraitDimEmotionStress, PortraitDimRelationshipsFamily, PortraitDimFinanceLegal:
		tier = PrivacyOwnerLife
	}
	domTrim := strings.TrimSpace(in.Domain)
	knownPublic := IsKnownPublicDomain(domTrim)
	explicitDomain := domTrim != "" && !strings.EqualFold(domTrim, General)
	// Transitional pre-relabel OriginSpaces guard (delete with LegacyHealthFallback once #43227 finishes).
	useHealthOriginSpace := !strings.EqualFold(domTrim, Work) || in.LegacyHealthFallback
	useLifeOriginSpace := !explicitDomain || in.LegacyHealthFallback
	if (!knownPublic && IsHealthTag(domTrim)) ||
		slices.ContainsFunc(in.Categories, IsHealthTag) ||
		(useHealthOriginSpace && slices.ContainsFunc(in.OriginSpaces, func(sp string) bool { return matchesSpaceToken(sp, healthSpaceASCII, healthSpaceCJK) })) {
		return PrivacyOwnerHealth
	}
	if !knownPublic ||
		slices.ContainsFunc(in.Categories, func(c string) bool {
			low := strings.ToLower(strings.TrimSpace(c))
			return low != "" && (CategoryOf(low) != "" || lifeCatExact[low])
		}) ||
		(useLifeOriginSpace && !in.WorkMethod && slices.ContainsFunc(in.OriginSpaces, func(sp string) bool { return matchesSpaceToken(sp, lifeSpaceASCII, lifeSpaceCJK) })) {
		tier = PrivacyOwnerLife
	}
	if in.LegacyHealthFallback && !in.GuardrailExempt {
		for _, group := range [][]string{{in.Domain}, in.OriginSpaces, in.Categories, in.Entities, in.Texts} {
			if slices.ContainsFunc(group, func(s string) bool { return len(s) >= 6 && MatchesLegacyHealthText(s) }) {
				return PrivacyOwnerHealth
			}
		}
	}
	return tier
}

// EntryPrivacyCategories returns e's effective category tokens, honoring CatsRemoved and GuardrailExempt.
func EntryPrivacyCategories(e *Entry) []string {
	if e == nil {
		return nil
	}
	exempt := IsGuardrailExempt(e) && CanExemptGuardrail(e)
	var out []string
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || slices.Contains(e.CatsRemoved, raw) {
			return
		}
		tok := raw
		if canon := CategoryOf(raw); canon != "" {
			if slices.Contains(e.CatsRemoved, canon) {
				return
			}
			tok = canon
		}
		if !slices.Contains(out, tok) {
			out = append(out, tok)
		}
	}
	for _, c := range e.Categories {
		if !exempt || c.By == ByUser {
			add(c.Name)
		}
	}
	if !exempt {
		add(e.Sensitive)
	}
	return out
}

func classifySingleEntry(e *Entry, relabelVer int, scanRecallText bool, extraEntities []string) PrivacyTier {
	if e == nil {
		return PrivacyUnset
	}
	exempt := IsGuardrailExempt(e) && CanExemptGuardrail(e)
	legacy := LegacyFallbackForVersion(relabelVer) && !exempt
	var spaces, texts, ents []string
	if sp := strings.TrimSpace(e.OriginSpace); sp != "" && !exempt {
		spaces = []string{sp}
	}
	if scanRecallText && legacy {
		texts = []string{e.Text, e.Choice, e.Situation, e.Object, e.Pitfall, e.Fix, e.TaskHint, e.Impact.Action, e.Impact.Moment}
		if e.Commitment != nil {
			texts = append(texts, e.Commitment.What)
		}
		if e.User != nil {
			texts = append(texts, e.User.Text)
		}
		texts = append(append(texts, e.Steps...), e.AntiPatterns...)
		ents = []string{e.ID, e.OriginSpace, e.OriginVersion, e.Type, e.Subject, e.Target, e.Object, e.Impact.Object, e.WorkflowKind, e.LedgerRef, e.First, e.Last, e.Updated}
		for _, sc := range e.Scopes {
			ents = append(ents, sc.Name)
		}
		ents = append(ents, extraEntities...)
	}
	return ClassifyPrivacy(PrivacyInput{
		Domain: e.Domain, Categories: EntryPrivacyCategories(e), OriginSpaces: spaces,
		WorkMethod: IsWorkMethodFacet(e.Facet), GuardrailExempt: exempt,
		LegacyHealthFallback: legacy, Texts: texts, Entities: ents,
	})
}

func classifyEntryWithMembers(entries map[string]*Entry, e *Entry, relabelVer int, scanRecallText bool, extraEntities []string, hasColdTier bool) PrivacyTier {
	tier := classifySingleEntry(e, relabelVer, scanRecallText, extraEntities)
	if e == nil || entries == nil || tier == PrivacyOwnerHealth {
		return tier
	}
	var missingHot bool
	for _, mid := range e.Members {
		m := entries[mid]
		if m == nil {
			missingHot = true
			continue
		}
		if m.Live() {
			if tier = MaxPrivacyTier(tier, classifySingleEntry(m, relabelVer, scanRecallText, nil)); tier == PrivacyOwnerHealth {
				return PrivacyOwnerHealth
			}
		}
	}
	if missingHot {
		if e.MemberSummary.ColdPrivacyReady() {
			tier = MaxPrivacyTier(tier, e.MemberSummary.ColdMaxPrivacy)
		} else if e.MemberSummary != nil || hasColdTier {
			tier = MaxPrivacyTier(tier, PrivacyOwnerLife)
		}
	}
	return tier
}

func ClassifyEntryInMap(entries map[string]*Entry, e *Entry, relabelVer int) PrivacyTier {
	return classifyEntryWithMembers(entries, e, relabelVer, false, nil, false)
}

func ClassifyEntryInMapWithCold(entries map[string]*Entry, e *Entry, relabelVer int, hasColdTier bool) PrivacyTier {
	return classifyEntryWithMembers(entries, e, relabelVer, false, nil, hasColdTier)
}

func ClassifyEntryForRecall(entries map[string]*Entry, e *Entry, relabelVer int, extraEntities []string) PrivacyTier {
	return classifyEntryWithMembers(entries, e, relabelVer, true, extraEntities, false)
}

func ClassifyBackingIDs(entries map[string]*Entry, ids []string, relabelVer int, anyWorkAllowed bool) PrivacyTier {
	return ClassifyBackingIDsWithLookup(entries, nil, ids, relabelVer, anyWorkAllowed)
}

func ClassifyBackingIDsWithLookup(entries map[string]*Entry, lookup func(string) *Entry, ids []string, relabelVer int, anyWorkAllowed bool) PrivacyTier {
	if (entries == nil && lookup == nil) || len(ids) == 0 {
		return PrivacyOwnerLife
	}
	var coveredByHot map[string]bool
	for _, raw := range ids {
		if src := entries[BaseEntryID(raw)]; src != nil && len(src.Members) > 0 && src.MemberSummary.ColdPrivacyReady() {
			if coveredByHot == nil {
				coveredByHot = make(map[string]bool, len(src.Members))
			}
			for _, mid := range src.Members {
				coveredByHot[mid] = true
			}
		}
	}
	var checked int
	var hasWork, hasUnknown bool
	strictest, hasCold := PrivacyUnset, lookup != nil
	for _, raw := range ids {
		id := BaseEntryID(raw)
		if id == "" {
			continue
		}
		src := entries[id]
		if src == nil && coveredByHot[id] {
			continue
		}
		if src == nil && lookup != nil {
			src = lookup(id)
		}
		checked++
		if isUnknownBackingEntry(src) {
			hasUnknown = true
			continue
		}
		st := classifyEntryWithMembers(entries, src, relabelVer, false, nil, hasCold)
		strictest = MaxPrivacyTier(strictest, st)
		hasWork = hasWork || st == PrivacyWorkOrGeneral
	}
	if checked == 0 {
		return PrivacyOwnerLife
	}
	if anyWorkAllowed {
		if hasWork {
			return PrivacyWorkOrGeneral
		}
		return MaxPrivacyTier(PrivacyOwnerLife, strictest)
	}
	if hasUnknown || strictest == PrivacyUnset {
		return MaxPrivacyTier(PrivacyOwnerLife, strictest)
	}
	return strictest
}

func PrivacyTierToWireDomain(rawDomain string, tier PrivacyTier) string {
	if tier == PrivacyOwnerHealth {
		return Health
	}
	if tier == PrivacyOwnerLife {
		return Life
	}
	if d := strings.ToLower(strings.TrimSpace(rawDomain)); d == Work || d == "workspace" {
		return Work
	}
	return General
}

// AllowInScene is the SINGLE scene-authorization gate shared across all exits.
func AllowInScene(tier PrivacyTier, req SceneRequest) bool {
	if tier == PrivacyUnset {
		return false
	}
	if req.Mode == InjectStanding {
		return tier == PrivacyWorkOrGeneral
	}
	if tier == PrivacyWorkOrGeneral {
		return true
	}
	if !req.AllowLife {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(req.Domain)) {
	case "", General:
	case Life, "personal":
		if tier != PrivacyOwnerLife {
			return false
		}
	case Health:
		if tier != PrivacyOwnerHealth {
			return false
		}
	default:
		return false
	}
	sc := strings.ToLower(strings.TrimSpace(req.CallerScene))
	if sc == "" {
		return req.IsOwnerPrivateSpace && tier == PrivacyOwnerLife
	}
	if sc == SceneOwnerMain || sc == SceneOwnerLeader || sc == SceneOwnerPrivateSpace {
		return true
	}
	if sc == SceneThirdPartyExt {
		want := Life
		if tier == PrivacyOwnerHealth {
			want = Health
		}
		return slices.ContainsFunc(req.AuthorizedTiers, func(a string) bool { return strings.EqualFold(strings.TrimSpace(a), want) })
	}
	return false
}

// ReconcileDomain merges two domain tags without silently downgrading health or life to work.
func ReconcileDomain(cur, incoming string, workMethod bool) string {
	c, inc := strings.ToLower(strings.TrimSpace(cur)), strings.ToLower(strings.TrimSpace(incoming))
	if c == Health || inc == Health {
		return Health
	}
	if c == Life || (!workMethod && inc == Life) {
		return Life
	}
	return Work
}
