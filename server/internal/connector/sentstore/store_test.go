package sentstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func connectTestDB(t testing.TB, opts ...db.OpenOption) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.AllSets, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func openSentStore(t testing.TB) (*Store, *db.DB, db.SQLHandle) {
	t.Helper()
	d := connectTestDB(t)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return NewFromDB(d), d, db.NewExecutor(d)
}

type sentStoreProvider struct{ s *Store }

func (p sentStoreProvider) SentStore() *Store { return p.s }

func TestStoreOf(t *testing.T) {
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

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(sentStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	h := db.NewExecutor(&db.DB{})
	if got := StoreOf(h); got == nil {
		t.Fatal("StoreOf(db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&h); got == nil {
		t.Fatal("StoreOf(*db.SQLHandle) = nil, want non-nil adapted *Store")
	}
}

func TestCacheAndResolve(t *testing.T) {
	var c Cache
	if got := c.For(nil); got != nil {
		t.Fatalf("Cache.For(nil) = %v, want nil", got)
	}
	rawDB := &db.DB{}
	first := c.For(rawDB)
	second := c.For(rawDB)
	s1, ok1 := first.(*Store)
	s2, ok2 := second.(*Store)
	if !ok1 || !ok2 || s1 == nil || s1 != s2 {
		t.Fatalf("Cache.For(*db.DB) did not preserve pointer identity: first=%p second=%p", s1, s2)
	}
	otherDB := &db.DB{}
	third := c.For(otherDB)
	s3, ok3 := third.(*Store)
	if !ok3 || s3 == nil || s3 == s1 {
		t.Fatalf("Cache.For(other *db.DB) returned same or nil store: first=%p third=%p", s1, s3)
	}
	// Custom fake is returned untouched.
	type fakeMarker struct{ n int }
	fake := &fakeMarker{n: 7}
	if got := c.For(fake); got != fake {
		t.Fatalf("Cache.For(fake) = %v, want original fake", got)
	}
	// Resolve adapts *db.DB to an interface implemented by *Store.
	type seqReader interface {
		CurrentSentAsUserSeq(context.Context) (int64, error)
	}
	if r, ok := Resolve[seqReader](rawDB); !ok || r == nil {
		t.Fatalf("Resolve[seqReader](*db.DB) = (%v, %v), want non-nil, true", r, ok)
	}
	if _, ok := Resolve[seqReader]("unrelated"); ok {
		t.Fatal("Resolve[seqReader](string) succeeded, want false")
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	validRow := SentAsUser{
		At:              now,
		Connector:       "lark",
		Action:          "message_send",
		Target:          json.RawMessage(`{"chat":"oc_1"}`),
		Text:            "hello",
		LetThrough:      json.RawMessage(`{"outcome":"pending"}`),
		OutboundEventID: "obe_00000000000000000000000000000001",
	}
	validEdge := OutboundTargetAlias{
		AccountScope:   "acct_1",
		Kind:           connectorwire.TargetKindGroup,
		Left:           OutboundTargetAliasEndpoint{Connector: "conn_a", Target: "chat_1"},
		Right:          OutboundTargetAliasEndpoint{Connector: "conn_b", Target: "chat_2"},
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	}
	validQuery := SendFactQuery{
		AccountScope: "acct_1",
		TargetKind:   connectorwire.TargetKindGroup,
		Targets:      []SendFactTargetFilter{{Connector: "conn_a", Target: "chat_1"}},
	}

	var nilStore *Store
	cases := []struct {
		name  string
		store *Store
	}{
		{name: "nil store", store: nilStore},
		{name: "zero store", store: &Store{}},
		{name: "nil executor", store: New(nil)},
		{name: "nil db", store: NewFromDB(nil)},
		{name: "detached db", store: NewFromDB(&db.DB{})},
		{name: "zero SQLHandle", store: New(db.SQLHandle{})},
		{name: "nil *SQLHandle", store: New((*db.SQLHandle)(nil))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := func(op string, err error) {
				t.Helper()
				if !errors.Is(err, db.ErrNilExecutor) {
					t.Errorf("%s: got err=%v, want db.ErrNilExecutor", op, err)
				}
			}
			_, err := tc.store.RecordSentAsUser(ctx, validRow)
			check("RecordSentAsUser", err)
			_, _, err = tc.store.RecordSentAsUserIntent(ctx, validRow)
			check("RecordSentAsUserIntent", err)
			check("SetSentAsUserOutcome", tc.store.SetSentAsUserOutcome(ctx, 1, "sent"))
			check("SetSentAsUserResult", tc.store.SetSentAsUserResult(ctx, 1, "sent", "ref_1"))
			check("SetSentAsUserSettlement", tc.store.SetSentAsUserSettlement(ctx, 1, "sent", "ref_1", "act", nil))
			_, _, err = tc.store.SetSentAsUserSettlementSeq(ctx, 1, "sent", "ref_1", "act", nil)
			check("SetSentAsUserSettlementSeq", err)
			_, _, err = tc.store.ReconcilePendingSentAsUser(ctx, 1, "inbox:1")
			check("ReconcilePendingSentAsUser", err)
			_, _, err = tc.store.SentAsUsers(ctx, 0, 10, "")
			check("SentAsUsers", err)
			_, err = tc.store.SentAsUsersForInteractions(ctx, []string{"ix_1"}, now)
			check("SentAsUsersForInteractions", err)
			_, err = tc.store.SentAsUsersForArchive(ctx, "lark", now.Add(-time.Hour), now)
			check("SentAsUsersForArchive", err)
			_, err = tc.store.HasSentAsUserMessage(ctx, "ref_1", now)
			check("HasSentAsUserMessage", err)
			_, err = tc.store.PruneSentAsUser(ctx, now)
			check("PruneSentAsUser", err)
			_, _, err = tc.store.SentAsUserByID(ctx, 1)
			check("SentAsUserByID", err)
			_, err = tc.store.MarkSentAsUserRecalled(ctx, 1, now)
			check("MarkSentAsUserRecalled", err)
			_, err = tc.store.PendingSentAsUsers(ctx, 10)
			check("PendingSentAsUsers", err)
			_, err = tc.store.PendingSentAsUsersAfter(ctx, 0, 10)
			check("PendingSentAsUsersAfter", err)
			_, err = tc.store.CurrentSentAsUserSeq(ctx)
			check("CurrentSentAsUserSeq", err)
			_, err = tc.store.QuerySendFacts(ctx, validQuery)
			check("QuerySendFacts", err)
			_, err = tc.store.SentAsUserWatermark(ctx, validQuery)
			check("SentAsUserWatermark", err)
			_, _, err = tc.store.UpsertOutboundTargetAlias(ctx, validEdge)
			check("UpsertOutboundTargetAlias", err)
			_, err = tc.store.ExpandOutboundTargetAliases(ctx, "acct_1", connectorwire.TargetKindGroup, "conn_a", "chat_1", "")
			check("ExpandOutboundTargetAliases", err)
			_, err = tc.store.ExpandOutboundTargetAliasesForDefaultAccount(ctx, connectorwire.TargetKindGroup, "conn_a", "chat_1", "")
			check("ExpandOutboundTargetAliasesForDefaultAccount", err)
			_, err = tc.store.ListOutboundTargetAliases(ctx, "acct_1", connectorwire.TargetKindGroup, "conn_a", "chat_1", "")
			check("ListOutboundTargetAliases", err)
		})
	}
}
