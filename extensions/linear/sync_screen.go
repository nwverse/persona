package main

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

// What leaves Persona is screened first. The checks err on the side of holding a text back:
// the owner sees which to-do was held and can reword it.
var screens = []*regexp.Regexp{
	// Keys and tokens by their published shapes, and "password: x" in a few languages.
	regexp.MustCompile(`(?i)\b(?:sk|pk|rk)[-_][a-z0-9_-]{12,}`),
	regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_|glpat-|lin_(?:api|oauth)_|xox[abeprs]-|npm_|hf_|AIza)[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{12,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}`),
	regexp.MustCompile(`-----BEGIN `),
	regexp.MustCompile(`(?i)(?:password|passwd|secret|token|api[ _-]?key|bearer|密码|口令|密钥|令牌|パスワード)\s*(?:[:=：＝]|是|は)\s*\S`),
	regexp.MustCompile(`(?i)\bbearer\s+[a-z0-9._~+/-]{12,}`),
	// Local paths.
	regexp.MustCompile(`(?:^|[^A-Za-z0-9_./:])(?:~|\.{1,2})?/(?:home|Users|root|etc|var|tmp|opt|mnt|usr|srv|private|Volumes|workspace|data)(?:/|\b)`),
	regexp.MustCompile(`(?:^|[^A-Za-z0-9_])~/\S`),
	regexp.MustCompile(`(?i)\b[a-z]:\\\S`),
	regexp.MustCompile(`\\\\[A-Za-z0-9._-]+\\`),
	regexp.MustCompile(`(?i)\bfile://`),
	// Computers and private addresses.
	regexp.MustCompile(`\b(?:10|127)(?:\.\d{1,3}){3}\b|\b192\.168(?:\.\d{1,3}){2}\b|\b172\.(?:1[6-9]|2\d|3[01])(?:\.\d{1,3}){2}\b|\b169\.254(?:\.\d{1,3}){2}\b|\b100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])(?:\.\d{1,3}){2}\b`),
	regexp.MustCompile(`(?i)\blocalhost\b|\b[a-z0-9-]+\.(?:local|lan|internal|intranet|corp|home\.arpa|ts\.net)\b`),
	regexp.MustCompile(`(?i)(?:^|\s)(?:ssh\s+)?[a-z_][a-z0-9_-]*@[a-z0-9-]+(?::|\s|$)`),
	regexp.MustCompile(`(?i)://[^/\s:@]+:[^/\s@]+@`),
	// Persona's own identifiers and machinery.
	regexp.MustCompile(`(?i)persona://|</?persona-|\b(?:todo|plan|dec|ix|sess|session|conv)_[0-9a-f]{8,}\b`),
	regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`),
}

var longWord = regexp.MustCompile(`[A-Za-z0-9+/_=-]{24,}`)

// mayLeave reports whether a text holds nothing that must stay in Persona.
func mayLeave(text string) bool {
	for _, re := range screens {
		if re.MatchString(text) {
			return false
		}
	}
	for _, w := range longWord.FindAllString(text, -1) {
		if randomLooking(w) {
			return false
		}
	}
	return true
}

// randomLooking tells an unbroken key from a long name: letters and digits mixed, with little
// repetition.
func randomLooking(w string) bool {
	var digits, letters int
	count := map[rune]int{}
	for _, r := range w {
		count[r]++
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsLetter(r):
			letters++
		}
	}
	if digits < 3 || letters < 3 {
		return false
	}
	n, h := float64(len(w)), 0.0
	for _, c := range count {
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h > 3.3
}

const (
	syncTitleMost = 255 // Linear's title limit
	syncNoteMost  = 280
)

// oneLine is text as a single line without control or invisible formatting characters.
func oneLine(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) && r != '\u200d' { // the joiner is part of emoji
			return -1
		}
		return r
	}, text)
	return strings.Join(strings.Fields(text), " ")
}

// syncTitle is a title as both sides are compared by and as it is written to either.
func syncTitle(text string) string { return clipText(oneLine(text), syncTitleMost) }

// syncNote is the short note that may go with a personal to-do: its first paragraph, or
// nothing when any part of the notes must stay in Persona.
func syncNote(notes string) string {
	if !mayLeave(notes) {
		return ""
	}
	first, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(notes), "\r\n", "\n"), "\n\n")
	return clipText(oneLine(first), syncNoteMost)
}
