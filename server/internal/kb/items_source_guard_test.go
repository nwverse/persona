package kb

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

func sameItemWriteAck(got, want ingestItemsResult) bool {
	return got.Written == want.Written && got.Updated == want.Updated && got.Skipped == want.Skipped &&
		reflect.DeepEqual(got.Conflicts, want.Conflicts) && reflect.DeepEqual(got.Rejected, want.Rejected)
}

type itemSourceSnapshot struct {
	Title        string
	Content      string
	CanonicalKey string
	Revision     int64
	BodyHash     string
	Sources      []kbwire.SourceRef
	Aliases      []string
	Signals      []string
}

func snapshotItem(it *Item) itemSourceSnapshot {
	return itemSourceSnapshot{
		Title: it.Title, Content: it.Content, CanonicalKey: it.CanonicalKey, Revision: it.Revision,
		BodyHash: it.BodyHash, Sources: append([]kbwire.SourceRef(nil), it.Sources...),
		Aliases: append([]string(nil), it.Aliases...), Signals: append([]string(nil), it.Signals...),
	}
}

func assertConflict(t *testing.T, res ingestItemsResult, index int, key, code, reason string) {
	t.Helper()
	want := kbwire.ItemConflict{Index: index, Key: key, Code: code, Reason: reason, Permanent: true}
	if len(res.Conflicts) != 1 || res.Conflicts[0] != want {
		t.Fatalf("conflicts = %+v, want %+v", res.Conflicts, want)
	}
	if !reflect.DeepEqual(res.Rejected, res.Conflicts) {
		t.Fatalf("rejected = %+v, conflicts = %+v; want identical entries", res.Rejected, res.Conflicts)
	}
}

func canonicalIncoming(id, key, title string, revision int64, refs ...kbwire.SourceRef) kbwire.Item {
	return kbwire.Item{
		Kind: KindDoc, ID: id, CanonicalKey: key, Title: title, Content: "body for " + id,
		Revision: revision, BodyHash: "hash-" + id, Sources: refs,
	}
}

