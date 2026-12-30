package syncread

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

func TestBindingSitesFailClosed(t *testing.T) {
	b := Binding{Key: "primary", AccountID: "owner"}
	const personal = "https://personal.example.test/docx/abcdefghijklmnopqrstuvwxyz1"
	for _, raw := range []string{"", "{", "{}", `{"other":["personal.example.test"]}`, `{"primary":["*.example.test"]}`} {
		t.Setenv("PERSONA_LARKSYNC_SITES", raw)
		if BindingSites(b).Allows(personal) {
			t.Fatal("unbound site allowed")
		}
	}
	t.Setenv("PERSONA_LARKSYNC_SITES", `{"primary":["personal.example.test"]}`)
	t.Setenv("PERSONA_LARKSYNC_DENY_HOSTS", "sonal.example.test")
	if !BindingSites(b).Allows(personal) {
		t.Fatal("suffix match crossed a label boundary")
	}
	for _, authority := range []string{"personal.example.test.attacker.test", "personal.example.test@other.test", "user@personal.example.test", "personal.example.test:80", "child.personal.example.test"} {
		if BindingSites(b).Allows("https://" + authority + "/docx/abcdefghijklmnopqrstuvwxyz1") {
			t.Fatalf("allowed %q", authority)
		}
	}
	for _, suffix := range []string{"PERSONAL.EXAMPLE.TEST.", ".example.test", "invalid/path"} {
		t.Setenv("PERSONA_LARKSYNC_DENY_HOSTS", suffix)
		if BindingSites(b).Allows(personal) {
			t.Fatalf("failed to close for %q", suffix)
		}
	}
}

func TestRejectedLinksNeverReachTransportOrIndex(t *testing.T) {
	t.Setenv("PERSONA_LARKSYNC_SITES", `{"primary":["personal.example.test","corp.example.test","sub.corp.example.test","deep.sub.corp.example.test"]}`)
	t.Setenv("PERSONA_LARKSYNC_DENY_HOSTS", "corp.example.test")
	b := Binding{Key: "primary", AccountID: "owner"}
	ctx := t.Context()
	var calls atomic.Int32
	s := NewSyncer(&http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, fmt.Errorf("unexpected request to %s", req.URL.Path)
	})}, nil)
	idx := newMemIndex()
	var links []pendingLink
	for _, host := range []string{"corp.example.test", "sub.corp.example.test", "deep.sub.corp.example.test", "other.example.test"} {
		for _, path := range []string{"wiki", "docx", "base", "sheets", "minutes"} {
			for range 10 {
				tok := fmt.Sprintf("token%022d", len(links))
				u := "https://" + host + "/" + path + "/" + tok
				kind, parsed, ok := syncalgo.SiteLink(u)
				if !ok || parsed != tok {
					t.Fatal("invalid replay fixture")
				}
				links = append(links, pendingLink{Token: tok, ObjType: kind, URL: u, Binding: b.Key})
			}
		}
	}
	for _, binding := range []string{"", "other"} {
		tok := fmt.Sprintf("token%022d", len(links))
		links = append(links, pendingLink{Token: tok, ObjType: "docx", URL: "https://personal.example.test/docx/" + tok, Binding: binding})
	}
	raw, err := marshalPendingLinksState("", links)
	if err != nil {
		t.Fatal(err)
	}
	r := newRun(s, b, staticToken("test"), map[string]string{PendingLinksCursor: raw}, idx, s.now().Add(time.Minute))
	r.loadPendingLinks()
	if len(r.pendingLinks) != 0 {
		t.Fatal("recovered blocked links")
	}
	for _, it := range links[:200] {
		r.findMessageLeads(ResIM, wire.EntryChat, it.URL, s.now(), false)
		r.findMinuteLeads(ResDocSearch, wire.EntryDocSearch, it.URL)
		c := docCandidate{objType: string(it.ObjType), objToken: it.Token, url: it.URL}
		if err := r.considerDoc(ctx, ResDocSearch, wire.EntryDocSearch, c); err != nil {
			t.Fatal(err)
		}
		if err := r.driveFile(ctx, &driveWalk{}, apiFile{Token: it.Token, Type: c.objType, URL: it.URL}, 1); err != nil {
			t.Fatal(err)
		}
		meta, err := json.Marshal(searchMeta{URL: it.URL, ObjToken: it.Token, DocTypes: c.objType})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.searchHits(ctx, 0, []searchUnit{{Meta: meta}}); err != nil {
			t.Fatal(err)
		}
		if err := r.searchWikiHit(ctx, it.Token, it.URL, "", nil); err != nil {
			t.Fatal(err)
		}
		if err := r.readMinute(ctx, wire.ResMinutes, KeyMinute+it.Token, minuteLead{token: it.Token, url: it.URL}); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.docLeads)+len(r.leads) != 0 || r.webHost != "" {
		t.Fatal("blocked site supplied a lead or changed the wiki site")
	}
	// Bypass discovery and loading to exercise the last check before wiki resolution and batch metadata.
	for _, it := range links {
		r.pendingLinks[it.Token] = &it
	}
	if err := r.readLinkedDocs(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := r.finish(ctx)
	if err != nil || calls.Load() != 0 || len(res.Docs)+len(res.Messages)+len(res.Errors)+len(idx.recs)+len(r.pendingLinks) != 0 || res.Cursors[PendingLinksCursor] != "{}" {
		t.Fatalf("requests=%d docs=%d index=%d pending=%d errors=%v err=%v", calls.Load(), len(res.Docs), len(idx.recs), len(r.pendingLinks), res.Errors, err)
	}
	t.Logf("blocked %d foreign links and %d untrusted queue entries, requests=0 documents=0 index=0", 200, len(links)-200)
}

