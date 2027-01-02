package db_test

import (
	"errors"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance/provenancestore"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func openMemoryPurgeTestDB(t *testing.T, truncate bool) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	if truncate {
		if err := d.TruncateForTest(t.Context()); err != nil {
			d.Close()
			t.Fatal(err)
		}
	}
	t.Cleanup(d.Close)
	return d
}

func TestMemoryPurgeDurableIntentAndArtifactErasure(t *testing.T) {
	d := openMemoryPurgeTestDB(t, true)
	ctx := t.Context()
	pStore := provenancestore.NewFromDB(d)
	id := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "note.md")
	for _, content := range []string{"earlier confidential payload", "later confidential payload"} {
		if _, err := pStore.AppendArtifactProvenanceVersion(ctx, provenancestore.ArtifactProvenanceAppend{
			ArtifactID: id, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "default", Name: "note.md",
			Source: assistantwire.ProvenanceSourceOwnerManual, ContentText: content,
		}); err != nil {
			t.Fatal(err)
		}
	}
	i, err := memorypurge.Accept(ctx, d, "forget-note", assistantwire.PurgeSelector{
		Artifact: &assistantwire.PurgeArtifact{ID: id, Scope: "default", Name: "note.md"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A different database handle observes the same persisted fence.
	reopened := openMemoryPurgeTestDB(t, false)
	reopenedProv := provenancestore.NewFromDB(reopened)
	l, err := memorypurge.Load(ctx, reopened)
	if err != nil || !memorypurge.ArtifactPending(l, id) || l.Epoch != i.Tombstone.Epoch {
		t.Fatalf("persisted intent: %+v %v", l, err)
	}
	if err := reopenedProv.EraseArtifactHistory(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := reopenedProv.GetArtifactProvenanceVersion(ctx, id, 1); !errors.Is(err, provenancestore.ErrArtifactProvenanceNotFound) {
		t.Fatalf("old version remains recoverable: %v", err)
	}
	v, err := reopenedProv.LatestArtifactProvenanceVersion(ctx, id)
	if err != nil || v.ContentText != "" || v.PrevDigest != "" || v.ContentBytes != 0 || v.Version != 2 {
		t.Fatalf("erased history: %+v %v", v, err)
	}
	if _, err := memorypurge.ArtifactDone(ctx, reopened, i.Tombstone); err != nil {
		t.Fatal(err)
	}
	l, err = memorypurge.Load(ctx, d)
	if err != nil || l.Intents["forget-note"].Phase != assistantwire.PurgeComplete || !memorypurge.ArtifactRevoked(l, id) {
		t.Fatalf("durable tombstone: %+v %v", l, err)
	}
}
