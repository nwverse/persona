package agentbrowser

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/permissionmodel"
)

// Explicit side-effect classification values of one agent_browser_run script. The classification
// is computed on the Hub from the script itself and never taken from the caller.
const (
	runClassReadOnly = "read_only"
	runClassMutating = "mutating"
)

// MaxScriptBytes bounds one agent_browser_run script body.
const MaxScriptBytes = 64 << 10

// runClassification is the explicit read-only vs mutating classification plus the compound
// sub-domains the script touches.
type runClassification struct {
	class         string
	moneySpending bool
	healthPrivacy bool
	credentials   bool
}

// readOnly reports whether the script was classified as read-only.
func (c runClassification) readOnly() bool { return c.class == runClassReadOnly }

// subDomains returns the compound sub-domains the script touches.
func (c runClassification) subDomains() []permissionmodel.SubDomain {
	var out []permissionmodel.SubDomain
	if c.moneySpending {
		out = append(out, permissionmodel.SubMoneySpending)
	}
	if c.healthPrivacy {
		out = append(out, permissionmodel.SubHealthPrivacy)
	}
	if c.credentials {
		out = append(out, permissionmodel.SubPasswordsLogin)
	}
	return out
}

var (
	cdpWordRe      = regexp.MustCompile(`(?i)(?:\.\s*cdp\s*\(|\[\s*["']cdp["']\s*\]|\bcdp\b)`)
	cdpDomainRe    = regexp.MustCompile(`\b(?:Page|Browser|Network|Runtime|Target|Storage|DOM|Input|Fetch|Emulation|Log|Security|WebAuthn|IndexedDB|DOMStorage|CacheStorage|IO|Extensions|FileSystem)\.[A-Z][A-Za-z0-9]+`)
	dangerSchemeRe = regexp.MustCompile(`(?i)\b(?:javascript|data|file|blob|chrome|chrome-extension|ftp|ws|wss|view-source|vbscript|mailto)\s*:`)
	httpsURLRe     = regexp.MustCompile(`(?i)https://[^\s"'` + "`" + `)\]]+`)
	httpURLRe      = regexp.MustCompile(`(?i)http://`)
	moneyWordRe    = regexp.MustCompile(`(?i)\b(checkout|payment|purchase|billing|invoice|stripe|paypal|alipay|wechatpay|transfer|money|price|place order|order now|buy now)\b`)
	healthWordRe   = regexp.MustCompile(`(?i)\b(health|medical|patient|prescription|diagnosis|clinical|lab result|insurance)\b`)
	credWordRe     = regexp.MustCompile(`(?i)\b(password|passcode|passwd|otp|mfa|2fa|secret|credential|api[ _-]?key|access[ _-]?token|private key)\b`)
)

// forbiddenScriptTokens are the hard fail-closed security boundaries. Every other construct
// that is not proven read-only by the positive lexer/parser below is classified mutating.
var forbiddenScriptTokens = []string{
	"browser.cookies", "document.cookie", "cookiestore", "getallcookies", "getcookies",
	"setcookie", "deletecookie", "clearcookies", "exportcookies", "storagestate",
	"op://", "secret_fill", "fillsecret", "secretfill", "__personasecret",
	"takeovertaskspace", "claimtaskspace", "listtaskspaces", "taskspace(",
	"constructor", "__proto__", "prototype",
}

const (
	jsTokEOF    = 0
	jsTokIdent  = 1
	jsTokString = 2
	jsTokNumber = 3
	jsTokPunct  = 4
)

type jsToken struct {
	kind int
	val  string
}

