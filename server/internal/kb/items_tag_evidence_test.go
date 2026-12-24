package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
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
	if fullReads != tagItemsBatch {
		t.Fatalf("full body reads before the model call = %d, want %d", fullReads, tagItemsBatch)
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
