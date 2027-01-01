package proto

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestCanonicalProtocolURL(t *testing.T) {
	cases := []struct {
		name     string
		protocol string
		in       string
		want     string
	}{
		// responses: bare origins gain /v1 for Codex's wire_api="responses".
		{"responses root", "responses", "https://gateway.example", "https://gateway.example/v1"},
		{"responses root slash", "responses", "https://gateway.example/", "https://gateway.example/v1"},
		{"responses root many slashes", "responses", "https://gateway.example///", "https://gateway.example/v1"},
		{"responses trailing space before slash", "responses", "https://gateway.example/ /", "https://gateway.example/v1"},
		{"responses v1 trailing space before slash", "responses", "https://gateway.example/v1/ /", "https://gateway.example/v1"},
		{"responses custom prefix trailing space slash", "responses", "https://gateway.example/api/v1/ /", "https://gateway.example/api/v1"},
		{"responses pasted endpoint space slash", "responses", "https://gateway.example/v1/responses /", "https://gateway.example/v1"},
		{"responses trailing whitespace", "responses", "https://gateway.example/v1/ \t", "https://gateway.example/v1"},
		{"responses port", "responses", "https://gateway.example:8443", "https://gateway.example:8443/v1"},
		{"responses ipv6", "responses", "http://[::1]:8080", "http://[::1]:8080/v1"},
		{"responses host named v1", "responses", "https://v1", "https://v1/v1"},
		// responses: existing /v1 and custom versioned prefixes stay single-versioned.
		{"responses existing v1", "responses", "https://gateway.example/v1", "https://gateway.example/v1"},
		{"responses existing v1 slash", "responses", "https://gateway.example/v1/", "https://gateway.example/v1"},
		{"responses custom api v1", "responses", "https://gateway.example/api/v1", "https://gateway.example/api/v1"},
		{"responses custom api v1 slash", "responses", "https://gateway.example/api/v1/", "https://gateway.example/api/v1"},
		{"responses openai v1", "responses", "https://gateway.example/openai/v1", "https://gateway.example/openai/v1"},
		{"responses v1beta", "responses", "https://gateway.example/v1beta", "https://gateway.example/v1beta"},
		{"responses v10", "responses", "https://gateway.example/v10", "https://gateway.example/v10"},
		{"responses opencode go", "responses", "https://gateway.example/inference/go/openai/v1", "https://gateway.example/inference/go/openai/v1"},
		{"responses opencode zen slash", "responses", "https://gateway.example/zen/go/openai/v1/", "https://gateway.example/zen/go/openai/v1"},
		{"responses azure deployment", "responses", "https://gateway.example/openai/deployments/demo", "https://gateway.example/openai/deployments/demo"},
		{"responses azure query", "responses", "https://gateway.example/openai/deployments/demo?api-version=2024-10-21", "https://gateway.example/openai/deployments/demo?api-version=2024-10-21"},
		{"responses azure trailing slash query", "responses", "https://gateway.example/openai/deployments/demo/?api-version=2024-10-21", "https://gateway.example/openai/deployments/demo?api-version=2024-10-21"},
		{"responses uppercase scheme host", "responses", "HTTPS://Gateway.Example", "HTTPS://Gateway.Example/v1"},
		{"responses mixed scheme host path", "responses", "Https://Gateway.Example/OpenAI/v1/", "Https://Gateway.Example/OpenAI/v1"},
		{"responses userinfo root", "responses", "https://user:pass@gateway.example", "https://user:pass@gateway.example/v1"},
		{"responses userinfo v1", "responses", "https://user:pass@gateway.example/v1/", "https://user:pass@gateway.example/v1"},
		{"responses query keeps parameters", "responses", "https://gateway.example/v1?api-version=2024", "https://gateway.example/v1?api-version=2024"},
		{"responses root query", "responses", "https://gateway.example/?api-version=2024", "https://gateway.example/v1?api-version=2024"},
		{"responses fragment", "responses", "https://gateway.example/v1#top", "https://gateway.example/v1#top"},
		{"responses root fragment", "responses", "https://gateway.example/#top", "https://gateway.example/v1#top"},
		{"responses query with slash value", "responses", "https://gateway.example/v1?next=https://other.example/", "https://gateway.example/v1?next=https://other.example/"},
		{"responses pasted endpoint", "responses", "https://gateway.example/v1/responses", "https://gateway.example/v1"},
		{"responses pasted endpoint slash", "responses", "https://gateway.example/v1/responses/", "https://gateway.example/v1"},
		{"responses pasted endpoint query", "responses", "https://gateway.example/v1/responses?x=1", "https://gateway.example/v1?x=1"},
		{"responses bare responses prefix", "responses", "https://gateway.example/responses", "https://gateway.example/responses"},
		{"responses bare responses slash", "responses", "https://gateway.example/responses/", "https://gateway.example/responses"},
		{"responses double pasted endpoint", "responses", "https://gateway.example/v1/v1/responses", "https://gateway.example/v1/v1"},
		{"responses encoded path", "responses", "https://gateway.example/team%20x/v1", "https://gateway.example/team%20x/v1"},
		{"responses empty", "responses", "", ""},
		{"responses spaces", "responses", "   ", ""},
		{"responses trims spaces", "responses", "  https://gateway.example  ", "https://gateway.example/v1"},
		{"responses invalid control", "responses", "https://gateway.example/v1/\n\x00", "https://gateway.example/v1/\n\x00"},
		{"responses invalid scheme", "responses", "://bad", "://bad"},
		{"responses relative", "responses", "gateway.example/v1", "gateway.example/v1"},
		{"responses missing host", "responses", "https://", "https://"},
		// messages: unchanged, Claude Code receives a base without /v1.
		{"messages strips v1", "messages", "https://gateway.example/v1", "https://gateway.example"},
		{"messages root", "messages", "https://gateway.example/", "https://gateway.example"},
		{"messages pasted endpoint", "messages", "https://gateway.example/v1/messages", "https://gateway.example"},
		{"messages cross version prefix", "messages", "https://gateway.example/api/v1beta", "https://gateway.example/api/v1beta"},
		{"empty protocol is messages", "", "https://gateway.example/v1/", "https://gateway.example"},
		// chat: unchanged, /v1 kept and pasted endpoint stripped.
		{"chat root", "chat", "https://gateway.example", "https://gateway.example"},
		{"chat pasted endpoint", "chat", "https://gateway.example/v1/chat/completions", "https://gateway.example/v1"},
		{"chat custom prefix", "chat", "https://gateway.example/zen/go/v1/chat/completions/", "https://gateway.example/zen/go/v1"},
		// other protocols: trimmed only.
		{"other trims slash", "custom", " https://gateway.example/custom/ ", "https://gateway.example/custom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CanonicalProtocolURL(tc.in, tc.protocol)
			if got != tc.want {
				t.Fatalf("CanonicalProtocolURL(%q, %q) = %q, want %q", tc.in, tc.protocol, got, tc.want)
			}
			if again := CanonicalProtocolURL(got, tc.protocol); again != got {
				t.Fatalf("not idempotent for %q: %q -> %q -> %q", tc.protocol, tc.in, got, again)
			}
		})
	}
}

