package entry

import "strings"

// PrivacyTier is the closed three-tier privacy classification shared across extraction,
// consolidation, standing, recall, explicit expansion, and live inverted-index partitioning.
// Derived strictly from structured fields (Domain, Categories, OriginSpaces).
type PrivacyTier uint8

const (
	PrivacyWorkOrGeneral PrivacyTier = iota
	PrivacyOwnerLife
	PrivacyOwnerHealth
)

// CallerScene is the closed set of platform caller scenes controlling on-demand access
// to life and health memories. Empty/unrecognized scenes fail closed to SceneWorkSpace
// (with a narrow backward-compatible bridge for legacy Hubs sending IsOwnerPrivateSpace).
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

// InjectMode distinguishes automatic per-turn standing injection from on-demand recall/expansion.
type InjectMode uint8

const (
	InjectOnDemand InjectMode = iota
	InjectStanding
)

// ValidCallerScene reports whether s is one of the 8 canonical caller scenes.
func ValidCallerScene(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case SceneOwnerMain, SceneOwnerLeader, SceneOwnerPrivateSpace,
		SceneWorkSpace, SceneDevAgentHandoff, SceneOutward, SceneLockscreenPush, SceneThirdPartyExt:
		return true
	}
	return false
}

// PrivacyInput holds the structured fields used by ClassifyPrivacy.
type PrivacyInput struct {
	Domain       string
	Categories   []string
	OriginSpaces []string
	WorkMethod   bool
}

// SceneRequest carries the caller-side context for AllowInScene.
type SceneRequest struct {
	CallerScene         string
	Domain              string
	IsOwnerPrivateSpace bool
	AuthorizedTiers     []string
	Mode                InjectMode
	AllowLife           bool
}

var (
	healthTagASCII = []string{"health", "medical", "clinical", "symptom", "diagnos"}
	healthTagCJK   = []string{"健康", "医疗"}
	lifeCatASCII   = []string{
		"finance", "relationship", "emotion", "legal_id", "legal", "family", "personal",
		"spouse", "wife", "husband", "parent", "child", "sibling", "brother", "sister",
		"relative", "friend", "alumni", "non_work_interests",
	}
	lifeSpaceASCII = []string{"life", "personal", "family", "visa", "private"}
	lifeTagCJK     = []string{
		"财务", "金融", "关系", "情感",
		"情绪", "证件", "家庭", "生活", "私人",
	}
)

