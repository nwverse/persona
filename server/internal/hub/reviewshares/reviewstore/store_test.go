package reviewstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openStore(t testing.TB) *Store {
	t.Helper()
	rawURL := os.Getenv(dbtest.Env)
	if rawURL == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), rawURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	h := db.NewExecutor(d)
	if _, err := h.Exec(t.Context(), `TRUNCATE review_snapshots, review_reviewer_identities CASCADE`); err != nil {
		t.Fatal(err)
	}
	return NewFromDB(d)
}

type reviewStoreProvider struct{ s *Store }

func (p reviewStoreProvider) ReviewStoreHandle() *Store { return p.s }

type customReviewReader struct {
	called bool
}

func (c *customReviewReader) ReviewSnapshotByTokenHash(_ context.Context, _ string) (*ReviewSnapshot, error) {
	c.called = true
	return &ReviewSnapshot{ID: "custom"}, nil
}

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
	if got := StoreOf(reviewStoreProvider{s: s}); got != s {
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

func TestResolve(t *testing.T) {
	type reader interface {
		ReviewSnapshotByTokenHash(context.Context, string) (*ReviewSnapshot, error)
	}
	if _, ok := Resolve[reader](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}
	// Custom fake is returned directly without wrapping.
	custom := &customReviewReader{}
	gotCustom, ok := Resolve[reader](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	// Raw *db.DB adapts through StoreOf and fails closed with ErrNilExecutor on detached DB.
	gotDB, ok := Resolve[reader](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.ReviewSnapshotByTokenHash(context.Background(), "tok"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB ReviewSnapshotByTokenHash err = %v, want db.ErrNilExecutor", err)
	}
	// db.SQLHandle adapts through StoreOf too.
	gotHandle, ok := Resolve[reader](db.NewExecutor(&db.DB{}))
	if !ok || gotHandle == nil {
		t.Fatalf("Resolve(db.SQLHandle) = (%v, %v), want adapted *Store", gotHandle, ok)
	}
	if _, err := gotHandle.ReviewSnapshotByTokenHash(context.Background(), "tok"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached SQLHandle ReviewSnapshotByTokenHash err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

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
			_, err := tc.store.CreateReviewSnapshot(ctx, ReviewSnapshot{ID: "snap-1"}, nil)
			check("CreateReviewSnapshot", err)
			_, err = tc.store.ListReviewSnapshots(ctx, "", "")
			check("ListReviewSnapshots", err)
			_, err = tc.store.ListReviewSnapshotsScoped(ctx, "", "", ReviewSnapshotListScope{})
			check("ListReviewSnapshotsScoped", err)
			_, _, _, err = tc.store.ReviewSnapshotByID(ctx, "snap-1")
			check("ReviewSnapshotByID", err)
			_, err = tc.store.ReviewSnapshotByTokenHash(ctx, "hash")
			check("ReviewSnapshotByTokenHash", err)
			_, err = tc.store.UpdateReviewSnapshot(ctx, "snap-1", ReviewSnapshotUpdate{})
			check("UpdateReviewSnapshot", err)
			_, err = tc.store.RevokeReviewSnapshot(ctx, "snap-1")
			check("RevokeReviewSnapshot", err)
			_, err = tc.store.ReviewSnapshotAssetsMeta(ctx, "snap-1")
			check("ReviewSnapshotAssetsMeta", err)
			_, err = tc.store.ReviewSnapshotAsset(ctx, "snap-1", "asset-1")
			check("ReviewSnapshotAsset", err)
			_, err = tc.store.ReviewReviewerByCookieHash(ctx, "cookie")
			check("ReviewReviewerByCookieHash", err)
			_, err = tc.store.CreateReviewReviewer(ctx, "revr-1", "cookie")
			check("CreateReviewReviewer", err)
			_, err = tc.store.UpdateReviewReviewerName(ctx, "snap-1", "revr-1", "Alice")
			check("UpdateReviewReviewerName", err)
			_, err = tc.store.IsReviewUnlocked(ctx, "snap-1", "revr-1", 1)
			check("IsReviewUnlocked", err)
			check("RecordReviewUnlock", tc.store.RecordReviewUnlock(ctx, "snap-1", "revr-1", 1, ""))
			_, err = tc.store.ReviewComments(ctx, "snap-1", "")
			check("ReviewComments", err)
			_, err = tc.store.CreateReviewComment(ctx, ReviewComment{ID: "c-1", SnapshotID: "snap-1"})
			check("CreateReviewComment", err)
			_, _, err = tc.store.UpdateReviewCommentResolution(ctx, "snap-1", "c-1", ReviewCommentResolutionUpdate{EventID: "ev-1"})
			check("UpdateReviewCommentResolution", err)
			_, err = tc.store.ReviewCommentEvents(ctx, "snap-1")
			check("ReviewCommentEvents", err)
			_, err = tc.store.CreateReviewInvite(ctx, ReviewSnapshotInvite{ID: "inv-1", SnapshotID: "snap-1"})
			check("CreateReviewInvite", err)
			_, err = tc.store.ListReviewInvites(ctx, "snap-1")
			check("ListReviewInvites", err)
			_, err = tc.store.ReviewInviteByID(ctx, "snap-1", "inv-1")
			check("ReviewInviteByID", err)
			_, err = tc.store.RevokeReviewInvite(ctx, "snap-1", "inv-1")
			check("RevokeReviewInvite", err)
			check("MarkReviewInviteUsed", tc.store.MarkReviewInviteUsed(ctx, "inv-1", now))
			_, err = tc.store.PendingReviewCommentDigests(ctx, now, 10)
			check("PendingReviewCommentDigests", err)
			_, err = tc.store.MarkReviewSnapshotSeen(ctx, "snap-1", now)
			check("MarkReviewSnapshotSeen", err)
			check("MarkReviewCommentsDigested", tc.store.MarkReviewCommentsDigested(ctx, []string{"c-1"}, now))
		})
	}
}

func TestReviewSnapshotStructsOmitSecretsFromJSON(t *testing.T) {
	now := time.Now().UTC()
	snap := ReviewSnapshot{
		ID:           "rev-1",
		TokenHash:    strings.Repeat("a", 64),
		TokenPreview: "abcd…wxyz",
		Title:        "Doc",
		PasscodeHash: "$argon2id$secret",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, strings.Repeat("a", 64)) || strings.Contains(s, "$argon2id$secret") {
		t.Fatalf("ReviewSnapshot leaked secret fields in JSON: %s", s)
	}

	comment := ReviewComment{
		ID:         "c-1",
		SnapshotID: "rev-1",
		ReviewerID: "r-1",
		SectionKey: "sec-1",
		AuthorName: "Alice",
		Body:       "Looks good",
		IPHash:     strings.Repeat("b", 64),
		CreatedAt:  now,
	}
	cb, err := json.Marshal(comment)
	if err != nil {
		t.Fatal(err)
	}
	cs := string(cb)
	if strings.Contains(cs, strings.Repeat("b", 64)) || strings.Contains(cs, "r-1") || strings.Contains(cs, "rev-1") {
		t.Fatalf("ReviewComment leaked private fields in JSON: %s", cs)
	}
	for _, omitted := range []string{"quote_text", "quote_prefix", "quote_suffix", "quote_start", "quote_end", "invite_id", "invite_label"} {
		if strings.Contains(cs, omitted) {
			t.Fatalf("expected %s to be omitted when empty/nil, got %s", omitted, cs)
		}
	}

	qStart, qEnd := 0, 12
	quoted := ReviewComment{
		ID:          "c-2",
		SnapshotID:  "rev-1",
		ReviewerID:  "r-1",
		SectionKey:  "sec-1",
		AuthorName:  "Alice",
		QuoteText:   "hello world",
		QuotePrefix: "before ",
		QuoteSuffix: " after",
		QuoteStart:  &qStart,
		QuoteEnd:    &qEnd,
		InviteID:    "inv-1",
		InviteLabel: "QA Lead",
		Body:        "Check phrasing",
		IPHash:      strings.Repeat("b", 64),
		CreatedAt:   now,
	}
	qb, err := json.Marshal(quoted)
	if err != nil {
		t.Fatal(err)
	}
	qs := string(qb)
	for _, present := range []string{`"quote_text":"hello world"`, `"quote_prefix":"before "`, `"quote_suffix":" after"`, `"quote_start":0`, `"quote_end":12`, `"invite_id":"inv-1"`, `"invite_label":"QA Lead"`} {
		if !strings.Contains(qs, present) {
			t.Fatalf("expected %s in JSON, got %s", present, qs)
		}
	}

	inv := ReviewSnapshotInvite{
		ID:             "inv-1",
		SnapshotID:     "rev-1",
		ReviewerLabel:  "Design",
		BypassPasscode: true,
		CreatedAt:      now,
	}
	ib, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	is := string(ib)
	for _, omitted := range []string{"expires_at", "revoked_at", "last_used_at"} {
		if strings.Contains(is, omitted) {
			t.Fatalf("expected %s omitted from ReviewSnapshotInvite JSON when nil, got %s", omitted, is)
		}
	}
}

func TestReviewDigestHelpers(t *testing.T) {
	if got := normalizeReviewDigestLimit(0); got != defaultReviewDigestLimit {
		t.Fatalf("normalizeReviewDigestLimit(0) = %d, want %d", got, defaultReviewDigestLimit)
	}
	if got := normalizeReviewDigestLimit(-5); got != defaultReviewDigestLimit {
		t.Fatalf("normalizeReviewDigestLimit(-5) = %d, want %d", got, defaultReviewDigestLimit)
	}
	if got := normalizeReviewDigestLimit(42); got != 42 {
		t.Fatalf("normalizeReviewDigestLimit(42) = %d, want 42", got)
	}
	if got := normalizeReviewDigestLimit(maxReviewDigestLimit + 10); got != maxReviewDigestLimit {
		t.Fatalf("normalizeReviewDigestLimit(>max) = %d, want %d", got, maxReviewDigestLimit)
	}

	if empty := groupReviewCommentDigests(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty batch slice, got %#v", empty)
	}

	batches := groupReviewCommentDigests([]pendingReviewCommentRow{
		{snapshot: ReviewSnapshot{ID: "s1", Title: "First"}, comment: ReviewComment{ID: "c1", SnapshotID: "s1"}},
		{snapshot: ReviewSnapshot{ID: "s2", Title: "Second"}, comment: ReviewComment{ID: "c2", SnapshotID: "s2"}},
		{snapshot: ReviewSnapshot{ID: "s1", Title: "First"}, comment: ReviewComment{ID: "c3", SnapshotID: "s1"}},
	})
	if len(batches) != 2 {
		t.Fatalf("batches len = %d, want 2", len(batches))
	}
	if batches[0].Snapshot.ID != "s1" || len(batches[0].Comments) != 2 || batches[0].Comments[0].ID != "c1" || batches[0].Comments[1].ID != "c3" {
		t.Fatalf("unexpected first batch: %+v", batches[0])
	}
	if batches[1].Snapshot.ID != "s2" || len(batches[1].Comments) != 1 || batches[1].Comments[0].ID != "c2" {
		t.Fatalf("unexpected second batch: %+v", batches[1])
	}

	if err := NewFromDB(&db.DB{}).MarkReviewCommentsDigested(t.Context(), nil, time.Now()); err != nil {
		t.Fatalf("MarkReviewCommentsDigested(nil) error = %v, want nil", err)
	}
	if err := (*Store)(nil).MarkReviewCommentsDigested(t.Context(), nil, time.Now()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("nil Store MarkReviewCommentsDigested(nil) error = %v, want db.ErrNilExecutor", err)
	}
}

func TestReviewSnapshotsRoundTripWithLiveDB(t *testing.T) {
	store := openStore(t)

	snap := ReviewSnapshot{
		ID:           "snap-1",
		TokenHash:    strings.Repeat("a", 64),
		TokenPreview: "tok1…tok2",
		Title:        "Review Doc",
		Markdown:     "# Title\n\n![img](./pic.png)",
	}
	asset := ReviewSnapshotAsset{
		ID:          "asset-1",
		OriginalRef: "./pic.png",
		Filename:    "pic.png",
		MimeType:    "image/png",
		SizeBytes:   4,
		SHA256:      strings.Repeat("c", 64),
		Data:        []byte{0x89, 'P', 'N', 'G'},
	}
	created, err := store.CreateReviewSnapshot(t.Context(), snap, []ReviewSnapshotAsset{asset})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != "snap-1" || created.AssetCount != 1 {
		t.Fatalf("unexpected created snapshot: %+v", created)
	}

	if _, err := store.CreateReviewInvite(t.Context(), ReviewSnapshotInvite{
		ID:             "inv-missing",
		SnapshotID:     "no-such-snap",
		ReviewerLabel:  "Ghost",
		BypassPasscode: true,
	}); !errors.Is(err, ErrReviewNotFound) {
		t.Fatalf("CreateReviewInvite missing snapshot err = %v, want ErrReviewNotFound", err)
	}

	exp := time.Now().UTC().Add(24 * time.Hour)
	inv1, err := store.CreateReviewInvite(t.Context(), ReviewSnapshotInvite{
		ID:             "inv-1",
		SnapshotID:     created.ID,
		ReviewerLabel:  "Alice",
		BypassPasscode: true,
		ExpiresAt:      &exp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if inv1.ReviewerLabel != "Alice" || !inv1.BypassPasscode || inv1.ExpiresAt == nil {
		t.Fatalf("unexpected created invite: %+v", inv1)
	}
	if err := store.MarkReviewInviteUsed(t.Context(), inv1.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	gotInv, err := store.ReviewInviteByID(t.Context(), created.ID, inv1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotInv.LastUsedAt == nil {
		t.Fatalf("expected LastUsedAt to be recorded")
	}
	if _, err := store.ReviewInviteByID(t.Context(), created.ID, "missing-inv"); !errors.Is(err, ErrReviewNotFound) {
		t.Fatalf("ReviewInviteByID missing err = %v, want ErrReviewNotFound", err)
	}
	invites, err := store.ListReviewInvites(t.Context(), created.ID)
	if err != nil || len(invites) != 1 {
		t.Fatalf("ListReviewInvites = %+v, %v", invites, err)
	}
	revokedInv1, err := store.RevokeReviewInvite(t.Context(), created.ID, inv1.ID)
	if err != nil || revokedInv1.RevokedAt == nil {
		t.Fatalf("RevokeReviewInvite = %+v, %v", revokedInv1, err)
	}
	revokedInv2, err := store.RevokeReviewInvite(t.Context(), created.ID, inv1.ID)
	if err != nil || !revokedInv2.RevokedAt.Equal(*revokedInv1.RevokedAt) {
		t.Fatalf("RevokeReviewInvite not idempotent: first=%v second=%v err=%v", revokedInv1.RevokedAt, revokedInv2, err)
	}
	if _, err := store.RevokeReviewInvite(t.Context(), created.ID, "missing-inv"); !errors.Is(err, ErrReviewNotFound) {
		t.Fatalf("RevokeReviewInvite missing err = %v, want ErrReviewNotFound", err)
	}

	reviewer, err := store.CreateReviewReviewer(t.Context(), "revr-1", strings.Repeat("d", 64))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateReviewReviewerName(t.Context(), created.ID, reviewer.ID, "Bob"); err != nil {
		t.Fatal(err)
	}
	qStart, qEnd := 2, 7
	c1, err := store.CreateReviewComment(t.Context(), ReviewComment{
		ID:          "c1",
		SnapshotID:  created.ID,
		ReviewerID:  reviewer.ID,
		SectionKey:  "sec-1",
		AuthorName:  "Bob",
		QuoteText:   "Title",
		QuotePrefix: "# ",
		QuoteSuffix: "\n",
		QuoteStart:  &qStart,
		QuoteEnd:    &qEnd,
		InviteID:    inv1.ID,
		InviteLabel: "Alice",
		Body:        "First comment",
		IPHash:      strings.Repeat("e", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if c1.QuoteText != "Title" || c1.QuoteStart == nil || *c1.QuoteStart != 2 || c1.InviteLabel != "Alice" {
		t.Fatalf("unexpected persisted quote/invite fields: %+v", c1)
	}
	c2, err := store.CreateReviewComment(t.Context(), ReviewComment{
		ID:         "c2",
		SnapshotID: created.ID,
		ReviewerID: reviewer.ID,
		ParentID:   &c1.ID,
		SectionKey: "sec-1",
		AuthorName: "Bob",
		Body:       "Reply",
		IPHash:     strings.Repeat("e", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if c2.ParentID == nil || *c2.ParentID != c1.ID {
		t.Fatalf("unexpected reply parent: %+v", c2)
	}
	again, err := store.CreateReviewComment(t.Context(), ReviewComment{
		ID: "c2", SnapshotID: created.ID, ReviewerID: reviewer.ID, SectionKey: "sec-1", AuthorName: "Bob", Body: "Reply, again",
	})
	if !errors.Is(err, ErrReviewCommentExists) || again.Body != "Reply" || !again.IsMine {
		t.Fatalf("a repeated ID = %+v, %v; want the stored comment", again, err)
	}

	_, _, loadedComments, err := store.ReviewSnapshotByID(t.Context(), created.ID)
	if err != nil || len(loadedComments) != 2 || loadedComments[0].QuoteText != "Title" {
		t.Fatalf("ReviewSnapshotByID comments = %+v, %v", loadedComments, err)
	}

	batches, err := store.PendingReviewCommentDigests(t.Context(), time.Now().UTC().Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].Snapshot.ID != created.ID || len(batches[0].Comments) != 2 {
		t.Fatalf("unexpected pending digest batches: %+v", batches)
	}
	if err := store.MarkReviewCommentsDigested(t.Context(), []string{c1.ID, c2.ID}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	batchesAfter, err := store.PendingReviewCommentDigests(t.Context(), time.Now().UTC().Add(time.Minute), 10)
	if err != nil || len(batchesAfter) != 0 {
		t.Fatalf("expected no pending digests after mark, got %+v, %v", batchesAfter, err)
	}

	// Bypass-passcode invite unlocks must stop working when the invite is revoked, while passcode unlocks stay valid.
	invPass, err := store.CreateReviewInvite(t.Context(), ReviewSnapshotInvite{
		ID:             "inv-pass",
		SnapshotID:     created.ID,
		ReviewerLabel:  "Carol",
		BypassPasscode: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewerBypass, err := store.CreateReviewReviewer(t.Context(), "revr-bypass", strings.Repeat("f", 64))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordReviewUnlock(t.Context(), created.ID, reviewerBypass.ID, created.PasscodeVersion, invPass.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordReviewUnlock(t.Context(), created.ID, reviewer.ID, created.PasscodeVersion, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.IsReviewUnlocked(t.Context(), created.ID, reviewerBypass.ID, created.PasscodeVersion); err != nil || !ok {
		t.Fatalf("expected bypass invite unlock before revoke, ok=%v err=%v", ok, err)
	}
	if _, err := store.RevokeReviewInvite(t.Context(), created.ID, invPass.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.IsReviewUnlocked(t.Context(), created.ID, reviewerBypass.ID, created.PasscodeVersion); err != nil || ok {
		t.Fatalf("expected bypass invite unlock cleared after revoke, ok=%v err=%v", ok, err)
	}
	if ok, err := store.IsReviewUnlocked(t.Context(), created.ID, reviewer.ID, created.PasscodeVersion); err != nil || !ok {
		t.Fatalf("expected passcode unlock to remain valid after invite revoke, ok=%v err=%v", ok, err)
	}

	if _, err := store.RevokeReviewSnapshot(t.Context(), created.ID); err != nil {
		t.Fatal(err)
	}
}