func TestCanonicalProtocolGatewayURL(t *testing.T) {
	cases := []struct {
		name     string
		protocol string
		in       string
		want     string
	}{
		{"responses bare origin", "responses", "https://gateway.example", "https://gateway.example/v1"},
		{"responses bare origin slash", "responses", "https://gateway.example/", "https://gateway.example/v1"},
		{"responses existing v1", "responses", "https://gateway.example/v1/", "https://gateway.example/v1"},
		{"responses custom prefix", "responses", "https://gateway.example/api/v1/", "https://gateway.example/api/v1"},
		{"responses endpoint stays distinct", "responses", "https://gateway.example/v1/responses", "https://gateway.example/v1/responses"},
		{"responses trailing space before slash", "responses", "https://gateway.example/ /", "https://gateway.example/v1"},
		{"responses endpoint trailing slash", "responses", "https://gateway.example/v1/responses/", "https://gateway.example/v1/responses"},
		{"responses double v1 stays distinct", "responses", "https://gateway.example/v1/v1", "https://gateway.example/v1/v1"},
		{"responses query preserved", "responses", "https://gateway.example?v=1", "https://gateway.example/v1?v=1"},
		{"responses invalid unchanged", "responses", "https://gateway.example/v1/\x00", "https://gateway.example/v1/\x00"},
		{"messages trims only", "messages", "https://gateway.example/v1/", "https://gateway.example/v1"},
		{"chat keeps endpoint distinct", "chat", "https://gateway.example/v1/chat/completions/", "https://gateway.example/v1/chat/completions"},
		{"other trims", "custom", " https://gateway.example/custom/ ", "https://gateway.example/custom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CanonicalProtocolGatewayURL(tc.in, tc.protocol)
			if got != tc.want {
				t.Fatalf("CanonicalProtocolGatewayURL(%q, %q) = %q, want %q", tc.in, tc.protocol, got, tc.want)
			}
			if again := CanonicalProtocolGatewayURL(got, tc.protocol); again != got {
				t.Fatalf("not idempotent for %q: %q -> %q -> %q", tc.protocol, tc.in, got, again)
			}
		})
	}
}

