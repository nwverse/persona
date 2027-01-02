package kb

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

type codecChatDigest struct{}

func (codecChatDigest) DigestChat(context.Context, prompts.KBOwner, prompts.KBCompressInput) (kbwire.ChatDigest, error) {
	return kbwire.ChatDigest{Summary: "Synthetic codec compression"}, nil
}

func TestCompressionPreservesBlobCodecAndContextPublication(t *testing.T) {
	e := testEngine(t, nil)
	e.Store.SetBlobCodec(newTestAEADCodec(t, ScopePersonal), nil)
	if n, err := e.Ingest(t.Context(), named("example"), SourceChat{ID: "garden", Name: "Garden", Kind: "pr"}, []SourceMessage{{ID: "first", SenderID: "example", SenderName: "Example", Text: "Synthetic update", Type: "TEXT", At: time.Now().Add(-time.Hour)}}); err != nil || n != 1 {
		t.Fatalf("ingest = %d, %v", n, err)
	}
	backend := &recordedContextBackend{}
	e.Store.SetContextBackend(backend)
	chat, ok := e.Store.Chat(ChatID("example", "garden"))
	if !ok {
		t.Fatal("missing synthetic chat")
	}
	if err := e.CompressWith(t.Context(), chat, codecChatDigest{}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(e.Store.path(KindChat, chat.ID, "summary.md"))
	if err != nil || !bytes.HasPrefix(raw, []byte("ENV1")) || bytes.Contains(raw, []byte("Synthetic codec compression")) {
		t.Fatalf("compression bypassed BlobCodec: error=%v", err)
	}
	if got := e.Store.Summary(KindChat, chat.ID); !strings.Contains(got, "Synthetic codec compression") {
		t.Fatalf("decoded summary = %q", got)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.puts) == 0 {
		t.Fatal("compression lost ContextBackend publication")
	}
	for _, env := range backend.puts {
		if string(env.Kind) == KindChat && string(env.ID) == chat.ID && strings.Contains(env.Summary, "Synthetic codec compression") {
			return
		}
	}
	t.Fatal("ContextBackend did not receive the committed decoded chat summary")
}