// TestIngestRejectsExistingCrossSourceCanonicalTarget covers the no-concurrency leak: a canonical key already
// names a record from another channel. The refused entry changes nothing, and the next valid batch item commits.
func TestIngestRejectsExistingCrossSourceCanonicalTarget(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	const key = "feishu_doc:token-shared"
	old := &Item{
		Kind: KindDoc, ID: "doc-shared", Source: larksyncwire.ConnectorID, CanonicalKey: key,
		Aliases: []string{"wiki-shared"}, Title: "Original title", Content: "original body",
		Revision: 7, BodyHash: "hash-old", Signals: []string{kbwire.SignalAuthored},
		Sources: []kbwire.SourceRef{{Channel: larksyncwire.ConnectorID, Account: "account-personal", Entry: "message_link"}},
	}
	if err := e.Store.PutItem(old); err != nil {
		t.Fatal(err)
	}
	before, _ := e.Store.Item(KindDoc, old.ID)
	beforeSnap := snapshotItem(before)

	conflicting := canonicalIncoming("doc-work", key, "Replacement title", 9,
		kbwire.SourceRef{Channel: "lark", Account: "account-work", Entry: larkLiveKBEntry})
	res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{
		conflicting,
		{Kind: KindDoc, ID: "doc-valid", Title: "Valid new document"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertConflict(t, res, 0, key, itemConflictSource, reasonCrossSource)
	if res.Written != 1 || res.Updated != 0 || res.Skipped != 1 {
		t.Fatalf("counts = %+v, want one written and one refused", res)
	}
	after, ok := e.Store.Item(KindDoc, old.ID)
	if !ok {
		t.Fatal("existing target disappeared")
	}
	if got := snapshotItem(after); !reflect.DeepEqual(got, beforeSnap) {
		t.Fatalf("refused write changed target:\nbefore %+v\nafter  %+v", beforeSnap, got)
	}
	if _, ok := e.Store.Item(KindDoc, conflicting.ID); ok {
		t.Fatal("refused item created a new file")
	}
	if _, ok := e.Store.Item(KindDoc, "doc-valid"); !ok {
		t.Fatal("valid item in the same batch was refused with the conflicting entry")
	}
}

// TestIngestResolvesAliasForRequestWithoutCanonicalKey covers the no-kid path: the incoming id is an alias of a
// foreign canonical record, so it must be refused before the ordinary ID-only update path can merge anything.
func TestIngestResolvesAliasForRequestWithoutCanonicalKey(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	old := &Item{
		Kind: KindDoc, ID: "doc-canonical", Source: larksyncwire.ConnectorID,
		CanonicalKey: "feishu_doc:token-alias", Aliases: []string{"wiki-alias"},
		Title: "Foreign record", Revision: 4,
		Sources: []kbwire.SourceRef{{Channel: larksyncwire.ConnectorID, Account: "account-personal", Entry: "drive"}},
	}
	if err := e.Store.PutItem(old); err != nil {
		t.Fatal(err)
	}
	before, _ := e.Store.Item(KindDoc, old.ID)
	beforeSnap := snapshotItem(before)
	incoming := kbwire.Item{
		Kind: KindDoc, ID: "wiki-alias", Title: "Alias overwrite", Content: "must not merge", Revision: 8,
		Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-work", Entry: larkLiveKBEntry}},
	}
	res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
	if err != nil {
		t.Fatal(err)
	}
	assertConflict(t, res, 0, "wiki-alias", itemConflictSource, reasonCrossSource)
	after, _ := e.Store.Item(KindDoc, old.ID)
	if got := snapshotItem(after); !reflect.DeepEqual(got, beforeSnap) {
		t.Fatalf("alias refusal changed target:\nbefore %+v\nafter  %+v", beforeSnap, got)
	}
}

// TestAdmissionRereadsTargetAfterSourceChange drives the real pushed-ingestion path. The checkpoint changes the
// stored channel after the initial read (and after priming the alias cache), so admission must re-read every target
// before merging and refuse without changing title, body, aliases or sources.
func TestAdmissionRereadsTargetAfterSourceChange(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	old := &Item{
		Kind: KindDoc, ID: "doc-toctou", Source: "lark", CanonicalKey: "feishu_doc:toctou",
		Title: "Before", Content: "before body", Revision: 4,
		Sources: []kbwire.SourceRef{{Channel: "lark", Account: "account-work", Entry: "gateway"}},
	}
	if err := e.Store.PutItem(old); err != nil {
		t.Fatal(err)
	}
	e.Store.Items(KindDoc) // prime the metadata/alias cache before the source changes
	if _, ok := e.Store.canonicalItemByName(KindDoc, "doc-toctou"); !ok {
		t.Fatal("canonical name was not primed")
	}
	before, _ := e.Store.Item(KindDoc, old.ID)
	beforeSnap := snapshotItem(before)
	e.beforeItemAdmission = func() {
		fresh, ok := e.Store.Item(KindDoc, old.ID)
		if !ok {
			return
		}
		changed := *fresh
		changed.Sources = []kbwire.SourceRef{{Channel: larksyncwire.ConnectorID, Account: "account-personal", Entry: "drive"}}
		if err := e.Store.PutItem(&changed); err != nil {
			t.Errorf("change source at admission checkpoint: %v", err)
		}
	}
	wireItem := canonicalIncoming("doc-other-toctou", "feishu_doc:toctou", "Late write", 5,
		kbwire.SourceRef{Channel: "lark", Account: "account-work", Entry: "search"})
	res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{wireItem})
	if err != nil {
		t.Fatal(err)
	}
	assertConflict(t, res, 0, "feishu_doc:toctou", itemConflictSource, reasonCrossSource)
	after, ok := e.Store.Item(KindDoc, old.ID)
	if !ok {
		t.Fatal("target disappeared")
	}
	if after.Title != beforeSnap.Title || after.Content != beforeSnap.Content || after.CanonicalKey != beforeSnap.CanonicalKey {
		t.Fatalf("refused TOCTOU write changed the record: %+v", after)
	}
	if len(after.Sources) != 1 || after.Sources[0].Channel != larksyncwire.ConnectorID {
		t.Fatalf("test source change was not preserved untouched: %+v", after.Sources)
	}
	if _, ok := e.Store.Item(KindDoc, wireItem.ID); ok {
		t.Fatal("refused TOCTOU item created a new file")
	}
}

// TestConcurrentSameKeyCreation starts two channel-first writes at once. The engine ingestion critical section
// makes one create the record and the other re-read it before merging, so exactly one wins and one is rejected.
func TestConcurrentSameKeyCreation(t *testing.T) {
	e := testEngine(t, nil)
	const key = "feishu_doc:race-token"
	batches := [2]kbwire.Item{
		canonicalIncoming("doc-race-lark", key, "Lark write", 2,
			kbwire.SourceRef{Channel: "lark", Account: "account-work", Entry: "search"}),
		canonicalIncoming("doc-race-sync", key, "Sync write", 2,
			kbwire.SourceRef{Channel: larksyncwire.ConnectorID, Account: "account-personal", Entry: "drive"}),
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]ingestItemsResult, 2)
	errs := make([]error, 2)
	for i := range batches {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			source := "lark"
			if i == 1 {
				source = larksyncwire.ConnectorID
			}
			results[i], errs[i] = e.IngestPushedItems(context.Background(), source, []kbwire.Item{batches[i]})
		}(i)
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	written, refused := 0, 0
	for _, res := range results {
		written += res.Written
		refused += len(res.Conflicts)
		if len(res.Conflicts) > 0 {
			if res.Conflicts[0].Code != itemConflictSource || res.Conflicts[0].Reason != reasonCrossSource || !res.Conflicts[0].Permanent {
				t.Fatalf("unexpected conflict: %+v", res.Conflicts)
			}
		}
	}
	if written != 1 || refused != 1 {
		t.Fatalf("written=%d refused=%d, want one each; results=%+v", written, refused, results)
	}
	if ids := e.Store.IDs(KindDoc); len(ids) != 1 {
		t.Fatalf("stored document ids = %v, want exactly one winner", ids)
	}
}

