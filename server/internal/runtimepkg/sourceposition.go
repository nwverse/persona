package runtimepkg

import (
	"bytes"
	"unicode/utf8"

	"github.com/tdewolff/parse/v2/js"
)

// SourcePosition leads a stack trace back to integrations/: the line and column in src, a runtime package's script, of
// what stands at line and column of packed, the same script as Generate packs it. Both count from 1 and columns are
// UTF-16 units, as Node writes them. The two files have the same tokens in the same order (packedJS). ok is false when
// they do not, or when packed has nothing there.
func SourcePosition(src, packed []byte, line, column int) (srcLine, srcColumn int, ok bool) {
	at, ok := offsetOf(packed, line, column)
	if !ok {
		return 0, 0, false
	}
	from, to := tokenStarts(packed), tokenStarts(src)
	if len(from) != len(to) {
		return 0, 0, false
	}
	for i := len(from) - 1; i >= 0; i-- {
		if from[i].offset > at {
			continue
		}
		if from[i].text != to[i].text {
			return 0, 0, false
		}
		// Between two tokens, where only a space stands, it is the end of the one before.
		srcLine, srcColumn = positionOf(src, to[i].offset+min(at-from[i].offset, len(to[i].text)))
		return srcLine, srcColumn, true
	}
	return 0, 0, false
}

type tokenStart struct {
	offset int
	text   string
}

// tokenStarts are src's tokens and where each starts. A `#!` line is one; comments are not.
func tokenStarts(src []byte) []tokenStart {
	head, body := splitHashbang(src)
	found := []tokenStart{{0, string(head)}}
	at := len(head)
	scanJS(body, func(tt js.TokenType, text []byte) {
		if tt != js.WhitespaceToken && tt != js.LineTerminatorToken && !isComment(tt) {
			found = append(found, tokenStart{at, string(text)})
		}
		at += len(text)
	})
	return found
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

// positionOf is the line and the column of offset in text.
func positionOf(text []byte, offset int) (line, column int) {
	line = 1
	start := 0
	for {
		end, brk := lineEnd(text[start:])
		if brk == 0 || start+end >= offset {
			break
		}
		start += end + brk
		line++
	}
	column = 1
	for _, r := range string(text[start:offset]) {
		column += utf16Units(r)
	}
	return line, column
}

// lineEnd is how long text's first line is, and how long the line break after it (0: there is none).
func lineEnd(text []byte) (end, brk int) {
	for i, r := range string(text) {
		switch r {
		case '\r':
			if bytes.HasPrefix(text[i+1:], []byte("\n")) {
				return i, 2
			}
			return i, 1
		case '\n':
			return i, 1
		case '\u2028', '\u2029':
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
