package compat

import (
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// rapidProse is owner-like text that cannot itself be an envelope header or tag
// (lowercase letters/digits/spaces only).
func rapidProse(rt *rapid.T, name string) string {
	return rapid.StringMatching(`[a-z0-9 .]{0,80}`).Draw(rt, name)
}

func rapidBlock(rt *rapid.T, name string) string {
	kind := rapid.SampledFrom([]string{
		"context", "quote", "forward", "attachments", "channel-meta", "workspace",
	}).Draw(rt, name+"-kind")
	body := rapid.StringMatching(`[a-z0-9 .<>/]{0,120}`).Draw(rt, name+"-body")
	attrs := `kind="` + kind + `"`
	if kind == "workspace" {
		attrs += ` machine="box" cwd="/work/` + rapidProse(rt, name+"-dir") + `"`
	}
	return `<persona-context ` + attrs + `>` + body + `</persona-context>`
}

func rapidLegacySuffix(rt *rapid.T) string {
	if rapid.Bool().Draw(rt, "legacy-unsupported") {
		frag := rapid.SampledFrom(legacyUnsupportedFragments).Draw(rt, "legacy-frag")
		return "（示例频道" + frag + "一段视频）"
	}
	heading := rapid.SampledFrom(legacyAttachmentHeadings).Draw(rt, "legacy-head")
	return heading + "\n/example-node/a.pdf"
}

func rapidA2AHeader(rt *rapid.T) string {
	state := rapid.SampledFrom([]string{
		"answer", "result", "completed", "input_required", "auth_required", "failed", "canceled",
		"submitted", "progress", "working",
	}).Draw(rt, "a2a-state")
	switch rapid.IntRange(0, 2).Draw(rt, "a2a-form") {
	case 0:
		return "A2A task-42 " + state
	case 1:
		return "A2A task task-42 " + state
	default:
		return "Persona A2A task task-42 from example-node is " + state + "."
	}
}

// The owner-preserving forwarder is idempotent for every generated envelope shape: a second
// cleaning must not change the marker or a retained workspace shell.
func TestRapidPreservingCleanerIsIdempotent(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var parts []string
		n := rapid.IntRange(0, 4).Draw(rt, "blocks")
		for i := 0; i < n; i++ {
			parts = append(parts, rapidBlock(rt, "block"+strconv.Itoa(i)))
		}
		switch rapid.IntRange(0, 3).Draw(rt, "suffix") {
		case 0:
			parts = append(parts, rapidLegacySuffix(rt))
		case 1:
			parts = append(parts, rapidA2AHeader(rt))
		case 2:
			parts = append(parts, `<persona-context kind="message-source">{"author":"user"}</persona-context>`)
		}
		parts = append(parts, rapidProse(rt, "owner"))
		raw := strings.Join(parts, "\n")

		once := StripSystemEnvelopePreservingOwner(raw)
		twice := StripSystemEnvelopePreservingOwner(once)
		if once != twice {
			rt.Fatalf("preserving cleaner not idempotent:\nraw=%q\nonce=%q\ntwice=%q", raw, once, twice)
		}
	})
}

// Without a protected author=user source block, the plain hub cleaner is idempotent: after the
// first pass removes blocks, legacy suffixes and A2A headers, a second pass sees ordinary text.
func TestRapidPlainCleanerIsIdempotentWithoutOwnerMarker(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var parts []string
		n := rapid.IntRange(0, 4).Draw(rt, "blocks")
		for i := 0; i < n; i++ {
			parts = append(parts, rapidBlock(rt, "block"+strconv.Itoa(i)))
		}
		switch rapid.IntRange(0, 2).Draw(rt, "suffix") {
		case 0:
			parts = append(parts, rapidLegacySuffix(rt))
		case 1:
			parts = append(parts, rapidA2AHeader(rt))
		}
		parts = append(parts, rapidProse(rt, "owner"))
		raw := strings.Join(parts, "\n")

		once := StripSystemEnvelope(raw)
		twice := StripSystemEnvelope(once)
		if once != twice {
			rt.Fatalf("plain cleaner not idempotent:\nraw=%q\nonce=%q\ntwice=%q", raw, once, twice)
		}
	})
}

