package shellcmd

import (
	"path/filepath"
	"strings"
)

// JoinContinuedLines removes POSIX backslash-newline line continuations, so a token split over lines (`o\\\np`) is
// whole before its text is matched.
func JoinContinuedLines(command string) string {
	return strings.NewReplacer("\\\r\n", "", "\\\n", "").Replace(command)
}

// MentionsWord finds word after the shell removes line continuations, quotes and escapes, alone or as the last part of
// a path: `o'p'` and `/usr/bin/op` mention op.
func MentionsWord(command, word string) bool {
	cleaned := strings.NewReplacer("'", "", "\"", "", "\\", "").Replace(JoinContinuedLines(command))
	for _, token := range strings.FieldsFunc(cleaned, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || strings.ContainsRune(";&|(){}<>", r)
	}) {
		if token == word || filepath.Base(token) == word {
			return true
		}
	}
	return false
}
