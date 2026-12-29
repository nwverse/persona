package outboundcomposeadapt

// Deterministic regression coverage for the canonical "url:" document key and
// generic non-Feishu DocWriteLedger lookup repair (Refs #40625).

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestDocWriteLedgerGenericURLLookupAndCanonicalParity(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ledger := NewDocWriteLedger(t.TempDir(), func() time.Time { return now })
	cases := []struct {
		raw  string
		norm string
	}{
		{
			raw:  "https://docs.example.org/proposals/design-spec?token=secret#frag",
			norm: "url:docs.example.org/proposals/design-spec",
		},
		{
			raw:  "https://docs.google.com/document/d/abc123/edit?usp=sharing",
			norm: "url:docs.google.com/document/d/abc123/edit",
		},
		{
			raw:  "https://docs.example.org/specs/design/?q=1#top",
			norm: "url:docs.example.org/specs/design",
		},
		{
			raw:  "https://team.feishu.cn/docx/doxcnABC123?from=copylink#section",
			norm: "feishu:docx/doxcnABC123",
		},
	}
	for i, tc := range cases {
		if got := NormalizeDocKey(tc.raw); got != tc.norm {
			t.Fatalf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.norm)
		}
		if again := NormalizeDocKey(tc.norm); again != tc.norm {
			t.Fatalf("NormalizeDocKey not idempotent: %q -> %q", tc.norm, again)
		}
		writtenAt := now.Add(time.Duration(i+1) * time.Minute)
		rev := "rev-" + string(rune('a'+i))
		if !ledger.Record(tc.raw, writtenAt, rev, visiblewrite.ProvenanceAgent, "doc_brief", "acct-work", visiblewrite.PrivacyExternalShared) {
			t.Fatalf("Record(%q) rejected", tc.raw)
		}
		rawRec, okRaw := ledger.Lookup(tc.raw, "acct-work", visiblewrite.PrivacyExternalShared)
		canonRec, okCanon := ledger.Lookup(tc.norm, "acct-work", visiblewrite.PrivacyExternalShared)
		if !okRaw || !okCanon {
			t.Fatalf("Lookup parity failed for %q: raw=%v canonical=%v", tc.raw, okRaw, okCanon)
		}
		if rawRec.DocKey() != tc.norm || canonRec.DocKey() != tc.norm {
			t.Fatalf("Lookup doc keys = (%q,%q), want %q", rawRec.DocKey(), canonRec.DocKey(), tc.norm)
		}
		if rawRec.Revision() != rev || canonRec.Revision() != rev ||
			rawRec.Origin() != visiblewrite.ProvenanceAgent || canonRec.Origin() != visiblewrite.ProvenanceAgent ||
			rawRec.Tool() != "doc_brief" || canonRec.Tool() != "doc_brief" ||
			!rawRec.LastWrittenAt().Equal(writtenAt.UTC()) || !canonRec.LastWrittenAt().Equal(writtenAt.UTC()) {
			t.Fatalf("Lookup records differ: raw=%+v canonical=%+v", rawRec, canonRec)
		}
		if _, wrongAccount := ledger.Lookup(tc.raw, "acct-other", visiblewrite.PrivacyExternalShared); wrongAccount {
			t.Fatalf("Lookup(%q) crossed account scopes", tc.raw)
		}
	}
}

func TestNormalizeDocKeyIdempotenceAndLarkCanonicalURL(t *testing.T) {
	stable := []struct {
		raw  string
		norm string
	}{
		{"https://docs.example.org/doc%20", "url:docs.example.org/doc"},
		{"https://docs.example.org/doc%20/", "url:docs.example.org/doc"},
		{"url:docs.example.org/doc/", "url:docs.example.org/doc"},
		{"url:docs.example.org/doc%20", "url:docs.example.org/doc%20"},
		{"url:team.feishu.cn/docx/doxcnABC123", "feishu:docx/doxcnABC123"},
		{"url:team.feishu.cn/wiki/settings", "url:team.feishu.cn/wiki/settings"},
		{"url:::1/doc", "url:::1/doc"},
	}
	for _, tc := range stable {
		got := NormalizeDocKey(tc.raw)
		if got != tc.norm {
			t.Fatalf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.norm)
		}
		if again := NormalizeDocKey(got); again != got {
			t.Fatalf("NormalizeDocKey not idempotent: %q -> %q", tc.raw, again)
		}
	}
}

func TestNormalizeDocKeyMalformedCanonicalURLFailsHard(t *testing.T) {
	malformed := []string{
		"url:",
		"url:no-slash",
		"url:/onlypath",
		"url:host:8443/doc",
		"url:user@host/doc",
		"url:host?q=1",
		"url:host/bad\npath",
		"url:host/doc?q=1",
		"url:host/doc#frag",
		"url:host\\bad/doc",
		"url:[::1]/doc",
	}
	for _, raw := range malformed {
		if got := NormalizeDocKey(raw); got != "" {
			t.Fatalf("NormalizeDocKey(%q) = %q, want empty", raw, got)
		}
		if got := HashDocKey32(raw); got != "" {
			t.Fatalf("HashDocKey32(%q) = %q, want empty", raw, got)
		}
	}
}

