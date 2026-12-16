package nodekit

import "strings"

// ShellQuote makes s one word that reads back as s in the shells a node runs commands in or types them into: the sh
// family and fish. Safe characters stay bare; anything else is single-quoted, with each quote and each backslash put
// outside the quotes, backslash-escaped.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return "'" + shellQuoteEscapes.Replace(s) + "'"
}

// shellQuoteEscapes closes ShellQuote's quotes around each quote and backslash in the text: inside single quotes fish
// still takes \' and \\ as escapes, so a backslash before a quote goes outside the quotes (#2867).
var shellQuoteEscapes = strings.NewReplacer(`'`, `'\''`, `\`, `'\\'`)

// ShellWords splits s into words as a POSIX shell would before expanding anything: blanks separate, quotes and
// backslashes are removed, and an unquoted ; & | && || is a word of its own. Nothing is expanded or run.
func ShellWords(s string) []string {
	var words []string
	var cur strings.Builder
	in := false
	flush := func() {
		if in {
			words = append(words, cur.String())
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		case c == '\'':
			in = true
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				cur.WriteString(s[i+1:])
				i = len(s)
				continue
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
		case c == '"':
			in = true
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
		case c == '\\':
			in = true
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		case c == ';' || c == '&' || c == '|':
			flush()
			op := string(c)
			if c != ';' && i+1 < len(s) && s[i+1] == c {
				op += string(c)
				i++
			}
			words = append(words, op)
		default:
			in = true
			cur.WriteByte(c)
		}
	}
	flush()
	return words
}
