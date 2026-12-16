package nodekit

import (
	"reflect"
	"testing"
)

func TestShellQuoteReadsBackAsOneWord(t *testing.T) {
	for _, s := range []string{`a\';touch PWNED;#`, `trailing\`, `\\server\share`, `it's`, `\'`, `'\''`, "two\nlines", "$HOME $(touch PWNED) `touch PWNED`", `"double" and !bang`, ""} {
		q := ShellQuote(s)
		in := false
		for i := 0; i < len(q); i++ {
			switch {
			case q[i] == '\'':
				in = !in
			case q[i] == '\\' && in:
				t.Errorf("ShellQuote(%q) = %s: backslash inside quotes", s, q)
			case q[i] == '\\':
				i++
			}
		}
		if got := ShellWords(q); !reflect.DeepEqual(got, []string{s}) {
			t.Errorf("ShellQuote(%q) = %s reads back as %q", s, q, got)
		}
	}
}
