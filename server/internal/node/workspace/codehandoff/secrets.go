package codehandoff

import (
	"bytes"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// What looks like a credential stops the whole handoff, so nobody finds out later that one went along: by the file's
// name (identity.TransferSecretPath, as file_transfer) and by its content. The check is a net, not a proof; it names
// files and never shows what it found.

// tokenPattern are credentials with a form of their own.
var tokenPattern = lazyre.New(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----|\b(?:` + strings.Join([]string{
	`sk-(?:proj-|live-|ant-|svcacct-)?[A-Za-z0-9_-]{20,}`,
	`(?:rk|sk)_live_[A-Za-z0-9]{16,}`,
	`gh[pousr]_[A-Za-z0-9]{30,}`,
	`github_pat_[A-Za-z0-9_]{30,}`,
	`A(?:KIA|SIA)[0-9A-Z]{16}`,
	`AIza[0-9A-Za-z_-]{35}`,
	`xox[baprs]-[A-Za-z0-9-]{10,}`,
	`xapp-\d-[A-Za-z0-9-]{10,}`,
	`glpat-[A-Za-z0-9_-]{20,}`,
	`npm_[A-Za-z0-9]{30,}`,
	`hf_[A-Za-z0-9]{30,}`,
	`pypi-[A-Za-z0-9_-]{40,}`,
}, "|") + `)`)

// assignmentPattern is a quoted value given to a name that says it is a credential, and a password in a URL.
var assignmentPattern = lazyre.New(`(?i)(?:password|passwd|secret[_-]?key|private[_-]?key|encryption[_-]?key|api[_-]?key|api[_-]?secret|access[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|client[_-]?secret|app[_-]?secret|signing[_-]?secret)["'\x60]?\s*[:=]\s*["'\x60]([^\s"'\x60]{12,})["'\x60]|[a-z][a-z0-9+.-]*://[^\s/:@"'\x60]+:([^\s/@"'\x60]{8,})@`)

// secretName reports whether p is a credential by its name.
func secretName(p string) bool { return identity.TransferSecretPath(p) }

// secretContent reports whether data holds something that looks like a credential.
func secretContent(data []byte) bool {
	if tokenHit(data) {
		return true
	}
	for _, m := range assignmentPattern.FindAllSubmatch(data, -1) {
		if looksRandom(string(bytes.Join(m[1:], nil))) {
			return true
		}
	}
	return false
}

func tokenHit(data []byte) bool {
	for _, m := range tokenPattern.FindAll(data, -1) {
		if bytes.HasPrefix(m, []byte("-----")) || looksRandom(string(m)) {
			return true
		}
	}
	return false
}

var placeholder = lazyre.New(`(?i)example|placeholder|changeme|change_me|your[_-]|dummy|fake|redacted|sample|insert[_-]|replace[_-]|xxxx|\*\*\*|\.\.\.|^[<$%{]`)

// looksRandom leaves out placeholders and plain words: a credential mixes letters and digits and repeats little.
func looksRandom(v string) bool {
	if placeholder.MatchString(v) {
		return false
	}
	letters, digits, kinds := false, false, map[rune]bool{}
	for _, r := range v {
		letters, digits = letters || unicode.IsLetter(r), digits || unicode.IsDigit(r)
		kinds[r] = true
	}
	return letters && digits && len(kinds) >= 8
}
