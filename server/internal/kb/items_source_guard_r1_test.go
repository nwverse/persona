package kb

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// A shared alias names two canonical records with different keys. The name cache refuses to choose one, so admission
// must scan every candidate instead of skipping the check and converging a hollow neighbor across sources.
func TestPushedAdmissionChecksEveryAmbiguousCandidateAndPreservesNeighbors(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	refsA := []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: "search"}}
	refsB := []kbwire.SourceRef{{Channel: larksyncwire.ConnectorID, Account: "account-personal", Entry: "drive"}}
	for _, item := range []*Item{
		{Kind: KindDoc, ID: "doc-candidate-a", Source: "lark", CanonicalKey: "feishu_doc:key-a",
			Aliases: []string{"shared-token"}, Title: "A", Content: "body-a", Revision: 3, Sources: refsA},
		{Kind: KindDoc, ID: "doc-candidate-b", Source: larksyncwire.ConnectorID, CanonicalKey: "feishu_doc:key-b",
			Aliases: []string{"shared-token"}, Title: "B", Content: "body-b", Revision: 4, Sources: refsB},
	} {
		if err := e.Store.PutItem(item); err != nil {
			t.Fatal(err)
		}
	}
	beforeA, _ := e.Store.Item(KindDoc, "doc-candidate-a")
	beforeB, _ := e.Store.Item(KindDoc, "doc-candidate-b")
	incoming := canonicalIncoming("doc-incoming-a", "feishu_doc:key-a", "Incoming", 8, refsA...)
	incoming.Aliases = []string{"shared-token"}
	res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
	if err != nil {
		t.Fatal(err)
	}
	assertConflict(t, res, 0, "feishu_doc:key-a", itemConflictSource, reasonCrossSource)
	afterA, _ := e.Store.Item(KindDoc, "doc-candidate-a")
	afterB, _ := e.Store.Item(KindDoc, "doc-candidate-b")
	if got := snapshotItem(afterA); !reflect.DeepEqual(got, snapshotItem(beforeA)) {
		t.Fatalf("candidate A changed: %+v", got)
	}
	if got := snapshotItem(afterB); !reflect.DeepEqual(got, snapshotItem(beforeB)) {
		t.Fatalf("candidate B changed: %+v", got)
	}
}

func TestPushedAdmissionRejectsForgedChannelAndInvalidNewBatch(t *testing.T) {
	ctx := context.Background()
	t.Run("forged explicit channel", func(t *testing.T) {
		e := testEngine(t, nil)
		old := &Item{Kind: KindDoc, ID: "doc-forge", Source: "lark", CanonicalKey: "feishu_doc:forge",
			Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: "gateway"}}}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		incoming := canonicalIncoming("doc-forge-in", "feishu_doc:forge", "Forged", 5,
			kbwire.SourceRef{Channel: larksyncwire.ConnectorID, Account: "account-a", Entry: "drive"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:forge", itemConflictSource, reasonCrossSource)
	})

	t.Run("new item with forged channel", func(t *testing.T) {
		e := testEngine(t, nil)
		incoming := canonicalIncoming("doc-new-forge", "feishu_doc:new-forge", "New forged", 1,
			kbwire.SourceRef{Channel: larksyncwire.ConnectorID, Account: "account-a", Entry: "drive"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:new-forge", itemConflictSource, reasonCrossSource)
		if _, ok := e.Store.Item(KindDoc, incoming.ID); ok {
			t.Fatal("invalid new batch was stored")
		}
	})

	t.Run("account-bound target rejects accountless write", func(t *testing.T) {
		e := testEngine(t, nil)
		old := &Item{Kind: KindDoc, ID: "doc-bound", Source: "lark", CanonicalKey: "feishu_doc:bound",
			Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: "gateway"}}}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		incoming := canonicalIncoming("doc-bound-in", "feishu_doc:bound", "No account", 5,
			kbwire.SourceRef{Channel: "lark", Entry: "search"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, "feishu_doc:bound", itemConflictAccount, reasonAccountMismatch)
	})
}

func TestPushedNoKidStaleShellCompletionPreservesOwnerVersionAndBody(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	old := &Item{
		Kind: KindDoc, ID: "doc-legacy-nokid", Source: "lark", CanonicalKey: "feishu_doc:legacy-nokid",
		Title: "Stored title", Content: "stored body", Revision: 9, BodyHash: "hash-9",
		Sources: []kbwire.SourceRef{{Channel: "lark", Entry: "gateway"}},
	}
	if err := e.Store.PutItem(old); err != nil {
		t.Fatal(err)
	}
	incoming := kbwire.Item{
		Kind: KindDoc, ID: old.ID, Title: "Stale replacement", Content: "stale body", Revision: 1,
		Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: "live_sync"}},
	}
	res, err := e.IngestPushedItems(ctx, "connector-lark", []kbwire.Item{incoming})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 0 || res.Updated != 1 {
		t.Fatalf("stale completion result = %+v, want one update", res)
	}
	got, _ := e.Store.Item(KindDoc, old.ID)
	if got.Source != "lark" || got.Revision != 9 || got.Title != "Stored title" || got.Content != "stored body" || got.BodyHash != "hash-9" {
		t.Fatalf("stale completion changed protected fields: %+v", got)
	}
	if len(got.Sources) != 2 {
		t.Fatalf("sources = %+v, want gateway and live_sync", got.Sources)
	}
	for _, ref := range got.Sources {
		if ref.Channel == "lark" && ref.Account != "account-a" {
			t.Fatalf("legacy source was not completed: %+v", got.Sources)
		}
	}

	newer := incoming
	newer.Revision = 10
	newer.Title = "Allowed new title"
	res, err = e.IngestPushedItems(ctx, "connector-lark", []kbwire.Item{newer})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("same-account update rejected: %+v", res.Conflicts)
	}
	got, _ = e.Store.Item(KindDoc, old.ID)
	if got.Source != "lark" || got.Revision != 10 || got.Title != "Allowed new title" {
		t.Fatalf("non-stale cross-connector update did not preserve owner and version semantics: %+v", got)
	}
}

func TestDocTitleRequiresTrustedChannelAndNormalizesLiveEntry(t *testing.T) {
	e := testEngine(t, nil)
	for _, tc := range []struct {
		name string
		refs []kbwire.SourceRef
		want bool
	}{
		{name: "different explicit channel", refs: []kbwire.SourceRef{{Channel: "other", Account: "a", Entry: "search"}}},
		{name: "case and space normalized self only", refs: []kbwire.SourceRef{{Channel: "lark", Account: "a", Entry: "  Docs_Live_KB  "}}},
		{name: "normalized self excluded beside independent", refs: []kbwire.SourceRef{
			{Channel: "lark", Account: "a", Entry: "search"},
			{Channel: "lark", Account: "a", Entry: " DOCS_LIVE_KB "},
		}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &Item{Source: "lark", Sources: tc.refs}
			account, send := e.docTitleLookupAccount(it, "lark")
			if send != tc.want {
				t.Fatalf("send = %v account = %q, want send %v", send, account, tc.want)
			}
			if tc.want && account != "a" {
				t.Fatalf("account = %q, want a", account)
			}
		})
	}
}

func TestEmptyItemWriteAckOmitsConflictArrays(t *testing.T) {
	raw, err := json.Marshal(kbwire.ItemsWriteAck{Written: 1})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"conflicts", "rejected"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("empty ack contains %q: %s", key, raw)
		}
	}
}
