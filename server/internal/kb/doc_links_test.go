package kb

import (
	"context"
	"strings"
	"testing"
	"time"
)

const (
	kbDocxToken    = "abcdefghijklmnopqrstuvwxyz1"
	kbWikiToken    = "bcdefghijklmnopqrstuvwxyz12"
	kbBaseToken    = "cdefghijklmnopqrstuvwxyz123"
	kbSheetToken   = "abcdefghijklmnopqrstuv"
	kbSheet27Token = "abcdefghijklmnopqrstuvwxyz1"
)

func TestIngestDocumentLinkGuards(t *testing.T) {
	if len(kbDocxToken) != 27 || len(kbWikiToken) != 27 || len(kbBaseToken) != 27 || len(kbSheetToken) != 22 {
		t.Fatal("test token constants must match the documented lengths")
	}
	link := func(kind, token string) string {
		return "https://tenant.feishu.cn/" + kind + "/" + token
	}
	cases := []struct {
		name   string
		text   string
		wantID string
	}{
		{"docx 27", "notes " + link("docx", kbDocxToken), kbDocxToken},
		{"wiki 27", "notes " + link("wiki", kbWikiToken), kbWikiToken},
		{"base 27", "notes " + link("base", kbBaseToken), kbBaseToken},
		{"legacy sheet 22", "notes " + link("sheets", kbSheetToken), kbSheetToken},
		{"current sheet 27", "notes " + link("sheets", kbSheet27Token), kbSheet27Token},
		{"file 27", "notes " + link("file", kbDocxToken), kbDocxToken},
		{"query and anchor", link("wiki", kbWikiToken) + "?from=message#heading", kbWikiToken},
		{"sentence punctuation", link("docx", kbDocxToken) + ").", kbDocxToken},
		{"non-ASCII adjacent text", link("docx", kbDocxToken) + "é", kbDocxToken},
		{"end of line", link("base", kbBaseToken) + "\nnext line", kbBaseToken},
		{"short docx rejected", link("docx", "a1b2c3"), ""},
		{"short wiki rejected", link("wiki", "wikcnShort"), ""},
		{"short base rejected", link("base", "bascnShort"), ""},
		{"truncated 26-character token rejected", link("docx", kbDocxToken[:26]), ""},
		{"unicode ellipsis rejected", link("docx", kbDocxToken) + "…", ""},
		{"ascii ellipsis in middle rejected", link("wiki", kbWikiToken) + "... quoted preview", ""},
		{"encoded unicode ellipsis rejected", link("base", kbBaseToken) + "%E2%80%A6", ""},
		{"encoded ascii ellipsis rejected", link("docx", kbDocxToken) + "%2E%2E%2E", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, e := replayStore(t)
			at := time.Now().Add(-time.Hour)
			n, err := e.Ingest(context.Background(), named("example"), SourceChat{ID: "thread", Name: "Example"}, []SourceMessage{{
				ID: "message-1", At: at, SenderName: "Example Sender", Text: c.text,
			}})
			if err != nil || n != 1 {
				t.Fatalf("Ingest = %d, %v; want one archived line", n, err)
			}
			if c.wantID == "" {
				if ids := docIDs(s); len(ids) != 0 {
					t.Fatalf("rejected link wrote document stubs %v", ids)
				}
				return
			}
			it, ok := s.Item(KindDoc, c.wantID)
			if !ok {
				t.Fatalf("document stub %q was not written; ids %v", c.wantID, docIDs(s))
			}
			if !it.At.Equal(at) || it.Where != "example-thread" {
				t.Fatalf("stub sighting = at %v where %q, want %v and example-thread", it.At, it.Where, at)
			}
		})
	}
}

