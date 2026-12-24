package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestTagItemsPromptUsesCurrentBatchBodyEvidence(t *testing.T) {
	if tagItemsBatch != 20 {
		t.Fatalf("tagItemsBatch = %d, want 20", tagItemsBatch)
	}
	m := &tagReplyModel{}
	e := testEngine(t, m)
	ctx := context.Background()
	for i := range tagItemsBatch + 1 {
		id := fmt.Sprintf("doc-%02d", i)
		body := fmt.Sprintf("Opening synthetic evidence for item %02d. ", i) +
			strings.Repeat("Detailed synthetic body text for tagging. ", 20)
		it := &Item{
			Kind: KindDoc, ID: id, Title: "Synthetic document " + id, Content: body,
			Signals: []string{kbwire.SignalMentions, kbwire.SignalAuthored},
		}
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	metadata, err := e.Store.ItemsContext(ctx, KindDoc)
	if err != nil {
		t.Fatal(err)
	}
	if len(metadata) != tagItemsBatch+1 {
		t.Fatalf("metadata items = %d, want %d", len(metadata), tagItemsBatch+1)
	}

	var prompt string
	var fullReads int64
	m.fn = func(_ context.Context, _, user string, out any) error {
		prompt = user
		fullReads = e.Store.itemFullReads.Load()
		return json.Unmarshal([]byte(`{"items":[]}`), out)
	}
	if _, err := e.TagItems(ctx, 1); err != nil {
		t.Fatalf("TagItems: %v", err)
	}
	if m.calls != 1 {
		t.Fatalf("model calls = %d, want 1", m.calls)
	}
	if fullReads != 0 {
		t.Fatalf("unbounded full-body reads before the model call = %d, want 0", fullReads)
	}
	if got := strings.Count(prompt, "body_preview="); got != tagItemsBatch {
		t.Fatalf("prompt previews = %d, want %d", got, tagItemsBatch)
	}
	if got := strings.Count(prompt, "body_bytes="); got != tagItemsBatch {
		t.Fatalf("prompt body sizes = %d, want %d", got, tagItemsBatch)
	}
	if got := strings.Count(prompt, "signals="); got != tagItemsBatch {
		t.Fatalf("prompt signal sets = %d, want %d", got, tagItemsBatch)
	}
	if !strings.Contains(prompt, "signals=mentions,authored") {
		t.Fatalf("prompt does not contain canonical owner signals: %s", prompt)
	}
	if strings.Contains(prompt, "docs/doc-20") {
		t.Fatal("the next batch was loaded into the current tagging prompt")
	}

	view := e.tagPromptItem(metadata[0], "docs/"+metadata[0].ID, metadata[0].At, "synthetic")
	if view.BodyBytes < 500 {
		t.Fatalf("BodyBytes = %d, want the stored decoded size", view.BodyBytes)
	}
	if n := utf8.RuneCountInString(view.BodyPreview); n != tagItemBodyPreviewRunes {
		t.Fatalf("preview runes = %d, want exactly %d for a long body", n, tagItemBodyPreviewRunes)
	}
	if !strings.HasPrefix(view.BodyPreview, "Opening synthetic evidence") {
		t.Fatalf("preview does not start with the opening text: %q", view.BodyPreview)
	}
	if len(view.Signals) != 2 {
		t.Fatalf("preview signals = %v, want both stored signals", view.Signals)
	}
	if metadata[0].Content != "" || !metadata[0].contentOmitted {
		t.Fatal("building the prompt mutated the metadata-only list row")
	}
}

func TestTagPreviewRuneBoundaries(t *testing.T) {
	for _, n := range []int{499, 500, 501} {
		content := strings.Repeat("a", n)
		raw, err := json.Marshal(Item{Kind: KindDoc, ID: "synthetic", Content: content})
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"text", "json"} {
			var got string
			if mode == "text" {
				got = tagPreviewFromText(content)
			} else {
				got = tagPreviewFromJSON(bytes.NewReader(raw))
			}
			runes := []rune(got)
			if len(runes) > tagItemBodyPreviewRunes {
				t.Fatalf("%d input runes (%s): preview has %d runes", n, mode, len(runes))
			}
			if n <= tagItemBodyPreviewRunes && strings.HasSuffix(got, "…") {
				t.Fatalf("%d input runes (%s): complete short body gained an ellipsis", n, mode)
			}
			if n == tagItemBodyPreviewRunes+1 {
				want := strings.Repeat("a", tagItemBodyPreviewRunes-1) + "…"
				if got != want {
					t.Fatalf("%d input runes (%s): overflow preview differs from the bounded prefix", n, mode)
				}
			}
		}
	}
}

func TestTagPreviewFoldsOnlyThePrefix(t *testing.T) {
	content := "  \n\t" + strings.Repeat("a", tagItemBodyPreviewRunes) + " \n\t "
	if got := tagPreviewFromText(content); got != strings.Repeat("a", tagItemBodyPreviewRunes) {
		t.Fatalf("whitespace around exactly 500 non-whitespace runes changed the result: %d runes", len([]rune(got)))
	}
	raw, err := json.Marshal(Item{Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if got := tagPreviewFromJSON(bytes.NewReader(raw)); got != strings.Repeat("a", tagItemBodyPreviewRunes) {
		t.Fatalf("JSON whitespace folding changed the exact-boundary preview: %d runes", len([]rune(got)))
	}
}

func TestTagPreviewLargeJSONReadIsBounded(t *testing.T) {
	content := strings.Repeat("Synthetic body text with many words. ", 128<<10)
	raw, err := json.Marshal(Item{Kind: KindDoc, ID: "synthetic-large", Title: "Large synthetic document", Content: content})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= tagItemBodyScanBytes {
		t.Fatalf("test document is only %d bytes, want more than the scan cap", len(raw))
	}
	reader := bytes.NewReader(raw)
	got := tagPreviewFromJSON(reader)
	consumed := len(raw) - reader.Len()
	if consumed > tagItemBodyScanBytes {
		t.Fatalf("bytes read = %d, cap %d", consumed, tagItemBodyScanBytes)
	}
	if consumed == len(raw) {
		t.Fatal("the reader consumed the entire multi-megabyte document")
	}
	if n := utf8.RuneCountInString(got); n == 0 || n > tagItemBodyPreviewRunes {
		t.Fatalf("preview runes = %d, want 1..%d", n, tagItemBodyPreviewRunes)
	}
}

func TestTagPromptItemSkipsReadWithoutBodyEvidence(t *testing.T) {
	e := testEngine(t, &tagReplyModel{})
	it := &Item{
		Kind: KindDoc, ID: "synthetic-no-body", Title: "Synthetic metadata only",
		contentOmitted: true,
	}
	if err := e.Store.PutItem(&Item{
		Kind: KindDoc, ID: it.ID, Title: it.Title, Content: "Unexpected stored body evidence",
	}); err != nil {
		t.Fatal(err)
	}
	view := e.tagPromptItem(it, "docs/"+it.ID, time.Time{}, "synthetic")
	if view.BodyPreview != "" || view.BodyBytes != 0 {
		t.Fatalf("metadata without body evidence opened the body: %+v", view)
	}
	if e.Store.itemFullReads.Load() != 0 {
		t.Fatal("metadata-only preview requested an unbounded full-body read")
	}
}
