package outboundtext

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// i18n-ignore: matches credential requests in the original user query.
var credentialTopic = lazyre.New(`密[码鑰钥碼匙]|秘[钥鑰匙]|授权码|认证头|鉴权(key|串|头|bearer)|authorizationbearer|bearerheader|appsecret|webhooksecret|sessionid|dbpwd|令牌|凭[证据]|口令|私钥|助记词|验证码|pass(word|code|phrase)|(api|private|secret|access|master|encryption|signing|ssh|certificate)key|(api|signing|auth)secret|(access|refresh|bearer|api|auth|login|登录|鉴权)token|clientsecret|recoverycode|one(timepassword|timecode)|seedphrase`)

// Punctuation is folded to spaces before matching. Keep boundaries around
// the complete label, including when every letter was separated.
var credentialWord = lazyre.New(credentialWordPattern())

func credentialWordPattern() string {
	labels := []string{"token", "tokens", "ak", "sk", "aksk", "passwd", "pwd", "jwt", "2fa", "totp", "cookie", "cookies", "bearer", "secret"}
	for i, label := range labels {
		labels[i] = strings.Join(strings.Split(label, ""), `\s*`)
	}
	return `(?i)\b(?:` + strings.Join(labels, "|") + `)\b`
}

// i18n-ignore: usage metrics are not authentication tokens.
var tokenMetric = lazyre.New(`(?i)\btokens?\s*(用量|消耗|统计|usage\b)`)

var CredentialSyntax = lazyre.New(`(?i)\b[a-z][a-z0-9+.\-]*://[^/\s:@]+:[^/\s@]+@|\b(?:x[-_]?(?:auth|api|session)[-_]?key|authorization\s*:\s*basic)\b|\b(?:auth|basic)["']?\s*[:=]|\bcurl\b[^\r\n]*?\s(?:--(?:user|cookie)\b|-(?-i:[ub]))`)

func CredentialText(text string) bool {
	text = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		if r >= '！' && r <= '～' { // i18n-ignore: full-width ASCII
			return r - ('！' - '!') // i18n-ignore
		}
		return r
	}, text)
	if CredentialSyntax.MatchString(text) {
		return true
	}
	// Keep word boundaries for short labels. Compact matching handles compound
	// names, including qualified credentials disguised as usage metrics.
	if credentialTopic.MatchString(CompactQuery(text)) {
		return true
	}
	words := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, text)
	return credentialWord.MatchString(tokenMetric.ReplaceAllString(words, " "))
}

func CompactQuery(query string) string {
	compact := strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' {
			r -= '！' - '!'
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, query)
	return compact
}
