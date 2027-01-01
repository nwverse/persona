package extension

import (
	"net/url"
	"path"
	"strings"
)

// OfficialMarket is the market every hub has without adding it (docs/extensions/extensions.md "Official marketplace", #2351):
// the public repository nwverse/persona (catalog branch), with transitional recognition of the retired distribution
// repository nwverse/persona-extensions. Its public key is pinned at compile time, never trusted on first use.
// Signatures embedded in persona-extensions.json cover the exact UTF-8 bytes of its decoded payload string,
// without trimming or re-marshaling.
type OfficialMarket struct {
	Spec string
	// LegacySpecs lists retired official market specs still recognized as the official marketplace during migration
	// (identity, provenance, rollback fingerprint checks, duplicate prevention, and automatic startup migration).
	LegacySpecs []string
	SigningKey  string
	// PreviousSigningKeys lists only retired official pins approved for replacement by SigningKey.
	// An empty list leaves every existing pin unchanged, including keys chosen by the owner.
	PreviousSigningKeys []string
}

// Official is the official market; a zero OfficialMarket means none (tests).
var Official = OfficialMarket{
	Spec:                "github:nwverse/persona@catalog",
	LegacySpecs:         []string{"github:nwverse/persona-extensions"},
	SigningKey:          "ed25519:+J+9FsfWHflg/wLLB3FYK32UGGNBUDPwSb64LtprtZ4=",
	PreviousSigningKeys: []string{"ed25519:hcYSzYZjIC0RZYSnQFf9WQvtdFwRoH/d1kILFWNkNmc="},
}

// SeedSpec is the persisted market spec written when seeding a fresh hub during a rolling-upgrade transition.
// While LegacySpecs is non-empty, seeding persists the first legacy spec so rolling back to an N-1 binary that only
// recognizes the legacy repository still treats the hub's official market and extension_official_market marker as
// official without losing provenance or seeding a duplicate. At runtime, Market.fetchRaw reads Official.Spec first
// (falling back to the stored legacy spec only on unavailability).
func (o OfficialMarket) SeedSpec() string {
	if o.Spec == "" {
		return ""
	}
	for _, legacy := range o.LegacySpecs {
		if legacy != "" {
			return legacy
		}
	}
	return o.Spec
}

// allSpecs returns the current official spec followed by any configured legacy specs.
func (o OfficialMarket) allSpecs() []string {
	if o.Spec == "" {
		return nil
	}
	specs := make([]string, 0, 1+len(o.LegacySpecs))
	specs = append(specs, o.Spec)
	for _, s := range o.LegacySpecs {
		if s != "" {
			specs = append(specs, s)
		}
	}
	return specs
}

// IsLegacy reports whether spec refers to a retired official market repository listed in LegacySpecs (including its
// GitHub, git, and direct HTTPS catalog aliases) and not to the current OfficialMarket.Spec repository.
func (o OfficialMarket) IsLegacy(spec string) bool {
	if o.Spec == "" || len(o.LegacySpecs) == 0 {
		return false
	}
	current := OfficialMarket{Spec: o.Spec}
	if current.matchesOfficialSpec(spec) {
		return false
	}
	for _, legacy := range o.LegacySpecs {
		if legacy != "" && (OfficialMarket{Spec: legacy}).matchesOfficialSpec(spec) {
			return true
		}
	}
	return false
}

// Is whether spec is this market's repository (current or legacy), however it was written (github:…,
// https://github.com/…, git:…, with or without a branch): one the owner added by hand is the official one, not a
// second copy.
func (o OfficialMarket) Is(spec string) bool {
	if o.Spec == "" {
		return false
	}
	got, err := ParseMarket(spec)
	if err != nil {
		return false
	}
	for _, candidate := range o.allSpecs() {
		want, err := ParseMarket(candidate)
		if err != nil || !want.isGitHub() {
			continue
		}
		if matchesGitHubRepoSpec(got, want) {
			return true
		}
	}
	return false
}

func matchesGitHubRepoSpec(got, want MarketSpec) bool {
	if got.isGitHub() {
		return strings.EqualFold(got.Owner, want.Owner) && strings.EqualFold(got.Repo, want.Repo)
	}
	if got.Kind == "git" {
		host, repoPath, ok := gitHostPath(got.URL)
		if !ok || (host != "github.com" && host != "ssh.github.com") {
			return false
		}
		clean := strings.Trim(path.Clean("/"+repoPath), "/")
		return strings.EqualFold(trimGitSuffix(clean), want.Owner+"/"+want.Repo)
	}
	return false
}

func (o OfficialMarket) matchesOfficialSpec(spec string) bool {
	if o.Is(spec) {
		return true
	}
	got, err := ParseMarket(spec)
	if err != nil || got.Kind != "https" {
		return false
	}
	u, err := url.Parse(got.URL)
	if err != nil || u.Scheme != "https" || u.Port() != "" && u.Port() != "443" {
		return false
	}
	p := strings.Split(strings.Trim(path.Clean("/"+u.Path), "/"), "/")
	host := normalizeDNSName(u.Hostname())
	for _, candidate := range o.allSpecs() {
		want, err := ParseMarket(candidate)
		if err != nil || !want.isGitHub() {
			continue
		}
		ownerRepo := func(i int) bool {
			return len(p) > i+1 && strings.EqualFold(p[i], want.Owner) && strings.EqualFold(p[i+1], want.Repo)
		}
		switch host {
		case "raw.githubusercontent.com", "raw.github.com":
			if len(p) >= 4 && ownerRepo(0) && p[len(p)-1] == IndexFile {
				return true
			}
		case "api.github.com":
			if len(p) == 5 && p[0] == "repos" && ownerRepo(1) && p[3] == "contents" && p[4] == IndexFile {
				return true
			}
		case "github.com":
			if len(p) >= 5 && ownerRepo(0) && (p[2] == "blob" || p[2] == "raw") && p[len(p)-1] == IndexFile {
				return true
			}
		}
	}
	return false
}

func normalizeDNSName(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func gitHostPath(raw string) (host, repoPath string, ok bool) {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return "", "", false
		}
		return normalizeDNSName(u.Hostname()), u.Path, true
	}
	before, rest, hasColon := strings.Cut(raw, ":")
	if !hasColon {
		return "", "", false
	}
	_, h, hasAt := strings.Cut(before, "@")
	if !hasAt || h == "" {
		return "", "", false
	}
	return normalizeDNSName(h), rest, true
}

func trimGitSuffix(s string) string {
	if len(s) >= 4 && strings.EqualFold(s[len(s)-4:], ".git") {
		return s[:len(s)-4]
	}
	return s
}
