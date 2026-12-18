package telemetry

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// TextMost is the most characters of free text that leave in one record.
const TextMost = 256

// Unlisted is the name a span leaves with when its own is not on the allowlist: it is still counted and timed, and
// the name is never sent.
const Unlisted = "unlisted"

// Egress holds what telemetry sends: names and keys only from the allowlist, values only of their key's kind, free
// text only scrubbed. A nil *Egress lets no attribute and no text through.
type Egress struct {
	scrub  *errreport.Scrubber
	routes map[string]bool
}

// NewEgress hides these machine names, host names and user names in free text (errreport.NewScrubber), and lets
// through the route templates routes lists: the patterns a program serves.
func NewEgress(names, routes []string) *Egress {
	e := &Egress{scrub: errreport.NewScrubber(names...), routes: map[string]bool{}}
	for _, r := range routes {
		if routeShape.MatchString(r) {
			e.routes[r] = true
		}
	}
	return e
}

var (
	// a route template: segments of lowercase words, versions and {params}
	routeShape = lazyre.New(`^(/([a-z][a-z0-9._-]*|\{[A-Za-z_][A-Za-z0-9_]*(\.\.\.)?\}))+/?$|^/$`)
	token      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	instanceID = lazyre.New(`^[0-9a-f]{16,32}$`)
	methods    = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	// a URL as scrubbing leaves it (scheme://<host>/path): the whole of it goes
	urlWord = lazyre.New(`\b[A-Za-z][A-Za-z0-9+.-]{1,15}://\S*`)
	// what is left of a path once scrubbed: any word with a slash or a backslash in it
	pathWord = lazyre.New(`[^\s"'()\[\]{}<>,;=]*[/\\][^\s"'()\[\]{}<>,;=]*`)
	// a run of text outside ASCII: words in the user's language, never the code's
	nonASCII = lazyre.New(`[^\x00-\x7f]+(?:[\s\p{P}]*[^\x00-\x7f]+)*`)
	// long numbers: phone numbers, account and chat ids
	longNumber = lazyre.New(`\+?\d[\d-]{6,}`)
)

// SpanName is the name a span leaves with: its own when the allowlist has it or it is "<METHOD> <route>" for a served
// route, Unlisted otherwise.
func (e *Egress) SpanName(name string) string {
	if spanNames[name] {
		return name
	}
	if method, route, ok := strings.Cut(name, " "); ok && e != nil && slices.Contains(methods, method) && e.routes[route] {
		return name
	}
	return Unlisted
}

// String says whether the attribute key = v may leave: key is on the allowlist and v fits its kind.
func (e *Egress) String(name, v string) bool {
	k, ok := keys[name]
	if !ok || e == nil {
		return false
	}
	switch k.kind {
	case kindEnum:
		return slices.Contains(k.values, v)
	case kindRoute:
		return e.routes[v]
	case kindToken:
		return token.MatchString(v) && e.scrub.Text(v) == v
	case kindID:
		return instanceID.MatchString(v)
	}
	return false
}

// Int says whether an integer attribute key may leave.
func (e *Egress) Int(name string) bool { return e.is(name, kindInt) }

// Float says whether a number attribute key may leave.
func (e *Egress) Float(name string) bool { return e.is(name, kindFloat) }

// Bool says whether a boolean attribute key may leave.
func (e *Egress) Bool(name string) bool { return e.is(name, kindBool) }

func (e *Egress) is(name string, kind int) bool { return e != nil && keys[name].kind == kind }

// Text is free text (a log line) as it may leave: scrubbed as an error report's message is, then without URLs, paths,
// text outside ASCII and long numbers, and at most TextMost characters.
func (e *Egress) Text(s string) string {
	if e == nil {
		return ""
	}
	s = e.scrub.Message(s)
	s = urlWord.ReplaceAllString(s, "<url>")
	s = pathWord.ReplaceAllString(s, "<path>")
	s = nonASCII.ReplaceAllString(s, "<text>")
	s = longNumber.ReplaceAllString(s, "<n>")
	if utf8.RuneCountInString(s) > TextMost {
		s = string([]rune(s)[:TextMost-1]) + "…"
	}
	return s
}