func hasAnyFoldOrCJK(s string, ascii, cjk []string) bool {
	if s == "" {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(s))
	for _, tok := range ascii {
		if strings.Contains(low, tok) {
			return true
		}
	}
	for _, tok := range cjk {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

// IsHealthTag reports whether a structured domain, space, or category tag denotes health.
func IsHealthTag(s string) bool { return hasAnyFoldOrCJK(s, healthTagASCII, healthTagCJK) }

// IsPersonalSpaceTag reports whether a structured origin space denotes a personal/life space.
func IsPersonalSpaceTag(s string) bool { return hasAnyFoldOrCJK(s, lifeSpaceASCII, lifeTagCJK) }

// IsKnownPublicDomain reports whether raw is empty or a known non-private domain.
func IsKnownPublicDomain(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", Work, General, "workspace":
		return true
	}
	return false
}

// ClassifyPrivacy is the single structured-field classifier:
// Health (domain/space/category) > Life (non-public domain, sensitive category, or personal space) > WorkOrGeneral.
func ClassifyPrivacy(in PrivacyInput) PrivacyTier {
	knownPublic := IsKnownPublicDomain(in.Domain)
	if !knownPublic && IsHealthTag(in.Domain) {
		return PrivacyOwnerHealth
	}
	for _, sp := range in.OriginSpaces {
		if sp != "" && IsHealthTag(sp) {
			return PrivacyOwnerHealth
		}
	}
	for _, c := range in.Categories {
		if c != "" && IsHealthTag(c) {
			return PrivacyOwnerHealth
		}
	}
	if !knownPublic {
		return PrivacyOwnerLife
	}
	for _, c := range in.Categories {
		if c != "" && (CategoryOf(c) != "" || hasAnyFoldOrCJK(c, lifeCatASCII, lifeTagCJK)) {
			return PrivacyOwnerLife
		}
	}
	if !in.WorkMethod {
		for _, sp := range in.OriginSpaces {
			if sp != "" && IsPersonalSpaceTag(sp) {
				return PrivacyOwnerLife
			}
		}
	}
	return PrivacyWorkOrGeneral
}

// ClassifyEntryOwnPrivacy classifies one Entry from its own structured fields.
func ClassifyEntryOwnPrivacy(e *Entry) PrivacyTier {
	if e == nil {
		return PrivacyWorkOrGeneral
	}
	var spaces []string
	if sp := strings.TrimSpace(e.OriginSpace); sp != "" && !(IsGuardrailExempt(e) && CanExemptGuardrail(e)) {
		spaces = []string{sp}
	}
	return ClassifyPrivacy(PrivacyInput{
		Domain: e.Domain, Categories: e.Cats(), OriginSpaces: spaces, WorkMethod: IsWorkMethodFacet(e.Facet),
	})
}

// PrivacyTierToWireDomain maps a raw domain and PrivacyTier to the closed wire domain.
func PrivacyTierToWireDomain(rawDomain string, tier PrivacyTier) string {
	switch tier {
	case PrivacyOwnerHealth:
		return Health
	case PrivacyOwnerLife:
		return Life
	default:
		if d := strings.ToLower(strings.TrimSpace(rawDomain)); d == Work || d == "workspace" {
			return Work
		}
		return General
	}
}

// AllowInScene is the single scene-authorization gate shared by standing, memory.entries,
// recall, explicit expansion, and live inverted-index partitioning.
func AllowInScene(tier PrivacyTier, req SceneRequest) bool {
	if req.Mode == InjectStanding {
		return tier == PrivacyWorkOrGeneral
	}
	if tier == PrivacyWorkOrGeneral {
		return true
	}
	if !req.AllowLife {
		return false
	}
	dom := strings.ToLower(strings.TrimSpace(req.Domain))
	if dom == Work || dom == "workspace" {
		return false
	}
	domainOK := dom == "" || dom == General || dom == Life || dom == "personal" || dom == Health
	if sc := strings.ToLower(strings.TrimSpace(req.CallerScene)); sc != "" {
		switch sc {
		case SceneOwnerMain, SceneOwnerLeader, SceneOwnerPrivateSpace:
			return domainOK
		case SceneThirdPartyExt:
			if !domainOK {
				return false
			}
			want := Life
			if tier == PrivacyOwnerHealth {
				want = Health
			}
			for _, a := range req.AuthorizedTiers {
				if strings.EqualFold(strings.TrimSpace(a), want) {
					return true
				}
			}
			return false
		default:
			return false // work_space, dev_agent_handoff, outward, lockscreen_push, unknown fail closed
		}
	}
	// Legacy Hub bridge: absent caller_scene fails closed unless IsOwnerPrivateSpace=true (life only, never health).
	return req.IsOwnerPrivateSpace && tier != PrivacyOwnerHealth && (dom == "" || dom == General || dom == Life || dom == "personal")
}

// ReconcileDomain merges two domain tags without silently downgrading health or life to work.
func ReconcileDomain(cur, incoming string, workMethod bool) string {
	norm := func(d string) string {
		switch strings.ToLower(strings.TrimSpace(d)) {
		case Health:
			return Health
		case Life:
			return Life
		default:
			return Work
		}
	}
	c, inc := norm(cur), norm(incoming)
	if c == Health || inc == Health {
		return Health
	}
	if c == Life || (!workMethod && inc == Life) {
		return Life
	}
	return Work
}
