package demo

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

// Finding is text on screen that may not belong in a video. The text itself is masked, so a report can be shared.
type Finding struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	Step int    `json:"step"`
}

type scanRule struct {
	kind  string
	re    *regexp.Regexp
	group int
	keep  func(string) bool
}

var scanRules = []scanRule{
	{"私钥", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`), 0, nil},
	{"邮箱", regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)+`), 0, nil},
	{"令牌", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|glpat-[A-Za-z0-9_\-]{16,}|sk-[A-Za-z0-9_\-]{16,}|xox[abeoprs]-[A-Za-z0-9\-]{10,}|(?:AKIA|ASIA)[A-Z0-9]{16}|AIza[A-Za-z0-9_\-]{30,}|eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]*)`), 0, nil},
	{"令牌", regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._\-+/=]{12,})`), 1, nil},
	{"密码或密钥", regexp.MustCompile(`(?i)(?:password|passwd|secret|token|api[_\- ]?key|access[_\- ]?key|密码|口令|令牌|密钥)["']?\s*[:=：]\s*["']?([^\s"'，。,;；]{6,})`), 1, nil},
	{"像令牌的长串", regexp.MustCompile(`[A-Za-z0-9_\-+/=]{32,}`), 0, looksRandom},
	{"身份证号", regexp.MustCompile(`(?:^|[^0-9A-Za-z])([1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9Xx])(?:$|[^0-9A-Za-z])`), 1, nil},
	{"手机号", regexp.MustCompile(`(?:^|[^0-9A-Za-z])((?:\+?86[\- ]?)?1[3-9]\d[\- ]?\d{4}[\- ]?\d{4})(?:$|[^0-9A-Za-z])`), 1, nil},
	{"电话号码", regexp.MustCompile(`(?:^|[^0-9A-Za-z])(\+[1-9]\d{0,2}[\- ]?\(?\d{2,4}\)?[\- ]?\d{3,4}[\- ]?\d{3,4}|\(?[2-9]\d{2}\)?[\- ]\d{3}-\d{4})(?:$|[^0-9A-Za-z])`), 1, nil},
	{"内网地址", regexp.MustCompile(`(?:^|[^0-9.])((?:10\.\d{1,3}|192\.168|172\.(?:1[6-9]|2\d|3[01])|169\.254|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7]))\.\d{1,3}\.\d{1,3})(?:$|[^0-9.]|\.(?:$|\D))`), 1, nil},
	{"内网地址", regexp.MustCompile(`(?i)\b((?:[a-z0-9\-]+\.)+(?:internal|intranet|corp|lan|local|home\.arpa|ts\.net))\b`), 1, nil},
}

// looksRandom tells a key or a hash from a long ordinary word, path or separator line.
func looksRandom(s string) bool {
	count := map[rune]int{}
	letters, digits := 0, 0
	for _, r := range s {
		count[r]++
		if r >= '0' && r <= '9' {
			digits++
		} else if r != '-' && r != '_' && r != '/' && r != '+' && r != '=' {
			letters++
		}
	}
	h := 0.0
	for _, n := range count {
		p := float64(n) / float64(len(s))
		h -= p * math.Log2(p)
	}
	return letters > 0 && digits > 2 && h > 3
}

func mask(kind, s string) string {
	r := []rune(s)
	keep := func(head, tail int) string {
		if len(r) <= 12 { // most of a short secret would show
			return string(r[:1]) + "***"
		}
		return string(r[:head]) + "***" + string(r[len(r)-tail:])
	}
	switch kind {
	case "邮箱":
		name, domain, _ := strings.Cut(s, "@")
		return name[:1] + "***@" + domain
	case "手机号", "电话号码", "身份证号":
		return keep(3, 2)
	case "内网地址":
		if i := strings.IndexByte(s, '.'); i > 0 && (s[0] < '0' || s[0] > '9') {
			return s[:1] + "***" + s[i:]
		}
		p := strings.SplitN(s, ".", 4)
		return p[0] + "." + p[1] + ".*.*"
	case "私钥":
		return "PRIVATE KEY"
	}
	return keep(4, 0)
}

// ScanText lists what in text looks private.
func ScanText(text string, step int) []Finding {
	var out []Finding
	taken := make([]bool, len(text))
	for _, rule := range scanRules {
		for at := 0; at < len(text); {
			m := rule.re.FindStringSubmatchIndex(text[at:])
			if m == nil {
				break
			}
			from, to := at+m[2*rule.group], at+m[2*rule.group+1]
			hit := text[from:to]
			at = max(to, at+1) // not past the separator: the next hit may need it
			if taken[from] || rule.keep != nil && !rule.keep(hit) {
				continue
			}
			for i := from; i < to; i++ {
				taken[i] = true
			}
			out = append(out, Finding{rule.kind, mask(rule.kind, hit), step})
		}
	}
	return out
}

// screenText collects what was on screen, with the first step each text appeared in.
type screenText struct{ first map[string]int }

func (t *screenText) add(text string, step int) {
	if t.first == nil {
		t.first = map[string]int{}
	}
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if have, ok := t.first[line]; !ok || step < have {
			t.first[line] = step
		}
	}
}

func (t *screenText) findings() []Finding {
	best := map[[2]string]int{}
	for line, step := range t.first {
		for _, f := range ScanText(line, step) {
			k := [2]string{f.Kind, f.Text}
			if have, ok := best[k]; !ok || step < have {
				best[k] = step
			}
		}
	}
	out := []Finding{}
	for k, step := range best {
		out = append(out, Finding{k[0], k[1], step})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Step != b.Step {
			return a.Step < b.Step
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Text < b.Text
	})
	return out
}