func TestDisabledTransfersDoNotRetry(t *testing.T) {
	t.Setenv("PERSONA_LARKSYNC_SITES", `{"primary":["personal.example.test"]}`)
	b := Binding{Key: "primary", AccountID: "owner"}
	var transfers, metadata atomic.Int32
	s := NewSyncer(&http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/open-apis/minutes/v1/minutes/meeting000000001" {
			transfers.Add(1)
			return nil, fmt.Errorf("unexpected transfer %s", req.URL.Path)
		}
		metadata.Add(1)
		body := `{"code":0,"data":{"minute":{"title":"Meeting","create_time":"1700000000000"}}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}, nil)
	idx := newMemIndex()
	raw, err := queueForBinding(b, "", []pendingLink{
		{Token: "meeting000000001", ObjType: "minutes", URL: "https://personal.example.test/minutes/meeting000000001"},
		{Token: "file000000000001", ObjType: "file", URL: "https://personal.example.test/file/file000000000001", Title: "notes.txt", Edited: 1700000000},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		r := newRun(s, b, staticToken("test"), map[string]string{PendingLinksCursor: raw}, idx, s.now().Add(time.Minute))
		if err := r.readLinkedDocs(t.Context()); err != nil {
			t.Fatal(err)
		}
		res, err := r.finish(t.Context())
		if err != nil || len(res.Errors) != 0 || len(r.pendingLinks) != 0 || res.Cursors[PendingLinksCursor] != "{}" || len(res.Docs) != 2*(1-i) {
			t.Fatalf("run %d: %+v %v", i, res, err)
		}
		for _, d := range res.Docs {
			if d.Body != "" || d.Note != fileDisabled && d.Note != transcriptDisabled {
				t.Fatalf("unexpected transfer result %+v", d)
			}
		}
	}
	t.Logf("export and download requests=%d, minute metadata requests=%d over two runs", transfers.Load(), metadata.Load())
	if transfers.Load() != 0 || metadata.Load() != 1 {
		t.Fatalf("transfers=%d minute metadata=%d", transfers.Load(), metadata.Load())
	}
}

func TestPersonalIMAndOnlineDocument(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	b.Mode = wire.ModeIM
	const tok = "abcdefghijklmnopqrstuvwxyz1"
	f.Data(chatsPath, map[string]any{"items": []any{map[string]any{"chat_id": "oc_one"}}})
	f.Data(listPath, map[string]any{"items": []any{
		textMsg("om_one", "oc_one", testOwner, "https://personal.example.test/docx/"+tok+" https://other.example.test/wiki/"+tok, clk.Now().Add(-time.Minute)),
	}})
	emptySearch(f)
	f.Data("/open-apis/drive/v1/metas/batch_query", map[string]any{"metas": []any{}})
	syncreadtest.DocxDoc(f, tok, 7, "personal notes")
	res, err := s.Run(t.Context(), b, staticToken("test"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 || len(res.Messages) != 1 || res.Cursors["im:oc_one"] == "" || len(res.Docs) != 1 || res.Docs[0].Body != "personal notes" {
		t.Fatalf("personal sync: %+v %v", res, err)
	}
	if f.Count("/open-apis/wiki/v2/spaces/get_node") != 0 || f.Count("/open-apis/docx/v1/documents/"+tok+"/blocks") != 1 {
		t.Fatal("unexpected document requests")
	}

	t.Setenv("PERSONA_LARKSYNC_SITES", "")
	b.Mode = wire.ModeFull
	res, err = s.Run(t.Context(), b, staticToken("test"), nil, newMemIndex())
	if err != nil || len(res.Errors) != 0 || len(res.Messages) != 1 || res.Cursors["im:oc_one"] == "" || len(res.Docs) != 0 || res.Cursors[wire.ResDrive] != "" {
		t.Fatalf("chat polling without a configured site: %+v %v", res, err)
	}
}