func isJSIdentStart(c byte) bool {
	return c == '_' || c == '$' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func isJSIdentPart(c byte) bool {
	return isJSIdentStart(c) || c >= '0' && c <= '9'
}

func isJSHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func lexJSScript(script string) ([]jsToken, bool) {
	out := make([]jsToken, 0, len(script)/3+1)
	i := 0
	for i < len(script) {
		c := script[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f' {
			i++
			continue
		}
		if c == '/' && i+1 < len(script) && script[i+1] == '/' {
			i += 2
			for i < len(script) && script[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(script) && script[i+1] == '*' {
			i += 2
			closed := false
			for i+1 < len(script) {
				if script[i] == '*' && script[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false
			}
			continue
		}
		if isJSIdentStart(c) {
			start := i
			i++
			for i < len(script) && isJSIdentPart(script[i]) {
				i++
			}
			if i < len(script) && script[i] == '\\' {
				return nil, false
			}
			out = append(out, jsToken{kind: jsTokIdent, val: script[start:i]})
			continue
		}
		if c >= '0' && c <= '9' {
			start := i
			i++
			for i < len(script) && script[i] >= '0' && script[i] <= '9' {
				i++
			}
			if i+1 < len(script) && script[i] == '.' && script[i+1] >= '0' && script[i+1] <= '9' {
				i++
				for i < len(script) && script[i] >= '0' && script[i] <= '9' {
					i++
				}
			}
			if i < len(script) && (isJSIdentStart(script[i]) || script[i] == '.') {
				return nil, false
			}
			out = append(out, jsToken{kind: jsTokNumber, val: script[start:i]})
			continue
		}
		if c == '"' || c == '\'' {
			quote := c
			i++
			var decoded strings.Builder
			closed := false
			for i < len(script) {
				ch := script[i]
				if ch == quote {
					i++
					closed = true
					break
				}
				if ch == '\n' || ch == '\r' {
					return nil, false
				}
				if ch != '\\' {
					decoded.WriteByte(ch)
					i++
					continue
				}
				i++
				if i >= len(script) {
					return nil, false
				}
				esc := script[i]
				i++
				switch esc {
				case 'n':
					decoded.WriteByte('\n')
				case 'r':
					decoded.WriteByte('\r')
				case 't':
					decoded.WriteByte('\t')
				case 'b', 'f', 'v', '0':
					decoded.WriteByte(esc)
				case 'x':
					if i+1 >= len(script) || !isJSHex(script[i]) || !isJSHex(script[i+1]) {
						return nil, false
					}
					decoded.WriteByte(byte(hexNibble(script[i])<<4 | hexNibble(script[i+1])))
					i += 2
				case 'u':
					if i < len(script) && script[i] == '{' {
						return nil, false
					}
					if i+3 >= len(script) || !isJSHex(script[i]) || !isJSHex(script[i+1]) || !isJSHex(script[i+2]) || !isJSHex(script[i+3]) {
						return nil, false
					}
					r := rune(hexNibble(script[i])<<12 | hexNibble(script[i+1])<<8 | hexNibble(script[i+2])<<4 | hexNibble(script[i+3]))
					decoded.WriteRune(r)
					i += 4
				default:
					decoded.WriteByte(esc)
				}
			}
			if !closed {
				return nil, false
			}
			out = append(out, jsToken{kind: jsTokString, val: decoded.String()})
			continue
		}
		if c == '`' {
			return nil, false
		}
		switch c {
		case '(', ')', '{', '}', '.', ',', ';', ':', '=', '+', '-', '*', '/', '%', '!', '?', '<', '>', '&', '|', '^', '~', '[', ']', '#', '@', '\\', '\'':
			out = append(out, jsToken{kind: jsTokPunct, val: string(c)})
			i++
		default:
			return nil, false
		}
	}
	out = append(out, jsToken{kind: jsTokEOF})
	return out, true
}

func hexNibble(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

type jsParser struct {
	tokens   []jsToken
	pos      int
	declared map[string]bool
}

func (p *jsParser) peek() jsToken { return p.tokens[p.pos] }

func (p *jsParser) next() jsToken {
	t := p.tokens[p.pos]
	if t.kind != jsTokEOF {
		p.pos++
	}
	return t
}

func (p *jsParser) accept(kind int, val string) bool {
	t := p.peek()
	if t.kind == kind && (val == "" || t.val == val) {
		p.pos++
		return true
	}
	return false
}

func (p *jsParser) punct(val string) bool { return p.accept(jsTokPunct, val) }

var readOnlyPageMethods = map[string]bool{
	"url": true, "title": true, "snapshot": true, "content": true, "textContent": true,
	"innerText": true, "getAttribute": true, "hasAttribute": true, "count": true, "exists": true,
	"isVisible": true, "isEnabled": true, "isChecked": true, "ariaSnapshot": true, "screenshot": true,
	"waitForSelector": true, "waitForURL": true, "waitForEvent": true, "locator": true,
	"getByRole": true, "getByText": true, "getByLabel": true, "getByPlaceholder": true,
	"getByTestId": true, "allTextContents": true, "allInnerTexts": true, "text": true,
}

var readOnlyTaskMethods = map[string]bool{"page": true, "pages": true, "getPage": true}

var readOnlyJSONMethods = map[string]bool{"stringify": true, "parse": true}

var readOnlyValueMethods = map[string]bool{
	"text": true, "allTextContents": true, "allInnerTexts": true, "count": true, "getAttribute": true,
	"hasAttribute": true, "isVisible": true, "isEnabled": true, "isChecked": true, "exists": true,
	"ariaSnapshot": true, "snapshot": true, "url": true, "title": true, "content": true,
	"innerText": true, "textContent": true, "waitForSelector": true, "waitForURL": true, "screenshot": true,
	"join": true, "split": true, "trim": true, "toLowerCase": true, "toUpperCase": true, "replace": true,
	"startsWith": true, "endsWith": true, "padStart": true, "padEnd": true, "toString": true,
	"slice": true, "includes": true, "indexOf": true, "at": true, "concat": true, "substring": true,
	"charAt": true, "keys": true, "values": true, "entries": true, "map": true, "filter": true,
	"find": true, "some": true, "every": true, "reduce": true, "json": true, "stringify": true, "parse": true,
}

func readOnlyScriptAllowed(script string) bool {
	tokens, ok := lexJSScript(script)
	if !ok {
		return false
	}
	p := &jsParser{tokens: tokens, declared: map[string]bool{}}
	for p.peek().kind != jsTokEOF {
		if p.punct(";") {
			continue
		}
		switch {
		case p.peek().kind == jsTokIdent && (p.peek().val == "const" || p.peek().val == "let"):
			p.next()
			name := p.peek()
			if name.kind != jsTokIdent || isReservedJSWord(name.val) {
				return false
			}
			p.next()
			if !p.punct("=") || !p.parseExpr() {
				return false
			}
			p.declared[name.val] = true
			p.punct(";")
		case p.peek().kind == jsTokIdent && p.peek().val == "return":
			p.next()
			if p.peek().kind == jsTokEOF || p.punct(";") {
				continue
			}
			if !p.parseExpr() {
				return false
			}
			p.punct(";")
		default:
			if !p.parseExpr() {
				return false
			}
			p.punct(";")
		}
	}
	return true
}

func isReservedJSWord(s string) bool {
	switch s {
	case "page", "task", "window", "globalThis", "document", "Reflect", "eval", "Function",
		"import", "fetch", "XMLHttpRequest", "global", "self", "process", "require", "module",
		"exports", "arguments", "this", "super", "new", "function", "async", "await", "class",
		"return", "const", "let", "var", "if", "else", "for", "while", "do", "try", "catch",
		"finally", "throw", "delete", "typeof", "void", "in", "instanceof", "yield", "with",
		"switch", "case", "default", "break", "continue", "debugger":
		return true
	}
	return false
}

func (p *jsParser) parseExpr() bool {
	if p.peek().kind == jsTokIdent && p.peek().val == "await" {
		p.next()
		return p.parseExpr()
	}
	if p.peek().kind == jsTokPunct && (p.peek().val == "!" || p.peek().val == "-") {
		p.next()
		return p.parseExpr()
	}
	return p.parsePostfix()
}

func (p *jsParser) parsePostfix() bool {
	_, rootKind, ok := p.parsePrimary()
	if !ok {
		return false
	}
	for {
		if p.peek().kind == jsTokPunct && p.peek().val == "[" {
			return false
		}
		if !p.punct(".") {
			break
		}
		prop := p.peek()
		if prop.kind != jsTokIdent {
			return false
		}
		p.next()
		if p.punct("(") {
			argsOK := true
			if !p.punct(")") {
				for {
					if !p.parseExpr() {
						argsOK = false
						break
					}
					if p.punct(")") {
						break
					}
					if !p.punct(",") {
						argsOK = false
						break
					}
				}
			}
			if !argsOK || !methodAllowed(rootKind, prop.val) {
				return false
			}
			rootKind = "call"
			continue
		}
		if prop.val != "length" || rootKind == "page" || rootKind == "task" || rootKind == "JSON" {
			return false
		}
		rootKind = "prop"
	}
	if rootKind == "page" || rootKind == "task" || rootKind == "JSON" {
		return false
	}
	return true
}

func methodAllowed(rootKind, method string) bool {
	switch rootKind {
	case "page":
		return readOnlyPageMethods[method]
	case "task":
		return readOnlyTaskMethods[method]
	case "JSON":
		return readOnlyJSONMethods[method]
	case "call", "prop", "local", "group", "literal":
		return readOnlyValueMethods[method]
	}
	return false
}

func (p *jsParser) parsePrimary() (string, string, bool) {
	t := p.peek()
	switch t.kind {
	case jsTokString, jsTokNumber:
		p.next()
		return "", "literal", true
	case jsTokIdent:
		switch t.val {
		case "true", "false", "null", "undefined":
			p.next()
			return "", "literal", true
		case "page":
			p.next()
			return "page", "page", true
		case "task":
			p.next()
			return "task", "task", true
		case "JSON":
			p.next()
			return "JSON", "JSON", true
		}
		if p.declared[t.val] && !isReservedJSWord(t.val) {
			p.next()
			return "", "local", true
		}
		return "", "", false
	case jsTokPunct:
		switch t.val {
		case "(":
			p.next()
			if !p.parseExpr() || !p.punct(")") {
				return "", "", false
			}
			return "", "group", true
		case "{":
			p.next()
			if p.punct("}") {
				return "", "literal", true
			}
			for {
				key := p.peek()
				if key.kind != jsTokIdent && key.kind != jsTokString && key.kind != jsTokNumber {
					return "", "", false
				}
				p.next()
				if !p.punct(":") || !p.parseExpr() {
					return "", "", false
				}
				if p.punct("}") {
					return "", "literal", true
				}
				if !p.punct(",") {
					return "", "", false
				}
			}
		}
	}
	return "", "", false
}

// ClassifyRunScript validates one agent_browser_run script and classifies it explicitly as
// read-only or mutating plus the compound domains it touches. Only scripts proven read-only by
// the strict positive lexer/parser allowlist are read-only; every other script or construct
// defaults to mutating. Raw CDP commands, browser cookies, op:// secret fill, task-space escape
// APIs, disallowed URL schemes and non-allowlisted HTTPS origins fail closed.
func classifyRunScript(script string, policy extwire.BrowserSitePolicy) (runClassification, error) {
	if err := ValidateSitePolicy(policy); err != nil {
		return runClassification{}, err
	}
	if strings.TrimSpace(script) == "" {
		return runClassification{}, errors.New("agent browser script is required")
	}
	if len(script) > MaxScriptBytes {
		return runClassification{}, fmt.Errorf("agent browser script exceeds %d bytes", MaxScriptBytes)
	}
	if strings.ContainsRune(script, '\x00') {
		return runClassification{}, errors.New("agent browser script contains a null byte")
	}
	lower := strings.ToLower(script)
	if cdpWordRe.MatchString(script) || cdpDomainRe.MatchString(script) {
		return runClassification{}, errors.New("raw CDP commands are not available to agents")
	}
	for _, token := range forbiddenScriptTokens {
		if !strings.Contains(lower, token) {
			continue
		}
		if token == "op://" || strings.Contains(token, "secret") {
			return runClassification{}, errors.New("secret fill is not available to agents")
		}
		if strings.Contains(token, "cookie") {
			return runClassification{}, errors.New("browser cookie tools are not available to agents")
		}
		return runClassification{}, errors.New("script uses an action that is not available to agents")
	}
	if httpURLRe.MatchString(script) {
		return runClassification{}, errors.New("agent browser scripts only allow canonical HTTPS origins")
	}
	if dangerSchemeRe.MatchString(script) {
		return runClassification{}, errors.New("agent browser scripts reject non-HTTPS URL schemes")
	}
	strippedAbout := strings.ReplaceAll(lower, "about:blank", "")
	if strings.Contains(strippedAbout, "about:") {
		return runClassification{}, errors.New("agent browser scripts reject non-blank about URLs")
	}
	allowed := map[string]bool{}
	for _, site := range policy.Sites {
		allowed[site] = true
	}
	for _, raw := range httpsURLRe.FindAllString(script, -1) {
		trimmed := strings.TrimRight(raw, ".,;:!?")
		u, err := url.Parse(trimmed)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return runClassification{}, errors.New("agent browser script contains an invalid URL")
		}
		origin, err := browsersite.ParseOrigin("https://" + u.Host)
		if err != nil || !allowed[origin] {
			return runClassification{}, errors.New("agent browser script names a site outside the allowlist")
		}
	}
	class := runClassification{class: runClassMutating}
	if readOnlyScriptAllowed(script) {
		class.class = runClassReadOnly
	}
	class.moneySpending = moneyWordRe.MatchString(script)
	class.healthPrivacy = healthWordRe.MatchString(script)
	class.credentials = credWordRe.MatchString(script)
	return class, nil
}
