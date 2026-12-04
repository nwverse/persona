// Package textx is the toy's text library.
package textx

import "strings"

// OneLine joins s's lines.
func OneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
