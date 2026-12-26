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
// does not lex, or when the result has another token or one on another line.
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
	text string
	line int
}

// tokenLines is every token of src and every comment that stays, each with the line it starts on.
func tokenLines(src []byte) (found []tokenLine, ok bool) {
	line := 1
	ok = scanJS(src, func(tt js.TokenType, text []byte) {
		if tt != js.WhitespaceToken && tt != js.LineTerminatorToken && (!isComment(tt) || keptComment(text)) {
			found = append(found, tokenLine{string(text), line})
		}
		line += bytes.Count(text, []byte("\n"))
	})
	return found, ok
}
