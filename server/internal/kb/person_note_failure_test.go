package kb

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type failChatMetadataCodec struct {
	IdentityBlobCodec
	aad []byte
}

func (c failChatMetadataCodec) Seal(ctx context.Context, scope KeyScope, aad, plain []byte) ([]byte, error) {
	if bytes.Equal(c.aad, aad) {
		return nil, errors.New("synthetic chat publication failure")
	}
	return c.IdentityBlobCodec.Seal(ctx, scope, aad, plain)
}

func TestPersistedPersonNoteMirrorsOnEveryChatWriteOutcome(t *testing.T) {
	for _, outcome := range []string{"error", "not_written"} {
		t.Run(outcome, func(t *testing.T) {
			e := testEngine(t, nil)
			at := time.Now().Add(-time.Hour)
			if n, err := e.Ingest(t.Context(), named("example"), SourceChat{ID: "garden", Kind: "pr", Name: "Garden"}, []SourceMessage{{ID: "first", SenderID: "contact", SenderName: "Contact", Text: "Synthetic update", Type: "TEXT", At: at}}); err != nil || n != 1 {
				t.Fatalf("ingest=%d error=%v", n, err)
			}
			chat, _ := e.Store.Chat(ChatID("example", "garden"))
			if len(chat.People) != 1 {
				t.Fatalf("missing person: %+v", chat)
			}
			if outcome == "error" {
				e.Store.SetBlobCodec(failChatMetadataCodec{aad: blobAAD(KindChat, chat.ID, "meta.json")}, nil)
			} else {
				e.Store.changed = func(change Change) {
					if change.Kind == KindPerson {
						current := *chat
						current.SourceID = "replacement"
						if err := writeJSON(e.Store.entityPath(KindChat, chat.ID), &current); err != nil {
							t.Error(err)
						}
					}
				}
			}
			lock := heavydisk.New(filepath.Join(e.Store.Dir, heavydisk.FileName))
			admission, err := lock.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ctx := heavydisk.WithPhases(t.Context(), admission)
			calls := 0
			e.IndexContext = func(indexCtx context.Context, kind, id, _ string, _ Tagging, one string, _ time.Time) {
				if kind != KindPerson {
					return
				}
				calls++
				if id != chat.People[0] || one != "Persisted synthetic note" {
					t.Fatalf("wrong note mirror: %s %q", id, one)
				}
				if _, ok := indexCtx.Deadline(); ok {
					t.Error("note mirror inherited disk deadline")
				}
				h, err := heavydisk.New(lock.Path()).Begin(t.Context())
				if err != nil {
					t.Error(err)
				}
				h.End()
				if !e.Store.chatMu.TryLock() {
					t.Error("note mirror retained chat lock")
				} else {
					e.Store.chatMu.Unlock()
				}
				if !e.Store.applyMu.TryLock() {
					t.Error("note mirror retained apply lock")
				} else {
					e.Store.applyMu.Unlock()
				}
			}
			err = e.publishChatDigest(ctx, chat, compressWindow{}, kbwire.ChatDigest{People: []kbwire.ChatPersonNote{{Name: "Contact", Note: "Persisted synthetic note"}}}, e.Store.purgeEpoch.Load())
			if (err != nil) != (outcome == "error") {
				t.Fatalf("chat outcome=%s error=%v", outcome, err)
			}
			person, _ := e.Store.Person(chat.People[0])
			if person.Note != "Persisted synthetic note" || calls != 1 {
				t.Fatalf("persisted note mirror lost: note=%q calls=%d", person.Note, calls)
			}
		})
	}
}
