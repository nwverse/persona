package runtimepkg

import (
	"bytes"
	"unicode/utf8"

	"github.com/tdewolff/parse/v2/js"
)

// Place is a place in a source: its line and column, which count from 1 (columns in UTF-16 units, as Node writes them),
// and the text around it.
type Place struct {
	Line, Column int
	Text         string
}

// placeText is how much of a line Place shows on each side of the place.
const placeText = 100

// SourcePosition leads a stack trace back to integrations/: the place in src, a runtime package's script, of what stands
// at line and column of packed, the same script as Generate packs it. The two files have the same tokens in the same order
// (packedJS). ok is false when they do not, when one of them cannot be read as JavaScript, or when packed has nothing
// there.
func SourcePosition(src, packed []byte, line, column int) (place Place, ok bool) {
	at, ok := offsetOf(packed, line, column)
	if !ok {
		return Place{}, false
	}
	from, fromOK := tokenStarts(packed)
	to, toOK := tokenStarts(src)
	if !fromOK || !toOK || len(from) != len(to) {
		return Place{}, false
	}
	for i := len(from) - 1; i >= 0; i-- {
		if from[i].offset > at {
			continue
		}
		if from[i].text != to[i].text {
			return Place{}, false
		}
		// Between two tokens, where only a space stands, it is the end of the one before.
		return placeOf(src, to[i].offset+min(at-from[i].offset, len(to[i].text))), true
	}
	return Place{}, false
}

type tokenStart struct {
	offset int
	text   string
}

// tokenStarts are src's tokens and where each starts, false when src does not lex. A `#!` line is one; comments are not.
func tokenStarts(src []byte) (found []tokenStart, ok bool) {
	head, body := splitHashbang(src)
	found = []tokenStart{{0, string(head)}}
	at := len(head)
	ok = scanJS(body, func(tt js.TokenType, text []byte) {
		if tt != js.WhitespaceToken && tt != js.LineTerminatorToken && !isComment(tt) {
			found = append(found, tokenStart{at, string(text)})
		}
		at += len(text)
	})
	return found, ok
}

// offsetOf is where line and column are in text, false when the line has no such column.
func offsetOf(text []byte, line, column int) (offset int, ok bool) {
	for n := 1; n < line; n++ {
		end, brk := lineEnd(text[offset:])
		if brk == 0 {
			return 0, false
		}
		offset += end + brk
	}
	end, _ := lineEnd(text[offset:])
	for unit := 1; unit < column; {
		if end == 0 {
			return 0, false
		}
		r, size := utf8.DecodeRune(text[offset:])
		unit += utf16Units(r)
		offset, end = offset+size, end-size
	}
	return offset, column > 0 && line > 0
}

// placeOf is the place at offset in text.
func placeOf(text []byte, offset int) Place {
	line, start := 1, 0
	end, brk := lineEnd(text)
	for brk > 0 && start+end < offset {
		start += end + brk
		line++
		end, brk = lineEnd(text[start:])
	}
	column := 1
	for _, r := range string(text[start:offset]) {
		column += utf16Units(r)
	}
	from, to := max(start, offset-placeText), min(start+end, offset+placeText)
	for from > start && !utf8.RuneStart(text[from]) {
		from--
	}
	for to < start+end && !utf8.RuneStart(text[to]) {
		to++
	}
	return Place{Line: line, Column: column, Text: string(bytes.TrimSpace(text[from:max(from, to)]))}
}

// lineEnd is how long text's first line is, and how long the line break after it (0: there is none).
func lineEnd(text []byte) (end, brk int) {
	for i, c := range text {
		switch {
		case c == '\r' && i+1 < len(text) && text[i+1] == '\n':
			return i, 2
		case c == '\r', c == '\n':
			return i, 1
		case c == 0xE2 && (bytes.HasPrefix(text[i:], []byte("\u2028")) || bytes.HasPrefix(text[i:], []byte("\u2029"))):
			return i, 3
		}
	}
	return len(text), 0
}

func utf16Units(r rune) int {
	if r > 0xFFFF {
		return 2
	}
	return 1
}