// A leading author=user block protects the trailing owner text: the plain cleaner returns that
// body verbatim and the preserving variant keeps the marker plus body.
func TestRapidProtectedOwnerTextIsPreserved(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		body := strings.TrimSpace(rapidProse(rt, "body"))
		if body == "" {
			body = "owner question"
		}
		raw := `<persona-context kind="message-source" title="">{"author":"user"}</persona-context>` + "\n" + body

		if got := StripSystemEnvelope(raw); got != body {
			rt.Fatalf("plain cleaner = %q, want owner body %q", got, body)
		}
		kept := StripSystemEnvelopePreservingOwner(raw)
		if !strings.HasPrefix(kept, `<persona-context kind="message-source"`) || !strings.Contains(kept, body) {
			rt.Fatalf("preserving cleaner lost the marker or body: %q", kept)
		}
	})
}

// A delivered (non-user) source block is inter-agent content, never an owner query.
func TestRapidDeliveredSourceIsEmptied(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{"conversation", "supervision", "inbox"}).Draw(rt, "kind")
		raw := `<persona-context kind="message-source">{"kind":"` + kind + `"}</persona-context>` + "\n" +
			rapidProse(rt, "body")
		if got := StripSystemEnvelope(raw); got != "" {
			rt.Fatalf("delivered source cleaned to %q, want empty", got)
		}
		if got := StripSystemEnvelopePreservingOwner(raw); got != "" {
			rt.Fatalf("preserving cleaner kept delivered source: %q", got)
		}
	})
}

// Ordinary text without any envelope marker, header or suffix is returned unchanged (trimmed).
func TestRapidOrdinaryProseIsStable(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		text := rapidProse(rt, "text")
		got := StripSystemEnvelope(text)
		if got != strings.TrimSpace(text) {
			rt.Fatalf("ordinary prose changed: %q -> %q", text, got)
		}
		if got := StripSystemEnvelopePreservingOwner(text); got != strings.TrimSpace(text) {
			rt.Fatalf("preserving cleaner changed ordinary prose: %q -> %q", text, got)
		}
	})
}

// A workspace mention survives forwarding only as a closed attribute shell, never with its body.
func TestRapidWorkspaceShellBoundary(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cwd := "/work/" + rapidProse(rt, "cwd")
		body := rapid.StringMatching(`[a-z0-9 .]{0,80}`).Draw(rt, "workspace-body")
		question := rapidProse(rt, "question") + " alpha-gateway"
		raw := `<persona-context kind="workspace" title="Project" machine="box" cwd="` + cwd + `">` + body + `</persona-context>` +
			"\n" + question

		kept := StripSystemEnvelopePreservingOwner(raw)
		if !strings.Contains(kept, `kind="workspace"`) || !strings.Contains(kept, `machine="box"`) ||
			!strings.Contains(kept, `cwd="`+cwd+`"`) {
			rt.Fatalf("workspace shell attributes wrong: %q", kept)
		}
		var shellBody string
		for _, blk := range FindContextBlocks(kept) {
			if contextKindIs(blk.Attrs(), "workspace") {
				shellBody = strings.TrimSpace(kept[blk.OpenEnd():blk.CloseAt()])
			}
		}
		if shellBody != "" {
			rt.Fatalf("workspace shell must have an empty body, got %q", shellBody)
		}
		if !strings.Contains(StripSystemEnvelope(raw), "alpha-gateway") {
			rt.Fatalf("hub cleaner must still return the owner question: %q", StripSystemEnvelope(raw))
		}
	})
}

// Deterministic boundary seeds for malformed and degenerate input (the rapid generators cover
// the space between them).
func TestEnvelopeParserBoundarySeeds(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"whitespace", "   \n\t"},
		{"unclosed context", `<persona-context kind="context">` + strings.Repeat("x", 2000) + "\nowner"},
		{"nested close tag", "a</persona-</persona-context>context>b"},
		{"single quoted kind", `<persona-context kind='message-source'>{"author":"user"}</persona-context>owner`},
		{"workspace missing cwd", `<persona-context kind="workspace" machine="box">body</persona-context>owner`},
		{"only closing tag", `</persona-context>owner`},
		{"unknown kind", `<persona-context kind="other">data</persona-context>owner`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, fn := range []func(string) string{StripSystemEnvelope, StripSystemEnvelopePreservingOwner} {
				once := fn(tc.in)
				if twice := fn(once); once != twice {
					t.Fatalf("not idempotent for %q:\nonce=%q\ntwice=%q", tc.name, once, twice)
				}
			}
		})
	}
}
