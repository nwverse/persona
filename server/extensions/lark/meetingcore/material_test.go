package meetingcore

import (
	"context"
	"strings"
	"testing"
)

func TestParseFeishuDocURLAndReadSharedDoc(t *testing.T) {
	for _, tc := range []struct {
		raw, extra, wantType, wantTok string
		wantOK                        bool
	}{
		{"https://tenant.feishu.cn/docx/doxcn123", "", "docx", "doxcn123", true},
		{"https://tenant.larksuite.com/sheets/shtcn1", "", "sheet", "shtcn1", true},
		{"https://tenant.larkoffice.com/base/bas1", "", "bitable", "bas1", true},
		{"https://tenant.feishu.cn/wiki/space/abc", "", "", "", false},
		{"https://docs.internal/docx/d1", "docs.internal", "docx", "d1", true},
		{"https://example.com/docx/d1", "", "", "", false},
	} {
		typ, tok, ok := ParseFeishuDocURL(tc.raw, tc.extra)
		if ok != tc.wantOK || typ != tc.wantType || tok != tc.wantTok {
			t.Errorf("ParseFeishuDocURL(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.raw, typ, tok, ok, tc.wantType, tc.wantTok, tc.wantOK)
		}
	}

	calls := 0
	handler := func(path string, out any) error {
		calls++
		switch path {
		case "/open-apis/wiki/v2/spaces/get_node?token=wik1":
			return writeOut(map[string]any{"node": map[string]any{"title": "Wiki", "obj_type": "docx", "obj_token": "dox1"}}, out)
		case "/open-apis/docx/v1/documents/dox1":
			return writeOut(map[string]any{"document": map[string]any{"title": "Doc Title"}}, out)
		case "/open-apis/docx/v1/documents/dox1/raw_content":
			return writeOut(map[string]any{"content": "Latency dropped."}, out)
		case "/open-apis/sheets/v3/spreadsheets/sht1":
			return writeOut(map[string]any{"spreadsheet": map[string]any{"title": "KPI"}}, out)
		case "/open-apis/sheets/v3/spreadsheets/sht1/sheets/query":
			return writeOut(map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "Summary", "resource_type": "sheet"}}}, out)
		case "/open-apis/sheets/v2/spreadsheets/sht1/values/s1!A1:T100?valueRenderOption=ToString":
			return writeOut(map[string]any{"valueRange": map[string]any{"values": [][]any{{"A", "B"}, {"1", "2"}}}}, out)
		case "/open-apis/docx/v1/documents/doxDenied", "/open-apis/docx/v1/documents/doxDenied/raw_content":
			return &stubAPIErr{code: CodeAppScopeMissing, msg: "required: [docx:document:readonly]"}
		default:
			return &stubAPIErr{code: 1770032, msg: "forbidden"}
		}
	}
	c := NewClient(
		func(_ context.Context, _, _, path string, _, out any) error { return handler(path, out) },
		func(_ context.Context, tok, _, _, path string, _, out any) error {
			if tok != "u-ok" {
				return &stubAPIErr{code: 99991663, msg: "invalid"}
			}
			return handler(path, out)
		},
		stubErrInfo,
	)

	doc, err := c.ReadSharedDoc(t.Context(), "https://t.feishu.cn/wiki/wik1", "", "")
	if err != nil || doc.ObjType() != "docx" || doc.Title() != "Doc Title" || !strings.Contains(doc.Content(), "Latency") {
		t.Fatalf("wiki->docx = %+v, %v", doc, err)
	}
	sh, err := c.ReadSharedDoc(t.Context(), "https://t.feishu.cn/sheets/sht1", "", "")
	if err != nil || sh.Title() != "KPI" || !strings.Contains(sh.Content(), "1 | 2") {
		t.Fatalf("sheet = %+v, %v", sh, err)
	}
	denied, err := c.ReadSharedDoc(t.Context(), "https://t.feishu.cn/docx/doxDenied", "", "")
	if err != nil || !strings.Contains(denied.UnreadableReason(), "docx:document:readonly") {
		t.Fatalf("denied = %+v, %v", denied, err)
	}
	before := calls
	if slides, err := c.ReadSharedDoc(t.Context(), "https://t.feishu.cn/slides/sl1", "", ""); err != nil || !strings.Contains(slides.UnreadableReason(), "slides") {
		t.Fatalf("slides = %+v, %v", slides, err)
	}
	if ext, err := c.ReadSharedDoc(t.Context(), "https://example.com/notes", "", ""); err != nil || ext.ObjType() != "" || calls != before {
		t.Fatalf("external = %+v, %v (calls %d -> %d)", ext, err, before, calls)
	}
	udoc, err := c.ReadSharedDocAsUser(t.Context(), "u-ok", "https://t.feishu.cn/docx/dox1", "", "")
	if err != nil || !strings.Contains(udoc.Content(), "Latency") {
		t.Fatalf("ReadSharedDocAsUser = %+v, %v", udoc, err)
	}
	if _, err := c.ReadSharedDocAsUser(t.Context(), " ", "https://t.feishu.cn/docx/dox1", "", ""); err == nil {
		t.Fatal("empty user token should fail")
	}
}