func TestLegacyShellCompletionAndAccountLock(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	const key = "feishu_doc:legacy-shell"
	old := &Item{
		Kind: KindDoc, ID: "doc-legacy", Source: "lark", CanonicalKey: key,
		Title: "Legacy title", Revision: 7, BodyHash: "hash-7",
		Sources: []kbwire.SourceRef{{Channel: "lark", Entry: "gateway"}},
	}
	if err := e.Store.PutItem(old); err != nil {
		t.Fatal(err)
	}
	first := canonicalIncoming("doc-independent", key, "Independent title", 8,
		kbwire.SourceRef{Channel: "lark", Account: "account-a", Entry: "live_sync"})
	res, err := e.IngestPushedItems(ctx, "connector-lark", []kbwire.Item{first})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) != 0 || res.Updated != 1 {
		t.Fatalf("independent completion result = %+v, want one update", res)
	}
	bound, _ := e.Store.Item(KindDoc, old.ID)
	if len(bound.Sources) == 0 {
		t.Fatal("completed shell has no sources")
	}
	for _, ref := range bound.Sources {
		if ref.Channel == "lark" && ref.Account != "account-a" {
			t.Fatalf("legacy ref was not bound to account-a: %+v", bound.Sources)
		}
	}
	beforeB := snapshotItem(bound)
	second := canonicalIncoming("doc-other-account", key, "Other account title", 9,
		kbwire.SourceRef{Channel: "lark", Account: "account-b", Entry: "search"})
	res, err = e.IngestPushedItems(ctx, "connector-lark", []kbwire.Item{second})
	if err != nil {
		t.Fatal(err)
	}
	assertConflict(t, res, 0, key, itemConflictAccount, reasonAccountMismatch)
	afterB, _ := e.Store.Item(KindDoc, old.ID)
	if got := snapshotItem(afterB); !reflect.DeepEqual(got, beforeB) {
		t.Fatalf("account B changed the A-bound record:\nbefore %+v\nafter  %+v", beforeB, got)
	}
}

