package runtimepkg

import (
	"bytes"
	"path"
	"slices"

	"github.com/tdewolff/parse/v2/js"
)

// packedTS is an asset's file without the comments of its TypeScript (the hooks of the Claude Code plugin), which are for the
// people reading integrations/, as in packedJS. Nothing here parses types, so only comments go: all other tokens, spaces and line
// breaks stay, and a line has the same number as in integrations/.
func packedTS(rel string, data []byte) []byte {
	if path.Ext(rel) != ".ts" {
		return data
	}
	out, _ := stripTSComments(data)
	return out
}

// stripTSComments returns src without the comments that stripJSComments removes. ok is false, and src comes back as it is, when src
// does not lex, when a `/` in it could be read in two ways, or when the result has another token or one on another line. No syntax
// tree tells of a wrong reading here, and what follows a `/` taken wrongly can look like a comment.
func stripTSComments(src []byte) (out []byte, ok bool) {
	stripped, _, ok := withoutComments(src, false)
	if !ok {
		return src, false
	}
	want, read := tokenLines(src)
	got, readAgain := tokenLines(stripped)
	if !read || !readAgain || !slices.Equal(want, got) {
		return src, false
	}
	return stripped, true
}

type tokenLine struct {
	kind js.TokenType
	text string
	line int
}

// tokenLines is every token of src and every comment that stays, each with the line it starts on. ok is false when src does not
// lex, or when only a parser could say whether a `/` in it divides or starts a regular expression.
func tokenLines(src []byte) (found []tokenLine, ok bool) {
	line, sure := 1, true
	var code []tokenLine // without the comments
	lexed := scanJS(src, func(tt js.TokenType, text []byte) {
		at := tokenLine{tt, string(text), line}
		line += bytes.Count(text, []byte("\n"))
		switch {
		case tt == js.WhitespaceToken, tt == js.LineTerminatorToken, isComment(tt) && !keptComment(text):
			return
		case tt == js.DivToken, tt == js.DivEqToken, tt == js.RegExpToken:
			sure = sure && !unsureSlash(code)
		}
		found = append(found, at)
		if !isComment(tt) {
			code = append(code, at)
		}
	})
	return found, lexed && sure
}

// unsureSlash: a `/` after these tokens may be read either way. A `)` ends `if (a)` or a call, a `}` a block or an object, a `>` a
// comparison or a type; a `!` stands before a value or after one, and a word like `in` can be the name of a property.
func unsureSlash(code []tokenLine) bool {
	before := func(n int) tokenLine { // the n-th last token
		if n > len(code) {
			return tokenLine{kind: js.ErrorToken}
		}
		return code[len(code)-n]
	}
	property := func(n int) bool { return before(n+1).kind == js.DotToken || before(n+1).kind == js.OptChainToken }
	keyword := func(n int) bool { return regexKeywords[before(n).text] && !property(n) }
	switch last := before(1); last.kind {
	case js.CloseParenToken, js.CloseBraceToken, js.GtToken, js.GtGtToken, js.GtGtGtToken:
		return true
	case js.NotToken:
		value := before(2)
		closes := value.kind == js.CloseParenToken || value.kind == js.CloseBraceToken || value.kind == js.CloseBracketToken
		return closes || value.kind != js.ErrorToken && !js.IsPunctuator(value.kind) && !js.IsOperator(value.kind) && !keyword(2)
	default:
		return regexKeywords[last.text] && property(1)
	}
}
