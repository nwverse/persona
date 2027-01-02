package prvalidation

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func genValidHexSHA(t *rapid.T) string {
	n := 40
	if rapid.Bool().Draw(t, "sha256") {
		n = 64
	}
	const hexChars = "0123456789abcdefABCDEF"
	var b strings.Builder
	b.Grow(n)
	for range n {
		b.WriteByte(hexChars[rapid.IntRange(0, len(hexChars)-1).Draw(t, "hex")])
	}
	return b.String()
}

func genInvalidHeadOID(t *rapid.T) string {
	kind := rapid.IntRange(0, 3).Draw(t, "badKind")
	switch kind {
	case 0:
		// Wrong length hex (1..39 or 41..63).
		n := rapid.IntRange(1, 39).Draw(t, "shortLen")
		return strings.Repeat("a", n)
	case 1:
		// Non-hex character in 40-char string.
		return strings.Repeat("a", 39) + "g"
	case 2:
		// Human prose / placeholder.
		return rapid.SampledFrom([]string{"HEAD", "main", "latest", "checked-head", "pr-12"}).Draw(t, "prose")
	default:
		// Too long (65 chars).
		return strings.Repeat("f", 65)
	}
}

func TestValidateCriterionPRInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var s Settings
		hasObserved := rapid.Bool().Draw(rt, "hasObserved")
		observed := ""
		if hasObserved {
			observed = genValidHexSHA(rt)
		}
		var obsFn func(string) string
		if rapid.Bool().Draw(rt, "nonNilObs") {
			obsFn = func(string) string { return observed }
		} else {
			observed = ""
		}

		inputKind := rapid.IntRange(0, 2).Draw(rt, "inputKind")
		var callerHead string
		switch inputKind {
		case 0:
			callerHead = ""
		case 1:
			callerHead = genValidHexSHA(rt)
		case 2:
			callerHead = genInvalidHeadOID(rt)
		}

		a := assistantwire.CriterionArtifact{
			Kind:              assistantwire.CriterionArtifactKindPr,
			URL:               "https://github.com/example/demo/pull/42",
			HeadOid:           callerHead,
			VersionUnverified: rapid.Bool().Draw(rt, "forgedUnverified"),
		}
		warn, err := s.ValidateCriterionPR(&a, true, obsFn)
		if err != nil {
			rt.Fatalf("GitHub PR must never be refused for optional/malformed head_oid: %v", err)
		}

		switch inputKind {
		case 1:
			// Valid caller SHA is always preserved (lowercased), never unverified, no warning.
			if a.HeadOid != strings.ToLower(callerHead) || a.VersionUnverified || warn != "" {
				rt.Fatalf("valid caller head=%q: got head=%q unverified=%v warn=%q", callerHead, a.HeadOid, a.VersionUnverified, warn)
			}
		case 0:
			// Omitted head_oid produces no warning; either filled from observed or marked version_unverified.
			if warn != "" {
				rt.Fatalf("omitted head_oid produced unexpected warning: %q", warn)
			}
			if observed != "" {
				if a.HeadOid != strings.ToLower(observed) || a.VersionUnverified {
					rt.Fatalf("omitted with observed=%q: got head=%q unverified=%v", observed, a.HeadOid, a.VersionUnverified)
				}
			} else if a.HeadOid != "" || !a.VersionUnverified {
				rt.Fatalf("omitted without observed: got head=%q unverified=%v", a.HeadOid, a.VersionUnverified)
			}
		case 2:
			// Malformed head_oid is ignored with a reminder warning, then follows omitted rules.
			if warn == "" {
				rt.Fatalf("malformed head_oid=%q must produce a reminder warning", callerHead)
			}
			if observed != "" {
				if a.HeadOid != strings.ToLower(observed) || a.VersionUnverified {
					rt.Fatalf("malformed with observed=%q: got head=%q unverified=%v", observed, a.HeadOid, a.VersionUnverified)
				}
			} else if a.HeadOid != "" || !a.VersionUnverified {
				rt.Fatalf("malformed without observed: got head=%q unverified=%v", a.HeadOid, a.VersionUnverified)
			}
		}

		// Global invariant: VersionUnverified == (HeadOid == "").
		if a.VersionUnverified != (a.HeadOid == "") {
			rt.Fatalf("invariant violated: HeadOid=%q VersionUnverified=%v", a.HeadOid, a.VersionUnverified)
		}
	})
}
