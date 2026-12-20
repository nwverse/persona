package syncalgo

import (
	"regexp"
	"testing"
)

const (
	validDocxToken   = "abcdefghijklmnopqrstuvwxyz1"
	validWikiToken   = "bcdefghijklmnopqrstuvwxyz12"
	validBaseToken   = "cdefghijklmnopqrstuvwxyz123"
	legacySheetToken = "abcdefghijklmnopqrstuv"
)

func TestDocumentTokenValidation(t *testing.T) {
	if len(validDocxToken) != 27 || len(validWikiToken) != 27 || len(validBaseToken) != 27 || len(legacySheetToken) != 22 {
		t.Fatal("test token constants must match the documented lengths")
	}
	cases := []struct {
		name    string
		url     string
		kind    string
		objType ObjectType
		token   string
		ok      bool
	}{
		{"docx", "https://tenant.feishu.cn/docx/" + validDocxToken, "doc", ObjDocx, validDocxToken, true},
		{"wiki", "https://tenant.feishu.cn/wiki/" + validWikiToken, "wiki", ObjWiki, validWikiToken, true},
		{"base", "https://tenant.larksuite.com/base/" + validBaseToken, "doc", ObjBitable, validBaseToken, true},
		{"bitable alias", "https://tenant.larkoffice.com/bitable/" + validBaseToken, "doc", ObjBitable, validBaseToken, true},
		{"current sheets", "https://tenant.feishu.cn/sheets/" + validDocxToken, "doc", ObjSheet, validDocxToken, true},
		{"legacy sheets", "https://tenant.feishu.cn/sheets/" + legacySheetToken, "doc", ObjSheet, legacySheetToken, true},
		{"short docx", "https://tenant.feishu.cn/docx/a1b2c3", "", "", "", false},
		{"short wiki", "https://tenant.feishu.cn/wiki/wikcnShort", "", "", "", false},
		{"short base", "https://tenant.feishu.cn/base/bascnShort", "", "", "", false},
		{"truncated docx length", "https://tenant.feishu.cn/docx/" + validDocxToken[:26], "", "", "", false},
		{"unicode ellipsis", "https://tenant.feishu.cn/docx/" + validDocxToken + "…", "", "", "", false},
		{"ascii ellipsis", "https://tenant.feishu.cn/wiki/" + validWikiToken + "...", "", "", "", false},
		{"ellipsis before more text", "https://tenant.feishu.cn/base/" + validBaseToken + "… quoted preview", "", "", "", false},
		{"encoded unicode ellipsis", "https://tenant.feishu.cn/docx/" + validDocxToken + "%E2%80%A6", "", "", "", false},
		{"encoded ascii ellipsis", "https://tenant.feishu.cn/docx/" + validDocxToken + "%2E%2E%2E", "", "", "", false},
		{"non-ASCII adjacent text", "https://tenant.feishu.cn/docx/" + validDocxToken + "é", "doc", ObjDocx, validDocxToken, true},
		{"sentence punctuation", "https://tenant.feishu.cn/docx/" + validDocxToken + ").", "doc", ObjDocx, validDocxToken, true},
		{"query and anchor", "https://tenant.feishu.cn/wiki/" + validWikiToken + "?from=message#heading", "wiki", ObjWiki, validWikiToken, true},
		{"trailing slash and newline", "https://tenant.feishu.cn/base/" + validBaseToken + "/\n", "doc", ObjBitable, validBaseToken, true},
		{"foreign host", "https://example.com/docx/" + validDocxToken, "", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kind, token := TokenFromURL(c.url)
			if kind != c.kind || token != c.token {
				t.Errorf("TokenFromURL() = %q, %q; want %q, %q", kind, token, c.kind, c.token)
			}
			objType, token, ok := DocLinkFromURL(c.url)
			if ok != c.ok || objType != c.objType || token != c.token {
				t.Errorf("DocLinkFromURL() = %q, %q, %v; want %q, %q, %v", objType, token, ok, c.objType, c.token, c.ok)
			}
		})
	}
}

func TestTrimLinkURLKeepsTruncationEvidence(t *testing.T) {
	link := "https://tenant.feishu.cn/docx/" + validDocxToken
	for _, suffix := range []string{"...", "…", "...).", "…!"} {
		raw := link + suffix
		if got := TrimLinkURL(raw); got != raw {
			t.Errorf("TrimLinkURL(%q) = %q, want the truncation suffix preserved", raw, got)
		}
		if _, _, ok := DocLinkFromURL(TrimLinkURL(raw)); ok {
			t.Errorf("truncated link %q was accepted", raw)
		}
	}
	if got := TrimLinkURL(link + ")."); got != link {
		t.Errorf("ordinary sentence punctuation was not trimmed: %q", got)
	}
}

func TestMessageLinkPatternIncludesUnicodeEllipsis(t *testing.T) {
	link := "https://tenant.feishu.cn/docx/" + validDocxToken
	pattern := regexp.MustCompile(LinkPattern)
	for _, text := range []string{link + "…", link + "...", link + "… more"} {
		raw := pattern.FindString(text)
		if _, _, ok := DocLinkFromURL(TrimLinkURL(raw)); ok {
			t.Fatalf("truncated link from %q was accepted (raw %q)", text, raw)
		}
	}
}