func TestLegacyShellRejectsSelfOriginClaimAndForeignMix(t *testing.T) {
	ctx := context.Background()
	const key = "feishu_doc:self-shell"
	t.Run("self origin", func(t *testing.T) {
		e := testEngine(t, nil)
		old := &Item{
			Kind: KindDoc, ID: "doc-self-shell", Source: "lark", CanonicalKey: key,
			Title: "Unscoped shell", Revision: 3,
			Sources: []kbwire.SourceRef{{Channel: "lark", Entry: "gateway"}},
		}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		before, _ := e.Store.Item(KindDoc, old.ID)
		beforeSnap := snapshotItem(before)
		incoming := canonicalIncoming("doc-self-write", key, "Self write", 8,
			kbwire.SourceRef{Channel: "lark", Account: "account-a", Entry: larkLiveKBEntry})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, key, itemConflictAccount, reasonSelfClaimShell)
		after, _ := e.Store.Item(KindDoc, old.ID)
		if got := snapshotItem(after); !reflect.DeepEqual(got, beforeSnap) {
			t.Fatalf("self-origin claim changed shell:\nbefore %+v\nafter  %+v", beforeSnap, got)
		}
	})

	t.Run("foreign channel already mixed", func(t *testing.T) {
		e := testEngine(t, nil)
		old := &Item{
			Kind: KindDoc, ID: "doc-mixed-shell", Source: "lark", CanonicalKey: key,
			Sources: []kbwire.SourceRef{
				{Channel: "lark", Entry: "gateway"},
				{Channel: larksyncwire.ConnectorID, Account: "account-personal", Entry: "message_link"},
			},
		}
		if err := e.Store.PutItem(old); err != nil {
			t.Fatal(err)
		}
		incoming := canonicalIncoming("doc-independent-lark", key, "Independent write", 9,
			kbwire.SourceRef{Channel: "lark", Account: "account-a", Entry: "search"})
		res, err := e.IngestPushedItems(ctx, "lark", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		assertConflict(t, res, 0, key, itemConflictSource, reasonCrossSource)
	})
}

func TestDocTitleLookupAccountBoundaries(t *testing.T) {
	e := testEngine(t, nil)
	tests := []struct {
		name       string
		source     string
		itemSource string
		refs       []kbwire.SourceRef
		want       string
		send       bool
	}{
		{
			name: "one independent account plus self write-back", source: "lark", itemSource: "lark",
			refs: []kbwire.SourceRef{
				{Channel: "lark", Account: "account-a", Entry: "search"},
				{Channel: "lark", Account: "account-a", Entry: larkLiveKBEntry},
			},
			want: "account-a", send: true,
		},
		{
			name: "self write-back only", source: "lark", itemSource: "lark",
			refs: []kbwire.SourceRef{{Channel: "lark", Account: "account-a", Entry: larkLiveKBEntry}},
		},
		{
			name: "mixed user sync channel", source: "lark", itemSource: "lark",
			refs: []kbwire.SourceRef{
				{Channel: "lark", Account: "account-a", Entry: "search"},
				{Channel: larksyncwire.ConnectorID, Account: "account-a", Entry: "drive"},
			},
		},
		{
			name: "two accounts", source: "lark", itemSource: "lark",
			refs: []kbwire.SourceRef{
				{Channel: "lark", Account: "account-a", Entry: "search"},
				{Channel: "lark", Account: "account-b", Entry: "wiki"},
			},
		},
		{
			name: "independent source without account", source: "lark", itemSource: "lark",
			refs: []kbwire.SourceRef{{Channel: "lark", Entry: "search"}},
		},
		{name: "legacy lark shell without refs", source: "lark", itemSource: "lark"},
		{
			name: "pure user sync", source: "lark", itemSource: "lark",
			refs: []kbwire.SourceRef{{Channel: larksyncwire.ConnectorID, Account: "account-a", Entry: "drive"}},
		},
		{name: "unrelated legacy connector", source: "example", itemSource: "example", send: true},
		{
			name: "unrelated connector with one account", source: "example", itemSource: "example",
			refs: []kbwire.SourceRef{{Channel: "example", Account: "account-x", Entry: "feed"}},
			want: "account-x", send: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			it := &Item{Source: tc.itemSource, Sources: tc.refs}
			got, send := e.docTitleLookupAccount(it, tc.source)
			if got != tc.want || send != tc.send {
				t.Fatalf("lookup = %q, %v; want %q, %v", got, send, tc.want, tc.send)
			}
		})
	}
}

