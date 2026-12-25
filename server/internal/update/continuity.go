package update

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// releasePin is one official stable release whose immutable commit was made on
// an off-main release branch. The pin commit is deliberately absent from the
// next release train's git history, so Ancestors cannot prove continuity even
// when the verified product tree continues (issue #41294).
type releasePin struct {
	Version string `json:"version"` // stable X.Y.Z tag of the pin
	Commit  string `json:"commit"`  // full 40-hex commit the release was peeled to
}

// stableReleasePrefix reads the stable release this build was made from.
// Official release builds carry channel=release and a version that starts with
// X.Y.Z (possibly followed by the build number); beta, master/development and
// git-describe builds with a pre-release suffix do not qualify for the
// release-pin continuity path.
func (b Build) stableReleasePrefix() (version, bool) {
	if b.Channel != Release || b.Number <= 0 {
		return version{}, false
	}
	v, ok := releaseIn(b.Version)
	if !ok || v.pre != "" {
		return version{}, false
	}
	return v, true
}

func fullCommitID(s string) bool {
	if len(s) != 40 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// ParseReleasePins parses explicit publisher attestations of the form
// "version=commit" (one stable pin each). The release owner supplies these
// from the verified tag peels and feed evidence; the hub never derives them.
func ParseReleasePins(specs []string) ([]releasePin, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	pins := make([]releasePin, 0, len(specs))
	for _, spec := range specs {
		version, commit, ok := strings.Cut(strings.TrimSpace(spec), "=")
		if !ok || strings.TrimSpace(version) == "" || strings.TrimSpace(commit) == "" {
			return nil, fmt.Errorf("supersedes entry %q must be version=commit", spec)
		}
		version = strings.TrimSpace(version)
		commit = strings.TrimSpace(commit)
		if _, err := parseStableReleaseVersion(version); err != nil {
			return nil, fmt.Errorf("supersedes version %q is not a stable X.Y.Z release: %w", version, err)
		}
		if !fullCommitID(commit) {
			return nil, fmt.Errorf("supersedes commit %q must be a full 40-hex id", commit)
		}
		pins = append(pins, releasePin{Version: version, Commit: commit})
	}
	return pins, nil
}

func parseStableReleaseVersion(s string) (version, error) {
	v, ok := parseVersion(s)
	if !ok || v.pre != "" {
		return version{}, fmt.Errorf("not a stable release version %q", s)
	}
	return v, nil
}

// ValidateSupersedes checks the publisher attestation against the candidate
// manifest at generation and verify time. It is the publication-side twin of
// Build.Hold: it never accepts beta feeds, downgrades, duplicate pins or a pin
// equal to the candidate itself.
func (m *Manifest) ValidateSupersedes() error {
	if m == nil || len(m.Supersedes) == 0 {
		return nil
	}
	if m.Channel != "" && m.Channel != ChannelStable {
		return fmt.Errorf("supersedes is only valid on the stable release channel, not %q", m.Channel)
	}
	candidate, err := parseStableReleaseVersion(m.Version)
	if err != nil {
		return fmt.Errorf("candidate version: %w", err)
	}
	if !fullCommitID(m.Commit) {
		return fmt.Errorf("candidate commit %q must be a full 40-hex id", m.Commit)
	}
	seenCommits := map[string]bool{}
	seenVersions := map[string]bool{}
	for _, pin := range m.Supersedes {
		pv, err := parseStableReleaseVersion(pin.Version)
		if err != nil {
			return fmt.Errorf("supersedes entry version: %w", err)
		}
		if !pv.less(candidate) {
			return fmt.Errorf("supersedes pin %s is not older than candidate %s", pin.Version, m.Version)
		}
		if !fullCommitID(pin.Commit) {
			return fmt.Errorf("supersedes pin %s commit must be a full 40-hex id", pin.Version)
		}
		if strings.EqualFold(pin.Commit, m.Commit) {
			return fmt.Errorf("supersedes pin %s is the candidate commit itself", pin.Version)
		}
		key := strings.ToLower(pin.Commit)
		versionKey := pv.n[0] + "." + pv.n[1] + "." + pv.n[2]
		if seenCommits[key] || seenVersions[versionKey] {
			return fmt.Errorf("duplicate supersedes pin for %s/%s", pin.Version, pin.Commit[:8])
		}
		seenCommits[key] = true
		seenVersions[versionKey] = true
	}
	return nil
}

func stableVersionEqual(a, b version) bool {
	return a.n == b.n && a.pre == "" && b.pre == ""
}

// pinContinuityAllows is the narrow, publisher-attested exception to the
// ancestry check. It only applies when every binding is verified:
//
//   - the running build and the candidate are both stable releases on the
//     official release channel;
//   - the candidate is a strictly newer stable version with a larger build
//     number, so a downgrade or same-version republish cannot pass;
//   - the candidate names its own full commit and carries a well-formed
//     Supersedes list of earlier stable pins;
//   - one listed pin is exactly the running commit and its version is the
//     running release prefix.
//
// Anything malformed, mismatched, prerelease, non-stable, unknown, dirty or
// otherwise unauthorized returns false, leaving the caller's fail-closed hold
// in place. Ancestors is never rewritten or relaxed.
func (b Build) pinContinuityAllows(m *Manifest, commit string) bool {
	if m == nil || len(m.Supersedes) == 0 {
		return false
	}
	// "" is the historical stable feed; an explicit channel must be the
	// stable release channel. Beta and any other channel never use this path.
	if m.Channel != "" && m.Channel != ChannelStable {
		return false
	}
	running, ok := b.stableReleasePrefix()
	if !ok {
		return false
	}
	candidate, ok := parseVersion(m.Version)
	if !ok || candidate.pre != "" || !running.less(candidate) {
		return false
	}
	if b.Number <= 0 || m.Build <= b.Number || !fullCommitID(m.Commit) || !fullCommitID(commit) {
		return false
	}

	seenCommits := map[string]bool{}
	seenVersions := map[string]bool{}
	matched := false
	for _, pin := range m.Supersedes {
		pv, ok := parseVersion(pin.Version)
		if !ok || pv.pre != "" || !pv.less(candidate) {
			return false
		}
		if !fullCommitID(pin.Commit) {
			return false
		}
		pinKey := strings.ToLower(pin.Commit)
		versionKey := pv.n[0] + "." + pv.n[1] + "." + pv.n[2]
		if seenCommits[pinKey] || seenVersions[versionKey] {
			return false
		}
		seenCommits[pinKey] = true
		seenVersions[versionKey] = true
		if strings.EqualFold(pin.Commit, commit) {
			if !stableVersionEqual(pv, running) {
				return false
			}
			matched = true
		}
	}
	return matched
}
