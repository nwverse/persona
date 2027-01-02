package syncstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openSyncDB(t testing.TB) (*db.DB, db.SQLHandle, *Store) {
	t.Helper()
	rawURL := os.Getenv(dbtest.Env)
	if rawURL == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), rawURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	h := db.NewExecutor(d)
	clearTables := func() {
		if _, err := h.Exec(context.Background(), `TRUNCATE capability_owners, lark_sync_cursors, lark_sync_index, lark_sync_outbox RESTART IDENTITY`); err != nil {
			t.Error(err)
		}
	}
	clearTables()
	t.Cleanup(clearTables)
	return d, h, NewFromDB(d)
}

func larkRef(binding, entry string) larksyncwire.SourceRef {
	return larksyncwire.SourceRef{Channel: larksyncwire.ConnectorID, Binding: binding, Account: "feishu:t:" + binding, Entry: entry,
		SeenAt: time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)}
}

type syncStoreProvider struct{ s *Store }

func (p syncStoreProvider) SyncStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct{ *db.DB }

type customSyncReader struct {
	called bool
}

func (c *customSyncReader) LarkSyncTenure(context.Context) (capabilitywire.Tenure, error) {
	c.called = true
	return capabilitywire.FirstTenure(), nil
}

func TestStoreOfAndResolve(t *testing.T) {
	if got := StoreOf(nil); got != nil {
		t.Fatalf("StoreOf(nil) = %v, want nil", got)
	}
	var nilStore *Store
	if got := StoreOf(nilStore); got != nil {
		t.Fatalf("StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	var nilDB *db.DB
	if got := StoreOf(nilDB); got != nil {
		t.Fatalf("StoreOf((*db.DB)(nil)) = %v, want nil", got)
	}
	var nilHandle *db.SQLHandle
	if got := StoreOf(nilHandle); got != nil {
		t.Fatalf("StoreOf((*db.SQLHandle)(nil)) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}
	if got := StoreOf(&embeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(embedded nil *db.DB) = %v, want nil", got)
	}
	var nilWrapper *embeddedDBWrapper
	if got := StoreOf(nilWrapper); got != nil {
		t.Fatalf("StoreOf(nil *embeddedDBWrapper) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(syncStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(&embeddedDBWrapper{&db.DB{}}) = nil, want non-nil adapted *Store")
	}
	h := db.NewExecutor(&db.DB{})
	if got := StoreOf(h); got == nil {
		t.Fatal("StoreOf(db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&h); got == nil {
		t.Fatal("StoreOf(*db.SQLHandle) = nil, want non-nil adapted *Store")
	}

	type tenureReader interface {
		LarkSyncTenure(context.Context) (capabilitywire.Tenure, error)
	}
	if _, ok := Resolve[tenureReader](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[tenureReader]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[tenureReader]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[tenureReader]((*customSyncReader)(nil)); ok {
		t.Fatal("Resolve((*customSyncReader)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[tenureReader]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}
	custom := &customSyncReader{}
	if got, ok := Resolve[tenureReader](custom); !ok || got != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", got, ok, custom)
	}
	if _, err := custom.LarkSyncTenure(context.Background()); err != nil || !custom.called {
		t.Fatalf("custom reader call failed: called=%v err=%v", custom.called, err)
	}
	if got, ok := Resolve[larksyncwire.Store](&db.DB{}); !ok || got == nil {
		t.Fatalf("Resolve[larksyncwire.Store](&db.DB{}) = (%v, %v), want (non-nil, true)", got, ok)
	}
	if got, ok := Resolve[larksyncwire.SwitchStore](&db.DB{}); !ok || got == nil {
		t.Fatalf("Resolve[larksyncwire.SwitchStore](&db.DB{}) = (%v, %v), want (non-nil, true)", got, ok)
	}
	if got, ok := Resolve[larksyncwire.Store](&embeddedDBWrapper{DB: &db.DB{}}); !ok || got == nil {
		t.Fatalf("Resolve[larksyncwire.Store](embedded) = (%v, %v), want (non-nil, true)", got, ok)
	}
}

func TestNilAndDetachedStoresFailClosed(t *testing.T) {
	ctx := context.Background()
	first := capabilitywire.FirstTenure()
	var nilHandle *db.SQLHandle
	cases := []struct {
		name  string
		store *Store
	}{
		{"nil store", nil},
		{"zero store", &Store{}},
		{"nil executor", New(nil)},
		{"nil *SQLHandle", New(nilHandle)},
		{"zero SQLHandle", New(db.SQLHandle{})},
		{"nil *db.DB", NewFromDB(nil)},
		{"detached &db.DB{}", NewFromDB(&db.DB{})},
		{"detached New(NewExecutor(&db.DB{}))", New(db.NewExecutor(&db.DB{}))},
		{"detached StoreOf(&db.DB{})", StoreOf(&db.DB{})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.store
			if _, err := s.LarkSyncTenure(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LarkSyncTenure: err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.LarkSyncCursors(ctx, "b1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LarkSyncCursors: err = %v, want ErrNilExecutor", err)
			}
			if err := s.DeleteLarkSyncCursors(ctx, first, "b1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DeleteLarkSyncCursors(builtin): err = %v, want ErrNilExecutor", err)
			}
			if err := s.DeleteLarkSyncCursors(ctx, capabilitywire.Tenure{Owner: capabilitywire.OwnerExtension, Generation: 2}, "b1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DeleteLarkSyncCursors(extension): err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.LarkSyncIndex(ctx, nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LarkSyncIndex(empty): err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.LarkSyncIndex(ctx, []string{"feishu_doc:1"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LarkSyncIndex(non-empty): err = %v, want ErrNilExecutor", err)
			}
			if err := s.CommitLarkSyncRun(ctx, first, "b1", nil, nil, nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("CommitLarkSyncRun: err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.LarkSyncOutboxAfter(ctx, OutboxDoc, 0, 10); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LarkSyncOutboxAfter: err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.LarkSyncDocsSince(ctx, time.Now()); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LarkSyncDocsSince: err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.PruneLarkSyncOutbox(ctx, first, time.Now()); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PruneLarkSyncOutbox: err = %v, want ErrNilExecutor", err)
			}
			if err := s.ReadLarkSync(ctx, &kept{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ReadLarkSync: err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.HandOverLarkSync(ctx, first, "", &kept{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("HandOverLarkSync(empty successor): err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.HandOverLarkSync(ctx, first, "example", &kept{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("HandOverLarkSync: err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.TakeBackLarkSync(ctx, first, (&kept{}).replay, &kept{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("TakeBackLarkSync: err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestSanitizeJSONB(t *testing.T) {
	t.Run("clean payload returns unchanged fast path", func(t *testing.T) {
		in := []byte(`{"ok":true,"nested":{"msg":"hello world","arr":["a","b"]}}`)
		got, err := sanitizeJSONB("test.clean", in)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(got) != string(in) {
			t.Fatalf("got %s, want %s", got, in)
		}
	})

	t.Run("strips NUL escapes from string values including nested and arrays", func(t *testing.T) {
		type payload struct {
			Msg   string   `json:"msg"`
			Items []string `json:"items"`
		}
		got, err := marshalJSONB("test.values", payload{
			Msg:   "before\x00after\x00",
			Items: []string{"\x00lead", "mid\x00dle", "clean"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var out payload
		if err := json.Unmarshal(got, &out); err != nil {
			t.Fatalf("unmarshal sanitized JSON: %v (raw=%s)", err, got)
		}
		if out.Msg != "beforeafter" {
			t.Fatalf("Msg = %q, want %q", out.Msg, "beforeafter")
		}
		if len(out.Items) != 3 || out.Items[0] != "lead" || out.Items[1] != "middle" || out.Items[2] != "clean" {
			t.Fatalf("Items = %#v", out.Items)
		}
	})

	t.Run("preserves literal backslash-u0000 and handles odd backslash parity", func(t *testing.T) {
		type payload struct {
			Literal string `json:"literal"`
			Odd     string `json:"odd"`
			Even    string `json:"even"`
		}
		got, err := marshalJSONB("test.backslashes", payload{
			Literal: `\u0000`,
			Odd:     "\\\x00tail",
			Even:    `\\u0000`,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var out payload
		if err := json.Unmarshal(got, &out); err != nil {
			t.Fatalf("unmarshal: %v (raw=%s)", err, got)
		}
		if out.Literal != `\u0000` {
			t.Fatalf("Literal = %q, want %q", out.Literal, `\u0000`)
		}
		if out.Odd != `\tail` {
			t.Fatalf("Odd = %q, want %q", out.Odd, `\tail`)
		}
		if out.Even != `\\u0000` {
			t.Fatalf("Even = %q, want %q", out.Even, `\\u0000`)
		}
	})

	t.Run("strips raw 0x00 and uppercase U0000 in raw JSON values", func(t *testing.T) {
		raw := []byte("{\"msg\":\"a\x00b\\U0000c\",\"arr\":[\"x\\u0000y\"]}")
		got, err := sanitizeJSONB("test.raw", raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(got, &out); err != nil {
			t.Fatalf("unmarshal: %v (raw=%s)", err, got)
		}
		if out["msg"] != "abc" {
			t.Fatalf("msg = %#v, want abc", out["msg"])
		}
	})

	t.Run("rejects NUL in JSON object keys", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			val  any
		}{
			{"top-level map key", map[string]int{"m1\x00s1": 1}},
			{"nested map key", map[string]any{"entries": map[string]string{"a\x00b": "ok"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := marshalJSONB("test.key", tc.val); !errors.Is(err, db.ErrSettingJSONBNULKey) {
					t.Fatalf("err = %v, want db.ErrSettingJSONBNULKey", err)
				}
			})
		}
	})
}

// A run is committed at once: cursors upserted (others kept), index records merged, outbox rows appended; a commit
// that fails part way leaves all three as they were.
func TestLarkSyncCommitIsAtomic(t *testing.T) {
	_, _, s := openSyncDB(t)
	ctx := context.Background()
	doc := larksyncwire.KeyDoc + "dox1"
	if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", map[string]string{"drive": "10", "im:oc_1": "100"},
		[]larksyncwire.IndexRecord{{Key: doc, Kind: "doc", Revision: 2, BodyHash: "h2", Sources: []larksyncwire.SourceRef{larkRef("b1", "drive")}}},
		[]OutboxRow{{Kind: OutboxChat, CanonicalKey: "chat:oc_1", Payload: larksyncwire.OutboxPayload(`{"chat":{"id":"oc_1"}}`)},
			{Kind: OutboxDoc, CanonicalKey: doc, Payload: larksyncwire.OutboxPayload(`{"id":"dox1","revision":2}`)}}); err != nil {
		t.Fatal(err)
	}
	// A bad row in the middle: nothing of this commit stays.
	err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", map[string]string{"drive": "20", "wiki:s": "5"},
		[]larksyncwire.IndexRecord{{Key: doc, Kind: "doc", Revision: 9, BodyHash: "h9"}},
		[]OutboxRow{{Kind: OutboxDoc, CanonicalKey: doc, Payload: larksyncwire.OutboxPayload(`{"revision":9}`)}, {Kind: "other", Payload: larksyncwire.OutboxPayload(`{}`)}})
	if err == nil {
		t.Fatal("a bad outbox row was committed")
	}
	cur, err := s.LarkSyncCursors(ctx, "b1")
	if err != nil || len(cur) != 2 || cur["drive"] != "10" || cur["im:oc_1"] != "100" {
		t.Fatalf("cursors: %v %v", cur, err)
	}
	idx, err := s.LarkSyncIndex(ctx, []string{doc, "absent"})
	if err != nil || len(idx) != 1 || idx[doc].Revision != 2 || idx[doc].BodyHash != "h2" || len(idx[doc].Sources) != 1 {
		t.Fatalf("index: %+v %v", idx, err)
	}
	rows, err := s.LarkSyncOutboxAfter(ctx, OutboxDoc, 0, 10)
	if err != nil || len(rows) != 1 || string(rows[0].Payload) != `{"id": "dox1", "revision": 2}` {
		t.Fatalf("outbox: %+v %v", rows, err)
	}

	// The next commit moves only the cursors it names.
	if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", map[string]string{"drive": "30"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.LarkSyncCursors(ctx, "b1"); len(cur) != 2 || cur["drive"] != "30" || cur["im:oc_1"] != "100" {
		t.Fatalf("cursors: %v", cur)
	}
	if other, _ := s.LarkSyncCursors(ctx, "b2"); len(other) != 0 {
		t.Fatalf("b2's cursors: %v", other)
	}
	if err := s.DeleteLarkSyncCursors(ctx, capabilitywire.FirstTenure(), "b1"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.LarkSyncCursors(ctx, "b1"); len(cur) != 0 {
		t.Fatalf("deleted cursors: %v", cur)
	}
}

// Lark content with U+0000 in it (a message's text, a document's body or title) is what jsonb refuses with SQLSTATE
// 22P05, which used to fail the whole run's commit and leave its cursors where they were, so every retry failed on the
// same content. It is stored without the NULs, the cursors move, and the next run's commit moves them on. Malformed
// UTF-8 and lone surrogates never get this far: encoding/json writes them as U+FFFD.
func TestLarkSyncCommitStoresContentWithNUL(t *testing.T) {
	_, h, s := openSyncDB(t)
	ctx := context.Background()
	// The payloads as the run builds them (larksync's outboxRows): JSON of a chat batch and of a knowledge item.
	chatPayload := func(id, text string) larksyncwire.OutboxPayload {
		t.Helper()
		raw, err := json.Marshal(connectorwire.ChatBatch{Chat: kbwire.SourceChat{ID: "oc_1", Name: "team\x00chat", Kind: "group"},
			Messages: []kbwire.SourceMessage{{ID: id, SenderID: "ou_1", SenderName: "A\x00", Type: "TEXT", Text: text}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	chat := chatPayload("om_1", "before\x00after")
	doc := larksyncwire.KeyDoc + "dox1"
	item, err := json.Marshal(kbwire.Item{Kind: "docs", Source: larksyncwire.ConnectorID, ID: "dox1", Title: "plan\x00",
		CanonicalKey: doc, Revision: 1, BodyHash: "h1", Content: "# plan\n\x00line one\x00"})
	if err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	for _, raw := range [][]byte{chat, item} {
		if _, err := h.Exec(ctx, `SELECT $1::jsonb`, raw); !errors.As(err, &pgErr) || pgErr.Code != "22P05" {
			t.Fatalf("PostgreSQL took %s as jsonb (%v): the test no longer reproduces SQLSTATE 22P05", raw, err)
		}
	}

	if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", map[string]string{"im:oc_1": "100", "drive": "10"},
		[]larksyncwire.IndexRecord{{Key: doc, Kind: "doc", Revision: 1, BodyHash: "h1",
			Sources: []larksyncwire.SourceRef{larkRef("b1", "drive\x00")}}},
		[]OutboxRow{{Kind: OutboxChat, CanonicalKey: "chat:oc_1", Payload: chat}, {Kind: OutboxDoc, CanonicalKey: doc, Payload: item}}); err != nil {
		t.Fatalf("commit with NULs in the content: %v", err)
	}
	if cur, err := s.LarkSyncCursors(ctx, "b1"); err != nil || len(cur) != 2 || cur["im:oc_1"] != "100" || cur["drive"] != "10" {
		t.Fatalf("cursors: %v %v", cur, err)
	}
	chats, err := s.LarkSyncOutboxAfter(ctx, OutboxChat, 0, 10)
	if err != nil || len(chats) != 1 {
		t.Fatalf("chat rows: %+v %v", chats, err)
	}
	var batch connectorwire.ChatBatch
	if err := json.Unmarshal(chats[0].Payload, &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Chat.Name != "teamchat" || len(batch.Messages) != 1 || batch.Messages[0].Text != "beforeafter" || batch.Messages[0].SenderName != "A" {
		t.Fatalf("chat batch: %+v", batch)
	}
	docs, err := s.LarkSyncOutboxAfter(ctx, OutboxDoc, 0, 10)
	if err != nil || len(docs) != 1 {
		t.Fatalf("doc rows: %+v %v", docs, err)
	}
	var got kbwire.Item
	if err := json.Unmarshal(docs[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "plan" || got.Content != "# plan\nline one" || got.CanonicalKey != doc || got.Revision != 1 {
		t.Fatalf("document: %+v", got)
	}
	if idx, err := s.LarkSyncIndex(ctx, []string{doc}); err != nil || len(idx[doc].Sources) != 1 || idx[doc].Sources[0].Entry != "drive" {
		t.Fatalf("index: %+v %v", idx, err)
	}

	// The next run goes on from there, a NUL again among malformed UTF-8 and a lone surrogate (as WTF-8 bytes).
	if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", map[string]string{"im:oc_1": "200"}, nil,
		[]OutboxRow{{Kind: OutboxChat, CanonicalKey: "chat:oc_1", Payload: chatPayload("om_2", "x\x00 bad \xff byte, lone \xed\xa0\x80")}}); err != nil {
		t.Fatalf("next commit: %v", err)
	}
	if cur, err := s.LarkSyncCursors(ctx, "b1"); err != nil || cur["im:oc_1"] != "200" || cur["drive"] != "10" {
		t.Fatalf("cursors after the next run: %v %v", cur, err)
	}
	chats, err = s.LarkSyncOutboxAfter(ctx, OutboxChat, chats[0].Seq, 10)
	if err != nil || len(chats) != 1 {
		t.Fatalf("next chat rows: %+v %v", chats, err)
	}
	batch = connectorwire.ChatBatch{}
	if err := json.Unmarshal(chats[0].Payload, &batch); err != nil {
		t.Fatal(err)
	}
	if want := "x bad � byte, lone ���"; len(batch.Messages) != 1 || batch.Messages[0].Text != want {
		t.Fatalf("next chat batch: %+v, want text %q", batch, want)
	}
}

// Two bindings committing the same content in either order (and at once) end with the newest revision and both
// sources: the revision only moves forward.
func TestLarkSyncIndexMergesAcrossBindings(t *testing.T) {
	_, _, s := openSyncDB(t)
	ctx := context.Background()
	doc := larksyncwire.KeyDoc + "dox1"
	if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", nil, []larksyncwire.IndexRecord{{Key: doc, Kind: "doc", Revision: 5, BodyHash: "h5",
		Sources: []larksyncwire.SourceRef{larkRef("b1", "drive")}}}, nil); err != nil {
		t.Fatal(err)
	}
	// An older revision arrives late through another binding: only its source is added.
	if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b2", nil, []larksyncwire.IndexRecord{{Key: doc, Kind: "doc", Revision: 3, BodyHash: "h3",
		Sources: []larksyncwire.SourceRef{larkRef("b2", "wiki")}}}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := s.LarkSyncIndex(ctx, []string{doc})
	if r := got[doc]; r.Revision != 5 || r.BodyHash != "h5" || len(r.Sources) != 2 || r.Sources[1].Binding != "b2" || r.Updated.IsZero() {
		t.Fatalf("stale: %+v", r)
	}
	// Concurrent commits of newer revisions and the same source again.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			binding := []string{"b1", "b2", "b3", "b4"}[i%4]
			errs <- s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), binding, map[string]string{"drive": "x"}, []larksyncwire.IndexRecord{{Key: doc, Kind: "doc",
				Revision: int64(6 + i), BodyHash: "h", Sources: []larksyncwire.SourceRef{larkRef(binding, "drive")}}}, nil)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, _ = s.LarkSyncIndex(ctx, []string{doc})
	if r := got[doc]; r.Revision != 13 || len(r.Sources) != 5 {
		t.Fatalf("concurrent: %+v", r)
	}
	// The same revision with another body counts as newer (a platform that does not bump the revision).
	if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", nil, []larksyncwire.IndexRecord{{Key: doc, Revision: 13, BodyHash: "other"}}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = s.LarkSyncIndex(ctx, []string{doc})
	if r := got[doc]; r.BodyHash != "other" || r.Kind != "doc" || len(r.Sources) != 5 {
		t.Fatalf("same revision, new body: %+v", r)
	}
}

// Two bindings adding the same new key at once both keep their source, and the newest revision stays, whichever commits
// first. The second commit starts while the first one's row is not visible yet, so it finds no row to lock.
func TestLarkSyncIndexMergesConcurrentNewKeys(t *testing.T) {
	doc := larksyncwire.KeyDoc + "dox1"
	rec := func(binding string, revision int64) []larksyncwire.IndexRecord {
		return []larksyncwire.IndexRecord{{Key: doc, Kind: "doc", Revision: revision, BodyHash: "h-" + binding,
			Sources: []larksyncwire.SourceRef{larkRef(binding, "drive")}}}
	}
	for _, c := range []struct {
		name          string
		first, second int64
		hash          string
	}{{"newer second", 3, 5, "h-b2"}, {"older second", 5, 3, "h-b1"}} {
		t.Run(c.name, func(t *testing.T) {
			_, h, s := openSyncDB(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			firstReady := make(chan struct{})
			releaseFirst := make(chan struct{})
			firstDone := make(chan error, 1)
			go func() {
				firstDone <- h.Transaction(ctx, func(tx pgx.Tx) error {
					if err := mergeLarkSyncIndex(ctx, tx, rec("b1", c.first)); err != nil {
						close(firstReady)
						return err
					}
					close(firstReady)
					<-releaseFirst
					return nil
				})
			}()
			<-firstReady
			secondPID := make(chan int, 1)
			secondDone := make(chan error, 1)
			go func() {
				secondDone <- h.Transaction(ctx, func(tx pgx.Tx) error {
					var pid int
					if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
						return err
					}
					secondPID <- pid
					return mergeLarkSyncIndex(ctx, tx, rec("b2", c.second))
				})
			}()
			var pid int
			select {
			case pid = <-secondPID:
			case err := <-secondDone:
				close(releaseFirst)
				t.Fatalf("second tx exited early: %v", err)
			}
			for waiting := false; !waiting; {
				select {
				case err := <-secondDone:
					close(releaseFirst)
					t.Fatalf("the second commit did not wait for the first: %v", err)
				case <-time.After(5 * time.Millisecond):
				}
				if err := h.QueryRow(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waiting); err != nil {
					close(releaseFirst)
					t.Fatal(err)
				}
			}
			close(releaseFirst)
			if err := <-firstDone; err != nil {
				t.Fatal(err)
			}
			if err := <-secondDone; err != nil {
				t.Fatal(err)
			}
			got, err := s.LarkSyncIndex(ctx, []string{doc})
			if err != nil {
				t.Fatal(err)
			}
			r := got[doc]
			if len(r.Sources) != 2 || r.Sources[0].Binding != "b1" || r.Sources[1].Binding != "b2" {
				t.Errorf("sources: %+v, want b1 and b2", r.Sources)
			}
			if r.Revision != 5 || r.BodyHash != c.hash || r.Kind != "doc" {
				t.Errorf("record: %+v, want revision 5 with body %s", r, c.hash)
			}
		})
	}
}

// Commits whose keys overlap, some stored before and some new to all of them, finish without a deadlock and keep every
// source. The transactions are open before they start together, so they do meet.
func TestLarkSyncIndexOverlappingCommits(t *testing.T) {
	_, h, s := openSyncDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const rounds, keys, writers = 5, 300, 4
	for round := range rounds {
		key := func(i int) string { return fmt.Sprintf("%sdox%d-%03d", larksyncwire.KeyDoc, round, i) }
		recs := func(binding string, step int) []larksyncwire.IndexRecord {
			var out []larksyncwire.IndexRecord
			for i := 0; i < keys; i += step {
				out = append(out, larksyncwire.IndexRecord{Key: key(i), Kind: "doc", Revision: 1, BodyHash: "h",
					Sources: []larksyncwire.SourceRef{larkRef(binding, "drive")}})
			}
			return out
		}
		if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b0", nil, recs("b0", 3), nil); err != nil {
			t.Fatal(err)
		}
		ready, start, errs := make(chan struct{}, writers), make(chan struct{}), make(chan error, writers)
		for w := range writers {
			go func() {
				errs <- h.Transaction(ctx, func(tx pgx.Tx) error {
					ready <- struct{}{}
					<-start
					return mergeLarkSyncIndex(ctx, tx, recs(fmt.Sprintf("b%d", w+1), 1))
				})
			}()
		}
		for range writers {
			<-ready
		}
		close(start)
		for range writers {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		all := make([]string, keys)
		for i := range all {
			all[i] = key(i)
		}
		got, err := s.LarkSyncIndex(ctx, all)
		if err != nil {
			t.Fatal(err)
		}
		for i, k := range all {
			want := writers
			if i%3 == 0 {
				want++
			}
			if len(got[k].Sources) != want {
				t.Fatalf("round %d: %s has %d sources, want %d", round, k, len(got[k].Sources), want)
			}
		}
	}
}

// The connector reads the chat batches by sequence and the newest row of each document since a time; old rows are
// pruned.
func TestLarkSyncOutboxReads(t *testing.T) {
	_, _, s := openSyncDB(t)
	ctx := context.Background()
	for i, row := range []OutboxRow{
		{Kind: OutboxChat, CanonicalKey: "chat:oc_1", Payload: larksyncwire.OutboxPayload(`{"n":1}`)},
		{Kind: OutboxDoc, CanonicalKey: "feishu_doc:a", Payload: larksyncwire.OutboxPayload(`{"rev":1}`)},
		{Kind: OutboxChat, CanonicalKey: "chat:oc_2", Payload: larksyncwire.OutboxPayload(`{"n":2}`)},
		{Kind: OutboxDoc, CanonicalKey: "feishu_doc:a", Payload: larksyncwire.OutboxPayload(`{"rev":2}`)},
		{Kind: OutboxDoc, CanonicalKey: "feishu_doc:b", Payload: larksyncwire.OutboxPayload(`{"rev":1}`)},
		{Kind: OutboxChat, CanonicalKey: "chat:oc_1", Payload: larksyncwire.OutboxPayload(`{"n":3}`)},
	} {
		if err := s.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), "b1", map[string]string{"r": string(rune('0' + i))}, nil, []OutboxRow{row}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.LarkSyncOutboxAfter(ctx, OutboxChat, 0, 2)
	if err != nil || len(page) != 2 || string(page[0].Payload) != `{"n": 1}` || string(page[1].Payload) != `{"n": 2}` || page[0].Seq >= page[1].Seq {
		t.Fatalf("page 1: %+v %v", page, err)
	}
	page, err = s.LarkSyncOutboxAfter(ctx, OutboxChat, page[1].Seq, 2)
	if err != nil || len(page) != 1 || string(page[0].Payload) != `{"n": 3}` || page[0].CreatedAt.IsZero() {
		t.Fatalf("page 2: %+v %v", page, err)
	}
	docs, err := s.LarkSyncDocsSince(ctx, time.Now().Add(-time.Hour))
	if err != nil || len(docs) != 2 || docs[0].CanonicalKey != "feishu_doc:a" || string(docs[0].Payload) != `{"rev": 2}` || docs[1].CanonicalKey != "feishu_doc:b" {
		t.Fatalf("docs: %+v %v", docs, err)
	}
	if docs, _ := s.LarkSyncDocsSince(ctx, time.Now().Add(time.Hour)); len(docs) != 0 {
		t.Fatalf("docs from the future: %+v", docs)
	}
	if n, err := s.PruneLarkSyncOutbox(ctx, capabilitywire.FirstTenure(), time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("prune nothing: %d %v", n, err)
	}
	if n, err := s.PruneLarkSyncOutbox(ctx, capabilitywire.FirstTenure(), time.Now().Add(time.Hour)); err != nil || n != 6 {
		t.Fatalf("prune all: %d %v", n, err)
	}
	if page, _ := s.LarkSyncOutboxAfter(ctx, OutboxChat, 0, 10); len(page) != 0 {
		t.Fatalf("after prune: %+v", page)
	}
}
