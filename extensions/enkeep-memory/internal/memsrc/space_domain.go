package memsrc

import (
	"sort"
	"strings"
)

// NormalizeSpaceDomain normalizes a Hub-supplied space domain to the closed
// wire vocabulary ("work", "life", "health", "general"). Unrecognized or empty
// values return "".
func NormalizeSpaceDomain(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case WireDomainWork, "workspace":
		return WireDomainWork
	case WireDomainLife, "personal":
		return WireDomainLife
	case WireDomainHealth:
		return WireDomainHealth
	case WireDomainGeneral:
		return WireDomainGeneral
	default:
		return ""
	}
}

// EffectiveSpaceDomains returns a space->domain map combining base (cached
// Hub space domains) with an optional live request's (reqSpace, reqDomain).
// When reqSpace and reqDomain are both non-empty and normalized, the live
// request value takes precedence so a space domain change on the Hub takes
// effect on the very next turn without mutating base.
func EffectiveSpaceDomains(base map[string]string, reqSpace, reqDomain string) map[string]string {
	sp := strings.ToLower(strings.TrimSpace(reqSpace))
	dom := NormalizeSpaceDomain(reqDomain)
	if sp == "" || dom == "" {
		if len(base) == 0 {
			return nil
		}
		return base
	}
	if len(base) > 0 && base[sp] == dom {
		return base
	}
	out := make(map[string]string, len(base)+1)
	for k, v := range base {
		nk := strings.ToLower(strings.TrimSpace(k))
		nv := NormalizeSpaceDomain(v)
		if nk != "" && nv != "" {
			out[nk] = nv
		}
	}
	out[sp] = dom
	return out
}

// ResolveSpaceDomain returns the effective memory domain for space and whether
// it came from an authoritative Hub space profile (true) or the legacy
// interface-layer slug fallback for older hubs (false).
func ResolveSpaceDomain(space string, spaceDomains map[string]string) (string, bool) {
	sp := strings.ToLower(strings.TrimSpace(space))
	if sp == "" {
		return "", false
	}
	if sp == WireDomainHealth {
		return WireDomainHealth, true
	}
	if len(spaceDomains) > 0 {
		if raw, ok := spaceDomains[sp]; ok {
			if dom := NormalizeSpaceDomain(raw); dom != "" {
				return dom, true
			}
		}
		for k, v := range spaceDomains {
			if strings.EqualFold(strings.TrimSpace(k), sp) {
				if dom := NormalizeSpaceDomain(v); dom != "" {
					return dom, true
				}
			}
		}
	}
	if legacyPersonalLifeSpaceSlug(sp) {
		return WireDomainLife, false
	}
	return "", false
}

// IsSpaceLifeDomain reports whether space resolves to a life (or health) domain
// under spaceDomains. When the Hub supplied a domain for space, that domain is
// authoritative (no slug guessing); legacy slug matching runs only when the
// Hub supplied no domain for space.
func IsSpaceLifeDomain(space string, spaceDomains map[string]string) bool {
	dom, _ := ResolveSpaceDomain(space, spaceDomains)
	return dom == WireDomainLife || dom == WireDomainHealth
}

// EffectiveEntryDomain returns the domain for an entry originating from
// originSpace. When the Hub supplied an authoritative domain for originSpace,
// it supersedes any stale storedDomain so domain changes take effect on the
// next turn; otherwise storedDomain is preserved.
func EffectiveEntryDomain(storedDomain, originSpace string, spaceDomains map[string]string) string {
	if dom, auth := ResolveSpaceDomain(originSpace, spaceDomains); auth && dom != "" {
		return dom
	}
	return NormalizeSpaceDomain(storedDomain)
}

// SpaceDomainsFingerprint returns a deterministic cache key for spaceDomains,
// or "" when empty.
func SpaceDomainsFingerprint(spaceDomains map[string]string) string {
	if len(spaceDomains) == 0 {
		return ""
	}
	keys := make([]string, 0, len(spaceDomains))
	norm := make(map[string]string, len(spaceDomains))
	for k, v := range spaceDomains {
		nk := strings.ToLower(strings.TrimSpace(k))
		nv := NormalizeSpaceDomain(v)
		if nk == "" || nv == "" {
			continue
		}
		if _, exists := norm[nk]; !exists {
			keys = append(keys, nk)
		}
		norm[nk] = nv
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(';')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(norm[k])
	}
	return b.String()
}

// legacyPersonalLifeSpaceSlug preserves the historical slug-based life-space
// classification ONLY as an interface-layer fallback when an older Hub omits
// space_domain / domain.
func legacyPersonalLifeSpaceSlug(sp string) bool {
	switch sp {
	case "life", "life-space", "personal", "health", "family", "home", "private":
		return true
	}
	return strings.HasPrefix(sp, "life-") || strings.HasPrefix(sp, "personal-")
}
