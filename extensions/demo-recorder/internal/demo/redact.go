package demo

import (
	"net/url"
	"regexp"
	"strings"
)

// redact masks everything in s that the scan would report. It is for text that leaves the program: a report, a
// listing or a message. File paths are not passed through it, because they have to stay usable.
func redact(s string) string { return redactBy(s, func(string) bool { return true }) }

// maskKnown masks only what has the form of a token, a key or a password, not every long or personal-looking word.
func maskKnown(s string) string {
	return redactBy(s, func(kind string) bool { return kind == "令牌" || kind == "私钥" || kind == "密码或密钥" })
}

var inTextRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.\-]*://[^\s"'<>]+`)

// scrub is redact for free text that may hold whole addresses: those lose their query too.
func scrub(s string) string { return redact(inTextRE.ReplaceAllStringFunc(s, cleanURL)) }

func redactBy(s string, use func(kind string) bool) string {
	for _, rule := range scanRules {
		if !use(rule.kind) {
			continue
		}
		for at := 0; at < len(s); {
			m := rule.re.FindStringSubmatchIndex(s[at:])
			if m == nil {
				break
			}
			from, to := at+m[2*rule.group], at+m[2*rule.group+1]
			if hit := s[from:to]; rule.keep == nil || rule.keep(hit) {
				masked := mask(rule.kind, hit)
				s = s[:from] + masked + s[to:]
				to = from + len(masked)
			}
			at = max(to, at+1)
		}
	}
	return s
}

// showURL is how every address is written for people: without the user info, the query and the fragment, and with
// what looks like a token in the path masked.
func showURL(raw string) address { return address(clip(cleanURL(raw), 100)) }

func cleanURL(raw string) string {
	raw, _, _ = strings.Cut(raw, "?")
	raw, _, _ = strings.Cut(raw, "#")
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return redactPath(raw)
	}
	host, path, slash := strings.Cut(rest, "/")
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if slash {
		host += "/"
	}
	return scheme + "://" + host + redactPath(path)
}

func redactPath(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		plain, err := url.PathUnescape(p)
		if err != nil {
			plain = p
		}
		if masked := redact(plain); masked != plain {
			parts[i] = masked
		} else if n := len(plain); n >= 20 && looksRandom(plain) {
			parts[i] = mask("令牌", plain)
		}
	}
	return strings.Join(parts, "/")
}

// quote writes free text from the script or the page into a message: masked first, then shortened, so a cut never
// hides a token from the mask.
func quote(s string, n int) string { return clip(scrub(s), n) }

var (
	secretParamRE = regexp.MustCompile(`(?i)(token|key|secret|passw|pwd|auth(?:[^o]|$)|code|sig|session|ticket|credential)`)
	secretFieldRE = regexp.MustCompile(`(?i)(passw|pwd|secret|token|api[_-]?key|otp|密码|口令|令牌|パスワード)`)
)

// Warnings are about the script itself, before anything is recorded: a secret in it reaches the page, and the file
// stays around.
func (s *Script) Warnings() []string {
	out := []string{}
	for i := range s.Steps {
		st := &s.Steps[i]
		switch st.Kind {
		case "open":
			if urlHasSecret(st.Target) {
				out = append(out, stepNote(i, "网址里像是带着令牌或密码。脚本和网页都会留下它，请换成编出来的"))
			}
		case "type":
			if secretFieldRE.MatchString(st.Into) || len(ScanText(st.Target, 0)) > 0 {
				out = append(out, stepNote(i, "输入的内容像是密码、令牌或个人信息。不要把真实的写进脚本，请用编出来的"))
			}
		}
	}
	return out
}

func urlHasSecret(raw string) bool {
	if cleanURL(raw) != bareURL(raw) {
		return true // the path itself holds one
	}
	_, tail, _ := strings.Cut(raw, "?")
	if tail == "" {
		_, tail, _ = strings.Cut(raw, "#")
	}
	for _, pair := range strings.FieldsFunc(tail, func(r rune) bool { return r == '&' || r == '#' || r == '?' || r == ';' }) {
		name, value, _ := strings.Cut(pair, "=")
		if plain, err := url.QueryUnescape(value); err == nil {
			value = plain
		}
		if len(value) >= 4 && secretParamRE.MatchString(name) || len(ScanText(name+" "+value, 0)) > 0 {
			return true
		}
	}
	return false
}

func bareURL(raw string) string {
	raw, _, _ = strings.Cut(raw, "?")
	raw, _, _ = strings.Cut(raw, "#")
	return raw
}
