package dispatchguard

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// IssueRefs returns the distinct issue/PR numbers of at least three digits in text, in first-seen order.
func IssueRefs(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		var rest string
		switch {
		case s[i] == '#':
			rest = s[i+1:]
		case strings.HasPrefix(s[i:], "issues/"):
			rest = s[i+len("issues/"):]
		case strings.HasPrefix(s[i:], "pull/"):
			rest = s[i+len("pull/"):]
		default:
			continue
		}
		n := 0
		for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
			n++
		}
		if n < 3 || n > 7 {
			continue
		}
		ref := "#" + rest[:n]
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// SharedRef returns the first reference present in both lists.
func SharedRef(a, b []string) string {
	for _, x := range a {
		if slices.Contains(b, x) {
			return x
		}
	}
	return ""
}

// DirsOverlap reports whether one path is the other or nested inside it.
func DirsOverlap(a, b string) bool {
	a, b = strings.TrimRight(a, "/"), strings.TrimRight(b, "/")
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// TitleSimilarity is the Dice coefficient of character bigrams after normalization.
func TitleSimilarity(a, b string) float64 {
	ga, gb := textfmt.Bigrams(a), textfmt.Bigrams(b)
	if len(ga) == 0 || len(gb) == 0 {
		return 0
	}
	common := 0
	left := map[string]int{}
	for _, g := range gb {
		left[g]++
	}
	for _, g := range ga {
		if left[g] > 0 {
			left[g]--
			common++
		}
	}
	return 2 * float64(common) / float64(len(ga)+len(gb))
}