func TestReplayedLiveMessageBackfillsDocStubWithoutWritingAgain(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour)
	original := SourceMessage{ID: "message-1", At: at, SenderName: "Example Sender", Text: "original body"}
	ingestMessages(t, e, "example", "thread", 1, original)
	before, err := s.receipts("example", "thread", "example-thread")
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := before.Lines["message-1"].Hash
	if beforeHash == "" {
		t.Fatal("first ingest did not record the message line hash")
	}

	replayed := original
	replayed.Text = "replayed preview https://tenant.feishu.cn/docx/" + kbDocxToken
	ingestMessages(t, e, "example", "thread", 0, replayed)

	assertArchiveCounts(t, s, "example-thread", 1, 1)
	archive := s.Since("example-thread", time.Time{}, 1<<20)
	if !strings.Contains(archive, "original body") || strings.Contains(archive, "replayed preview") {
		t.Fatalf("replay changed the archived body: %q", archive)
	}
	if _, ok := s.Item(KindDoc, kbDocxToken); !ok {
		t.Fatal("duplicate replay did not backfill the document stub")
	}
	after, err := s.receipts("example", "thread", "example-thread")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.IDs) != 1 || after.Lines["message-1"].Hash != beforeHash {
		t.Fatalf("replay changed the idempotent receipt: before %+v after %+v", before, after)
	}
}

func TestAlignedLiveDuplicateBackfillsDocStubAndReceipt(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour)
	ingestMessages(t, e, "example", "thread", 1, SourceMessage{
		ID: "baseline", At: at.Add(-time.Minute), SenderName: "Example Sender", Text: "baseline",
	})
	e.Align = func(Source, SourceChat, SourceMessage) bool { return true }
	dup := SourceMessage{
		ID: "aligned-1", At: at, SenderName: "Example Sender",
		Text: "duplicate https://tenant.feishu.cn/wiki/" + kbWikiToken,
	}
	ingestMessages(t, e, "example", "thread", 0, dup)
	assertArchiveCounts(t, s, "example-thread", 1, 1)
	if _, ok := s.Item(KindDoc, kbWikiToken); !ok {
		t.Fatal("aligned duplicate did not backfill the document stub")
	}
	r, err := s.receipts("example", "thread", "example-thread")
	if err != nil {
		t.Fatal(err)
	}
	if _, seen := r.IDs["aligned-1"]; !seen {
		t.Fatalf("aligned duplicate receipt was not recorded: %+v", r.IDs)
	}
}

func TestReplayedTruncatedLinkStillWritesNoStub(t *testing.T) {
	for _, text := range []string{
		"preview https://tenant.feishu.cn/docx/a1b2c3",
		"preview https://tenant.feishu.cn/wiki/" + kbWikiToken + "…",
		"preview https://tenant.feishu.cn/base/" + kbBaseToken + "... more",
	} {
		t.Run(text, func(t *testing.T) {
			s, e := replayStore(t)
			at := time.Now().Add(-time.Hour)
			original := SourceMessage{ID: "message-1", At: at, SenderName: "Example Sender", Text: "original body"}
			ingestMessages(t, e, "example", "thread", 1, original)
			replayed := original
			replayed.Text = text
			ingestMessages(t, e, "example", "thread", 0, replayed)
			if ids := docIDs(s); len(ids) != 0 {
				t.Fatalf("truncated replay link wrote stubs %v", ids)
			}
			assertArchiveCounts(t, s, "example-thread", 1, 1)
		})
	}
}

func TestHistoryImportStillSkipsDocumentStubs(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour)
	c := &Chat{ID: "example-thread", Source: "example", SourceID: "thread", Name: "Example"}
	added, err := e.WriteHistory(context.Background(), c, []SourceMessage{{
		ID: "history-1", At: at, SenderName: "Example Sender",
		Text: "history https://tenant.feishu.cn/docx/" + kbDocxToken,
	}}, HistoryWrite{})
	if err != nil || added != 1 {
		t.Fatalf("WriteHistory = %d, %v; want one line", added, err)
	}
	if ids := docIDs(s); len(ids) != 0 {
		t.Fatalf("history import unexpectedly wrote document stubs %v", ids)
	}
}
