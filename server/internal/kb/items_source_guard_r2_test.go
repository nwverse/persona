package kb

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

func TestNoKidAliasUpdatePreservesCanonicalKeyAndFutureAdmission(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	const key = "feishu_doc:nokid-preserved"
	old := &Item{
		Kind: KindDoc, ID: "doc-nokid-owner", Source: "lark", CanonicalKey: key,
		Aliases: []string{"wiki-nokid"}, Title: "Before", Content: "before", Revision: 5, BodyHash: "hash-5",
		Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: "search"}},
	}
	if err := e.Store.PutItem(old); err != nil {
		t.Fatal(err)
	}
	incoming := kbwire.Item{
		Kind: KindDoc, ID: "wiki-nokid", Title: "After", Content: "after", Revision: 6, BodyHash: "hash-6",
		Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: "search"}},
	}
	res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("legal no-kid update rejected: %+v", res.Conflicts)
	}
	got, ok := e.Store.Item(KindDoc, old.ID)
	if !ok || got.CanonicalKey != key {
		t.Fatalf("canonical key erased: %+v", got)
	}
	if named, ok := e.Store.canonicalItemByName(KindDoc, "wiki-nokid"); !ok || named.ID != old.ID {
		t.Fatalf("canonical alias index lost the record: %+v, ok=%v", named, ok)
	}

	foreign := canonicalIncoming("doc-foreign-after-preserve", key, "Foreign", 7,
		kbwire.SourceRef{Channel: larksyncwire.ConnectorID, Account: "account-personal", Entry: "drive"})
	res, err = e.IngestPushedItems(ctx, larksyncwire.ConnectorID, []kbwire.Item{foreign})
	if err != nil {
		t.Fatal(err)
	}
	assertConflict(t, res, 0, key, itemConflictSource, reasonCrossSource)
}

func TestPushedAdmissionFailsClosedOnMissingIdentity(t *testing.T) {
	ctx := context.Background()
	t.Run("existing target without owner or channels", func(t *testing.T) {
		e := testEngine(t, nil)
		old := &Item{Kind: KindDoc, ID: "doc-orphan", Title: "Orphan"}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		incoming := canonicalIncoming(old.ID, "feishu_doc:orphan", "Claim", 2,
			kbwire.SourceRef{Channel: "lark", Account: "account-a", Entry: "search"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:orphan", itemConflictSource, reasonCrossSource)
	})

	t.Run("empty trusted source on a new item", func(t *testing.T) {
		e := testEngine(t, nil)
		incoming := canonicalIncoming("doc-empty-source", "feishu_doc:empty-source", "No source", 1)
		res, err := e.IngestPushedItems(ctx, "", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:empty-source", itemConflictSource, reasonCrossSource)
		if _, ok := e.Store.Item(KindDoc, incoming.ID); ok {
			t.Fatal("item without a trusted source was stored")
		}
	})

	t.Run("larksync ref on otherwise unattributed target", func(t *testing.T) {
		e := testEngine(t, nil)
		old := &Item{Kind: KindDoc, ID: "doc-unattributed-sync", Source: "connector-x",
			Sources: []kbwire.SourceRef{{Channel: larksyncwire.ConnectorID, Entry: "drive"}}}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		incoming := canonicalIncoming(old.ID, "feishu_doc:unattributed-sync", "Lark write", 3,
			kbwire.SourceRef{Channel: "lark", Account: "account-a", Entry: "search"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:unattributed-sync", itemConflictSource, reasonCrossSource)
	})

	t.Run("invalid account on non-lark target activates checks", func(t *testing.T) {
		e := testEngine(t, nil)
		old := &Item{Kind: KindDoc, ID: "doc-invalid-account", Source: "connector-x",
			Sources: []kbwire.SourceRef{{Channel: "connector-x", Account: "bad\naccount", Entry: "feed"}}}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		incoming := canonicalIncoming(old.ID, "feishu_doc:invalid-account", "Write", 3,
			kbwire.SourceRef{Channel: "connector-x", Account: "account-a", Entry: "feed"})
		res, err := e.IngestPushedItems(ctx, "connector-x", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:invalid-account", itemConflictAccount, reasonAccountMismatch)
	})
}

func TestPushedAdmissionTargetDeletionDoesNotPanicOrSkipValidation(t *testing.T) {
	ctx := context.Background()
	seed := func(t *testing.T) (*Engine, *Item) {
		t.Helper()
		e := testEngine(t, nil)
		old := &Item{Kind: KindDoc, ID: "doc-delete-race", Source: "lark", CanonicalKey: "feishu_doc:delete-race",
			Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: "gateway"}}}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		return e, old
	}
	deleteAtCheckpoint := func(e *Engine, id string) {
		e.beforeItemAdmission = func() {
			if err := os.Remove(e.Store.entityPath(KindDoc, id)); err != nil && !os.IsNotExist(err) {
				t.Errorf("delete target at admission checkpoint: %v", err)
			}
		}
	}

	t.Run("legal incoming becomes a new write", func(t *testing.T) {
		e, old := seed(t)
		deleteAtCheckpoint(e, old.ID)
		incoming := canonicalIncoming("doc-delete-new", "feishu_doc:delete-race", "After delete", 6,
			kbwire.SourceRef{Channel: "lark", Account: "account-a", Entry: "search"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Conflicts) != 0 || res.Written != 1 {
			t.Fatalf("result = %+v, want one new write", res)
		}
		if _, ok := e.Store.Item(KindDoc, incoming.ID); !ok {
			t.Fatal("legal incoming was not stored after target deletion")
		}
	})

	t.Run("forged incoming is still rejected", func(t *testing.T) {
		e, old := seed(t)
		deleteAtCheckpoint(e, old.ID)
		incoming := canonicalIncoming("doc-delete-forged", "feishu_doc:delete-race", "Forged after delete", 6,
			kbwire.SourceRef{Channel: larksyncwire.ConnectorID, Account: "account-a", Entry: "drive"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:delete-race", itemConflictSource, reasonCrossSource)
		if _, ok := e.Store.Item(KindDoc, incoming.ID); ok {
			t.Fatal("forged incoming was stored after target deletion")
		}
	})
}
