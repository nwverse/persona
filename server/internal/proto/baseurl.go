package proto

import (
	"net/url"
	"strings"
)

// CanonicalProtocolURL returns base in the canonical form its protocol's agent expects. It is the single
// source of truth for protocol Base URL normalization, shared by providers, launchers and probes, and it
// is idempotent:
//
//	CanonicalProtocolURL(CanonicalProtocolURL(base, protocol), protocol) == CanonicalProtocolURL(base, protocol)
//
// Protocol values match ManagedLauncher.API and APIBaseURL:
//
//   - "messages" or "": MessagesBaseURL, a Messages base without a trailing /v1 because Claude Code appends
//     /v1/messages itself.
//   - "chat": keeps /v1 and strips a pasted /chat/completions endpoint suffix.
//   - "responses": strips a pasted /v1/responses endpoint suffix, trims trailing slashes, and adds /v1 to a
//     bare origin so Codex (whose wire_api="responses" appends /responses) posts to /v1/responses. A custom
//     base path (/api/v1, /openai/v1, /v1beta, an Azure deployment prefix and the like) is preserved as
//     written; /v1 is never added twice.
//   - anything else: surrounding spaces and trailing slashes trimmed.
//
// Query strings, fragments, userinfo and invalid or non-hierarchical URLs are handled without panicking
// and without dropping provider parameters: query and fragment text is kept verbatim, userinfo stays in
// the authority, and an invalid URL is returned trimmed of surrounding whitespace, never rewritten.
func CanonicalProtocolURL(base, protocol string) string {
	switch protocol {
	case "", "messages":
		return MessagesBaseURL(base)
	case "chat":
		return trimSinglePathSuffix(base, "/chat/completions")
	case "responses":
		return canonicalResponsesBaseURL(base)
	default:
		return strings.TrimRight(strings.TrimSpace(base), "/")
	}
}

// canonicalResponsesBaseURL implements the "responses" branch of CanonicalProtocolURL. The path is edited by
// slicing the original string, so the scheme, host, userinfo, percent-encoding, query and fragment keep
// exactly the spelling the user gave.
func canonicalResponsesBaseURL(base string) string {
	s := strings.TrimSpace(base)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Opaque != "" {
		// Invalid, relative or opaque input: never guess a path for it and never mutate it.
		return s
	}
	// Split off the query and fragment so path normalization cannot touch provider parameters.
	main, suffix := s, ""
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		main, suffix = s[:i], s[i:]
	}
	// Strip only a pasted versioned endpoint; a bare /responses deployment prefix is preserved.
	main = trimVersionedEndpointSuffix(main, "/responses")
	main = strings.TrimRight(main, "/")
	scheme := strings.Index(main, "://")
	if scheme < 0 {
		return main + suffix
	}
	authority := scheme + len("://")
	if strings.IndexByte(main[authority:], '/') < 0 {
		// Bare origin: Codex appends /responses itself, so the base must carry the OpenAI-standard /v1.
		return main + "/v1" + suffix
	}
	return main + suffix
}