type accountTitleSource struct {
	askedURLs     []string
	askedAccounts []string
}

func (s *accountTitleSource) Items(context.Context) ([]kbwire.Item, error) { return nil, nil }
func (s *accountTitleSource) DocTitle(_ context.Context, url string) string {
	s.askedURLs = append(s.askedURLs, url)
	s.askedAccounts = append(s.askedAccounts, "")
	return "Accountless title"
}
func (s *accountTitleSource) DocTitleForAccount(_ context.Context, url, account string) string {
	s.askedURLs = append(s.askedURLs, url)
	s.askedAccounts = append(s.askedAccounts, account)
	return "Resolved title"
}

func TestFillCollectDocTitlesForwardsOnlyUniqueIndependentAccount(t *testing.T) {
	e := testEngine(t, nil)
	refs := map[string][]kbwire.SourceRef{
		"https://docs.example.test/docx/eligible": {
			{Channel: "lark", Account: "account-a", Entry: "search"},
			{Channel: "lark", Account: "account-a", Entry: larkLiveKBEntry},
		},
		"https://docs.example.test/docx/self-only": {
			{Channel: "lark", Account: "account-a", Entry: larkLiveKBEntry},
		},
		"https://docs.example.test/docx/mixed": {
			{Channel: "lark", Account: "account-a", Entry: "search"},
			{Channel: larksyncwire.ConnectorID, Account: "account-a", Entry: "drive"},
		},
	}
	for id, itemURL := range []string{
		"https://docs.example.test/docx/eligible",
		"https://docs.example.test/docx/self-only",
		"https://docs.example.test/docx/mixed",
	} {
		docID := []string{"eligible", "self-only", "mixed"}[id]
		if err := e.Store.PutItem(&Item{
			Kind: KindDoc, ID: docID, Source: "lark", URL: itemURL, Sources: refs[itemURL],
		}); err != nil {
			t.Fatal(err)
		}
	}
	src := &accountTitleSource{}
	e.FillCollectDocTitles(context.Background(), src, "lark")
	if len(src.askedURLs) != 1 || src.askedURLs[0] != "https://docs.example.test/docx/eligible" ||
		len(src.askedAccounts) != 1 || src.askedAccounts[0] != "account-a" {
		t.Fatalf("lookups = %v / %v, want only eligible with account-a", src.askedURLs, src.askedAccounts)
	}
	for _, id := range []string{"self-only", "mixed"} {
		it, _ := e.Store.Item(KindDoc, id)
		if it.Title != "" {
			t.Fatalf("%s received a title without a legal account: %q", id, it.Title)
		}
	}
}

func TestItemConflictAckJSONExposesBothArrays(t *testing.T) {
	ack := kbwire.ItemsWriteAck{Written: 1, Skipped: 1}
	conflict := kbwire.ItemConflict{
		Index: 0, Key: "feishu_doc:token-shared", Code: itemConflictSource,
		Reason: reasonCrossSource, Permanent: true,
	}
	ack.Conflicts = []kbwire.ItemConflict{conflict}
	ack.Rejected = []kbwire.ItemConflict{conflict}
	raw, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"written", "updated", "skipped", "conflicts", "rejected"} {
		if _, ok := decoded[field]; !ok {
			t.Fatalf("ack JSON lacks %q: %s", field, raw)
		}
	}
	var entries []map[string]any
	if err := json.Unmarshal(decoded["rejected"], &entries); err != nil || len(entries) != 1 {
		t.Fatalf("rejected = %s, %v", decoded["rejected"], err)
	}
	for _, field := range []string{"index", "key", "code", "reason", "permanent"} {
		if _, ok := entries[0][field]; !ok {
			t.Fatalf("rejected entry lacks %q: %s", field, raw)
		}
	}
}