func TestCheckLocalDocLinksStaleGenericNonFeishuURL(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	comp := New(newStubHost(t), WithClock(func() time.Time { return now }))
	urls := []string{
		"https://docs.google.com/document/d/abc123/edit",
		"https://docs.example.org/proposals/design-spec",
	}
	for _, docURL := range urls {
		norm := NormalizeDocKey(docURL)
		if norm == "" || NormalizeDocKey(norm) != norm {
			t.Fatalf("NormalizeDocKey(%q) not canonical: %q", docURL, norm)
		}
		if !comp.DocWriteLedger().Record(docURL, now.Add(-8*24*time.Hour), "rev-1", visiblewrite.ProvenanceAgent, "doc_brief", "acct-work", visiblewrite.PrivacyExternalShared) {
			t.Fatalf("Record(%q) rejected", docURL)
		}
		if _, ok := comp.DocWriteLedger().Lookup(norm, "acct-work", visiblewrite.PrivacyExternalShared); !ok {
			t.Fatalf("canonical Lookup(%q) missed", norm)
		}
		text := "Please review " + docURL + " before the meeting."
		cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, text, "acct-work", visiblewrite.PrivacyExternalShared, i18n.En, false)
		if cnt != 1 || hint == "" {
			t.Fatalf("CheckLocalDocLinks(%q) = (%d, %q), want (1, non-empty hint)", docURL, cnt, hint)
		}
		cntWrong, hintWrong := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, text, "acct-other", visiblewrite.PrivacyExternalShared, i18n.En, false)
		if cntWrong != 0 || hintWrong != "" {
			t.Fatalf("CheckLocalDocLinks(%q) crossed account scope: (%d, %q)", docURL, cntWrong, hintWrong)
		}
		if !comp.DocWriteLedger().Record(docURL, now.Add(-time.Hour), "rev-2", visiblewrite.ProvenanceAgent, "doc_brief", "acct-work", visiblewrite.PrivacyExternalShared) {
			t.Fatalf("fresh Record(%q) rejected", docURL)
		}
		cntFresh, hintFresh := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, text, "acct-work", visiblewrite.PrivacyExternalShared, i18n.En, false)
		if cntFresh != 0 || hintFresh != "" {
			t.Fatalf("fresh CheckLocalDocLinks(%q) = (%d, %q), want (0, empty)", docURL, cntFresh, hintFresh)
		}
	}
}

func TestNormalizeDocKeyPercentEncodedPathDelimiterRoundTrip(t *testing.T) {
	cases := []struct {
		raw  string
		norm string
	}{
		{
			raw:  "https://docs.example.org/proposals/spec%3Fdraft",
			norm: "url:docs.example.org/proposals/spec%3Fdraft",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%23v2",
			norm: "url:docs.example.org/proposals/spec%23v2",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%0Adraft",
			norm: "url:docs.example.org/proposals/spec%0Adraft",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%253Fdraft",
			norm: "url:docs.example.org/proposals/spec%253Fdraft",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%3Fdraft%20/",
			norm: "url:docs.example.org/proposals/spec%3Fdraft",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%3Fdraft/",
			norm: "url:docs.example.org/proposals/spec%3Fdraft",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%20",
			norm: "url:docs.example.org/proposals/spec",
		},
	}
	for _, tc := range cases {
		got := NormalizeDocKey(tc.raw)
		if got != tc.norm {
			t.Fatalf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.norm)
		}
		if again := NormalizeDocKey(got); again != got {
			t.Fatalf("NormalizeDocKey not idempotent: %q -> %q", got, again)
		}
	}

	escaped := NormalizeDocKey("https://docs.example.org/proposals/spec%3Fdraft")
	literalPercent := NormalizeDocKey("https://docs.example.org/proposals/spec%253Fdraft")
	if escaped == literalPercent {
		t.Fatalf("percent-encoded delimiter collided with literal percent escape: %q", escaped)
	}
	if escaped != "url:docs.example.org/proposals/spec%3Fdraft" || literalPercent != "url:docs.example.org/proposals/spec%253Fdraft" {
		t.Fatalf("unexpected canonical keys: %q vs %q", escaped, literalPercent)
	}

	malformed := []string{
		"url:docs.example.org/proposals/spec?draft",
		"url:docs.example.org/proposals/spec#frag",
		"url:docs.example.org/bad\npath",
	}
	for _, raw := range malformed {
		if got := NormalizeDocKey(raw); got != "" {
			t.Fatalf("NormalizeDocKey(%q) = %q, want empty", raw, got)
		}
	}
}