func TestCanonicalProtocolURLRapidIdempotent(t *testing.T) {
	// Arbitrary strings stay covered for responses, whose canonicalizer is total and idempotent for any input.
	t.Run("responses arbitrary strings", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			raw := rapid.String().Draw(rt, "raw URL")
			got := CanonicalProtocolURL(raw, "responses")
			if again := CanonicalProtocolURL(got, "responses"); again != got {
				rt.Fatalf("not idempotent for %q: %q -> %q -> %q", "responses", raw, got, again)
			}
		})
	})
	t.Run("responses whitespace around slashes", func(t *testing.T) {
		paths := []string{"", "/", "//", "/v1", "/v1/", "/v1/responses", "/api/v1", "/a /", "/ /", " "}
		gaps := []string{"", " ", " /", "/ ", " / "}
		rapid.Check(t, func(rt *rapid.T) {
			raw := "https://" + rapid.SampledFrom([]string{"gateway.example", "Gateway.Example:8443"}).Draw(rt, "host") +
				rapid.SampledFrom(paths).Draw(rt, "path") + rapid.SampledFrom(gaps).Draw(rt, "gap")
			got := CanonicalProtocolURL(raw, "responses")
			if again := CanonicalProtocolURL(got, "responses"); again != got {
				rt.Fatalf("not idempotent: %q -> %q -> %q", raw, got, again)
			}
		})
	})
	// Pre-existing chat, messages and custom trimming is covered on URL-shaped input without trailing
	// whitespace before a slash, which those protocols trim differently on a second pass.
	t.Run("all protocols URL shaped", func(t *testing.T) {
		protocols := []string{"", "messages", "chat", "responses", "custom"}
		schemes := []string{"http", "https", "HTTP", "HTTPS", "Https"}
		hosts := []string{"gateway.example", "Gateway.Example", "127.0.0.1:8080", "[::1]:9000", "user:pass@gateway.example", "v1"}
		paths := []string{"", "/", "//", "/v1", "/v1/", "/api/v1", "/api/v1/", "/openai/v1", "/v1beta", "/v10",
			"/v1/v1", "/responses", "/responses/", "/v1/responses", "/v1/responses/", "/openai/deployments/demo",
			"/team", "/team/", "/v1/chat/completions", "/v1/chat/completions/", "/v1/messages", "/v1/messages/"}
		queries := []string{"", "?", "?api-version=2024-10-21", "?next=https://other.example/"}
		fragments := []string{"", "#top", "#a?b"}
		rapid.Check(t, func(rt *rapid.T) {
			protocol := rapid.SampledFrom(protocols).Draw(rt, "protocol")
			base := rapid.SampledFrom(schemes).Draw(rt, "scheme") + "://" +
				rapid.SampledFrom(hosts).Draw(rt, "host") +
				rapid.SampledFrom(paths).Draw(rt, "path") +
				rapid.SampledFrom(queries).Draw(rt, "query") +
				rapid.SampledFrom(fragments).Draw(rt, "fragment")
			got := CanonicalProtocolURL(base, protocol)
			if again := CanonicalProtocolURL(got, protocol); again != got {
				rt.Fatalf("not idempotent for %q: %q -> %q -> %q", protocol, base, got, again)
			}
		})
	})
}

// urlSuffixOf returns the query and fragment part of s, starting at the first '?' or '#'.
func urlSuffixOf(s string) string {
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		return s[i:]
	}
	return ""
}

func TestCanonicalProtocolURLRapidResponsesInvariants(t *testing.T) {
	schemes := []string{"http", "https", "HTTP", "HTTPS", "Https"}
	hosts := []string{"gateway.example", "Gateway.Example", "127.0.0.1:8080", "[::1]:9000", "user:pass@gateway.example", "v1"}
	paths := []string{"", "/", "//", "/v1", "/v1/", "/api/v1", "/api/v1/", "/openai/v1", "/v1beta", "/v10",
		"/v1/v1", "/responses", "/responses/", "/v1/responses", "/v1/responses/", "/openai/deployments/demo", "/team", "/team/"}
	queries := []string{"", "?", "?api-version=2024-10-21", "?next=https://other.example/"}
	fragments := []string{"", "#top", "#a?b"}
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		host := rapid.SampledFrom(hosts).Draw(rt, "host")
		path := rapid.SampledFrom(paths).Draw(rt, "path")
		query := rapid.SampledFrom(queries).Draw(rt, "query")
		fragment := rapid.SampledFrom(fragments).Draw(rt, "fragment")
		base := scheme + "://" + host + path + query + fragment
		got := CanonicalProtocolURL(base, "responses")
		if again := CanonicalProtocolURL(got, "responses"); again != got {
			rt.Fatalf("not idempotent: %q -> %q -> %q", base, got, again)
		}
		if !strings.HasPrefix(got, scheme+"://"+host) {
			rt.Fatalf("scheme, host or userinfo changed for %q: got %q", base, got)
		}
		if urlSuffixOf(got) != urlSuffixOf(base) {
			rt.Fatalf("query or fragment changed for %q: got %q", base, got)
		}
		if !strings.Contains(path, "/v1/v1") && strings.Contains(strings.TrimPrefix(got, scheme+"://"+host), "/v1/v1") {
			rt.Fatalf("doubled /v1 for %q: got %q", base, got)
		}
		if strings.Trim(path, "/") == "" {
			if before := got[:len(got)-len(urlSuffixOf(got))]; !strings.HasSuffix(before, "/v1") {
				rt.Fatalf("bare origin did not gain /v1: %q -> %q", base, got)
			}
		} else if strings.HasSuffix(path, "/") && strings.HasSuffix(got, "/") && urlSuffixOf(got) == "" {
			rt.Fatalf("trailing slash kept for %q: got %q", base, got)
		}
	})
}