func TestDocWriteLedgerPercentEncodedPathDelimiterLookupParity(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ledger := NewDocWriteLedger(t.TempDir(), func() time.Time { return now })
	cases := []struct {
		raw  string
		norm string
		rev  string
	}{
		{
			raw:  "https://docs.example.org/proposals/spec%3Fdraft",
			norm: "url:docs.example.org/proposals/spec%3Fdraft",
			rev:  "rev-q",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%23v2",
			norm: "url:docs.example.org/proposals/spec%23v2",
			rev:  "rev-hash",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%0Adraft",
			norm: "url:docs.example.org/proposals/spec%0Adraft",
			rev:  "rev-newline",
		},
		{
			raw:  "https://docs.example.org/proposals/spec%253Fdraft",
			norm: "url:docs.example.org/proposals/spec%253Fdraft",
			rev:  "rev-literal-percent",
		},
	}
	for i, tc := range cases {
		writtenAt := now.Add(time.Duration(i+1) * time.Minute)
		if !ledger.Record(tc.raw, writtenAt, tc.rev, visiblewrite.ProvenanceAgent, "doc_brief", "acct-work", visiblewrite.PrivacyExternalShared) {
			t.Fatalf("Record(%q) rejected", tc.raw)
		}
		if got := NormalizeDocKey(tc.raw); got != tc.norm {
			t.Fatalf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.norm)
		}
		rawRec, okRaw := ledger.Lookup(tc.raw, "acct-work", visiblewrite.PrivacyExternalShared)
		canonRec, okCanon := ledger.Lookup(tc.norm, "acct-work", visiblewrite.PrivacyExternalShared)
		if !okRaw || !okCanon {
			t.Fatalf("Lookup parity failed for %q: raw=%v canonical=%v", tc.raw, okRaw, okCanon)
		}
		if rawRec.DocKey() != tc.norm || canonRec.DocKey() != tc.norm {
			t.Fatalf("Lookup doc keys = (%q,%q), want %q", rawRec.DocKey(), canonRec.DocKey(), tc.norm)
		}
		if rawRec.Revision() != tc.rev || canonRec.Revision() != tc.rev ||
			rawRec.Origin() != visiblewrite.ProvenanceAgent || canonRec.Origin() != visiblewrite.ProvenanceAgent ||
			rawRec.Tool() != "doc_brief" || canonRec.Tool() != "doc_brief" ||
			!rawRec.LastWrittenAt().Equal(writtenAt.UTC()) || !canonRec.LastWrittenAt().Equal(writtenAt.UTC()) {
			t.Fatalf("Lookup records differ: raw=%+v canonical=%+v", rawRec, canonRec)
		}
	}
	if ledger.Len() != len(cases) {
		t.Fatalf("ledger Len = %d, want %d distinct canonical keys", ledger.Len(), len(cases))
	}
}

func TestCheckLocalDocLinksStalePercentEncodedPathDelimiter(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	comp := New(newStubHost(t), WithClock(func() time.Time { return now }))
	urls := []string{
		"https://docs.example.org/proposals/spec%3Fdraft",
		"https://docs.example.org/proposals/spec%23v2",
	}
	combined := "See " + urls[0] + " and " + urls[1] + " for context."
	keys := ExtractDocRefKeys(combined)
	wantKeys := []string{
		"url:docs.example.org/proposals/spec%3Fdraft",
		"url:docs.example.org/proposals/spec%23v2",
	}
	if len(keys) != len(wantKeys) {
		t.Fatalf("ExtractDocRefKeys(%q) = %v, want %v", combined, keys, wantKeys)
	}
	for i, want := range wantKeys {
		if keys[i] != want {
			t.Fatalf("ExtractDocRefKeys(%q)[%d] = %q, want %q", combined, i, keys[i], want)
		}
	}
	for _, docURL := range urls {
		norm := NormalizeDocKey(docURL)
		if norm == "" || NormalizeDocKey(norm) != norm {
			t.Fatalf("NormalizeDocKey(%q) not canonical: %q", docURL, norm)
		}
		if !comp.DocWriteLedger().Record(docURL, now.Add(-8*24*time.Hour), "rev-1", visiblewrite.ProvenanceAgent, "doc_brief", "acct-work", visiblewrite.PrivacyExternalShared) {
			t.Fatalf("Record(%q) rejected", docURL)
		}
		if _, ok := comp.DocWriteLedger().Lookup(norm, "acct-work", visiblewrite.PrivacyExternalShared); !ok {
			t.Fatalf("canonical Lookup(%q) missed", norm)
		}
		text := "Please review " + docURL + " before the meeting."
		cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, text, "acct-work", visiblewrite.PrivacyExternalShared, i18n.En, false)
		if cnt != 1 || hint == "" {
			t.Fatalf("CheckLocalDocLinks(%q) = (%d, %q), want (1, non-empty hint)", docURL, cnt, hint)
		}
		cntWrong, hintWrong := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, text, "acct-other", visiblewrite.PrivacyExternalShared, i18n.En, false)
		if cntWrong != 0 || hintWrong != "" {
			t.Fatalf("CheckLocalDocLinks(%q) crossed account scope: (%d, %q)", docURL, cntWrong, hintWrong)
		}
	}
	cntBoth, hintBoth := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, combined, "acct-work", visiblewrite.PrivacyExternalShared, i18n.En, false)
	if cntBoth != 2 || hintBoth == "" {
		t.Fatalf("CheckLocalDocLinks(combined) = (%d, %q), want (2, non-empty hint)", cntBoth, hintBoth)
	}
}
