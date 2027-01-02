package provenancestore

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openDBAndStore(t testing.TB) (*db.DB, *Store) {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	h := db.NewExecutor(d)
	if _, err := h.Exec(context.Background(), `TRUNCATE artifact_provenance_versions, artifact_provenance_staged`); err != nil {
		t.Fatal(err)
	}
	return d, NewFromDB(d)
}

type provenanceStoreProvider struct{ s *Store }

func (p provenanceStoreProvider) ProvenanceStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct {
	*db.DB
}

type customLeaseVerifier struct {
	called bool
}

func (c *customLeaseVerifier) VerifyWriterLease(context.Context) error {
	c.called = true
	return nil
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
	var nilWrapper *embeddedDBWrapper
	if got := StoreOf(nilWrapper); got != nil {
		t.Fatalf("StoreOf((*embeddedDBWrapper)(nil)) = %v, want nil", got)
	}
	if got := StoreOf(&embeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&embeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(provenanceStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(&embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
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
	type leaseVerifier interface {
		VerifyWriterLease(context.Context) error
	}
	type eraser interface {
		EraseArtifactHistory(context.Context, assistantwire.ProvenanceArtifactID) error
	}
	if _, ok := Resolve[leaseVerifier](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[leaseVerifier]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[leaseVerifier]((*db.SQLHandle)(nil)); ok {
		t.Fatal("Resolve((*db.SQLHandle)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[leaseVerifier]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[leaseVerifier]((*customLeaseVerifier)(nil)); ok {
		t.Fatal("Resolve((*customLeaseVerifier)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[leaseVerifier]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}

	custom := &customLeaseVerifier{}
	gotCustom, ok := Resolve[leaseVerifier](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	if err := gotCustom.VerifyWriterLease(context.Background()); err != nil || !custom.called {
		t.Fatalf("custom VerifyWriterLease err=%v called=%v", err, custom.called)
	}

	// Raw *db.DB, db.SQLHandle, and embedded *db.DB wrappers adapt cleanly through StoreOf.
	for _, tc := range []struct {
		name string
		raw  any
	}{
		{"raw_db", &db.DB{}},
		{"sql_handle", db.NewExecutor(&db.DB{})},
		{"embedded_db_ptr", &embeddedDBWrapper{DB: &db.DB{}}},
		{"embedded_db_val", embeddedDBWrapper{DB: &db.DB{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotV, ok := Resolve[leaseVerifier](tc.raw)
			if !ok || gotV == nil {
				t.Fatalf("Resolve[leaseVerifier](%s) = (%v, %v), want non-nil", tc.name, gotV, ok)
			}
			if err := gotV.VerifyWriterLease(context.Background()); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("adapted %s VerifyWriterLease err = %v, want db.ErrNilExecutor", tc.name, err)
			}
			gotE, ok := Resolve[eraser](tc.raw)
			if !ok || gotE == nil {
				t.Fatalf("Resolve[eraser](%s) = (%v, %v), want non-nil", tc.name, gotE, ok)
			}
			if err := gotE.EraseArtifactHistory(context.Background(), "memory_file:default:a.md"); !errors.Is(err, db.ErrNilExecutor) {
				t.Fatalf("adapted %s EraseArtifactHistory err = %v, want db.ErrNilExecutor", tc.name, err)
			}
		})
	}
}

func TestNilExecutorFailsClosed(t *testing.T) {
	ctx := context.Background()
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "nil.md")
	appendIn := ArtifactProvenanceAppend{
		ArtifactID:   artID,
		ArtifactKind: assistantwire.ArtifactKindMemoryFile,
		Scope:        "default",
		Name:         "nil.md",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		ContentText:  "body",
	}
	stageIn := ArtifactProvenanceStageCreate{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindMemoryFile,
		Scope:           "default",
		Name:            "nil.md",
		Source:          assistantwire.ProvenanceSourceAutomatedRetro,
		ProposedContent: "proposed",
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
			check("VerifyWriterLease", tc.store.VerifyWriterLease(ctx))
			_, err := tc.store.AppendArtifactProvenanceVersion(ctx, appendIn)
			check("AppendArtifactProvenanceVersion", err)
			check("EraseArtifactHistory", tc.store.EraseArtifactHistory(ctx, artID))
			_, err = tc.store.LatestArtifactProvenanceVersion(ctx, artID)
			check("LatestArtifactProvenanceVersion", err)
			_, err = tc.store.GetArtifactProvenanceVersion(ctx, artID, 1)
			check("GetArtifactProvenanceVersion", err)
			_, err = tc.store.ListArtifactProvenanceArtifacts(ctx, ArtifactProvenanceFilter{})
			check("ListArtifactProvenanceArtifacts", err)
			_, err = tc.store.ListArtifactProvenanceHistory(ctx, artID, 10)
			check("ListArtifactProvenanceHistory", err)
			_, err = tc.store.CreateArtifactProvenanceStaged(ctx, stageIn)
			check("CreateArtifactProvenanceStaged", err)
			_, err = tc.store.GetArtifactProvenanceStaged(ctx, "stg_nil")
			check("GetArtifactProvenanceStaged", err)
			_, err = tc.store.ListArtifactProvenanceStaged(ctx, "", 10)
			check("ListArtifactProvenanceStaged", err)
			_, err = tc.store.DecideArtifactProvenanceStaged(ctx, "stg_nil", assistantwire.ProvenanceStagePending, assistantwire.ProvenanceStageApproved, "owner")
			check("DecideArtifactProvenanceStaged", err)
			_, _, err = tc.store.ApproveAndAppendArtifactProvenanceStaged(ctx, "stg_nil", "owner", appendIn)
			check("ApproveAndAppendArtifactProvenanceStaged", err)
		})
	}
}

func TestArtifactProvenanceVersionChainDigestAndWriterLeaseFencing(t *testing.T) {
	d, st := openDBAndStore(t)
	ctx := context.Background()
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "dreaming.md")

	// Unleased DB VerifyWriterLease is a no-op returning nil.
	if err := st.VerifyWriterLease(ctx); err != nil {
		t.Fatalf("unleased VerifyWriterLease: %v", err)
	}

	// T5: append-only chain with monotonic version numbers and SHA-256 prev_digest linkage.
	v1, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   artID,
		ArtifactKind: assistantwire.ArtifactKindMemoryFile,
		Scope:        "default",
		Name:         "dreaming.md",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		Author:       "owner",
		MachineID:    "box-1",
		ContentText:  "owner-v1",
		Note:         "initial manual edit",
	})
	if err != nil {
		t.Fatalf("append v1: %v", err)
	}
	if v1.Version != 1 || !v1.PinnedOwner || v1.PrevDigest != "" || v1.ContentDigest != ArtifactContentDigest("owner-v1") || v1.ContentBytes != 8 {
		t.Fatalf("unexpected v1: %+v", v1)
	}

	v2, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindMemoryFile,
		Scope:           "default",
		Name:            "dreaming.md",
		Source:          assistantwire.ProvenanceSourceAutomatedRetro,
		Author:          "memory_dream",
		MachineID:       "box-1",
		ContentText:     "auto-v2",
		ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatalf("append v2: %v", err)
	}
	if v2.Version != 2 || v2.PinnedOwner || v2.PrevDigest != v1.ContentDigest || v2.ContentDigest != ArtifactContentDigest("auto-v2") {
		t.Fatalf("unexpected v2: %+v", v2)
	}

	// Stale ExpectedVersion must fail with ErrArtifactVersionConflict.
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindMemoryFile,
		Scope:           "default",
		Name:            "dreaming.md",
		Source:          assistantwire.ProvenanceSourceOwnerRollback,
		ContentText:     "owner-v1",
		ExpectedVersion: 1,
	}); !errors.Is(err, ErrArtifactVersionConflict) {
		t.Fatalf("stale expected_version: err=%v, want ErrArtifactVersionConflict", err)
	}

	// Digest mismatch must fail with ErrArtifactDigestMismatch.
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:    artID,
		ArtifactKind:  assistantwire.ArtifactKindMemoryFile,
		Scope:         "default",
		Name:          "dreaming.md",
		Source:        assistantwire.ProvenanceSourceOwnerManual,
		ContentDigest: "sha256:0000",
		ContentText:   "tampered",
	}); !errors.Is(err, ErrArtifactDigestMismatch) {
		t.Fatalf("bad digest: err=%v, want ErrArtifactDigestMismatch", err)
	}

	// Size caps: >512 KiB rejected for memory_file; base64 of 2 MiB ZIP (2,796,204 bytes) allowed, +1 rejected.
	if want := base64.StdEncoding.EncodedLen(ArtifactSkillArchiveMaxRawBytes); ArtifactSkillSnapshotMaxBytes != want {
		t.Fatalf("ArtifactSkillSnapshotMaxBytes = %d, want base64.EncodedLen(2MiB) = %d", ArtifactSkillSnapshotMaxBytes, want)
	}
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   artID,
		ArtifactKind: assistantwire.ArtifactKindMemoryFile,
		Scope:        "default",
		Name:         "dreaming.md",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		ContentText:  strings.Repeat("x", ArtifactTextSnapshotMaxBytes+1),
	}); !errors.Is(err, ErrArtifactContentTooLarge) {
		t.Fatalf("oversized text: err=%v, want ErrArtifactContentTooLarge", err)
	}
	skillID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, "default", "skill-big")
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   skillID,
		ArtifactKind: assistantwire.ArtifactKindSharedSkill,
		Scope:        "default",
		Name:         "skill-big",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		ContentText:  strings.Repeat("a", ArtifactSkillSnapshotMaxBytes),
	}); err != nil {
		t.Fatalf("2 MiB base64 shared_skill (%d bytes) should succeed: %v", ArtifactSkillSnapshotMaxBytes, err)
	}
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   skillID,
		ArtifactKind: assistantwire.ArtifactKindSharedSkill,
		Scope:        "default",
		Name:         "skill-big",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		ContentText:  strings.Repeat("a", ArtifactSkillSnapshotMaxBytes+1),
	}); !errors.Is(err, ErrArtifactContentTooLarge) {
		t.Fatalf("oversized skill: err=%v, want ErrArtifactContentTooLarge", err)
	}
	// NUL byte and overlong metadata rejected cleanly with ErrArtifactInvalidInput.
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   artID,
		ArtifactKind: assistantwire.ArtifactKindMemoryFile,
		Scope:        "default",
		Name:         "dreaming.md",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		Note:         "bad\x00note",
		ContentText:  "ok",
	}); !errors.Is(err, ErrArtifactInvalidInput) {
		t.Fatalf("NUL metadata: err=%v, want ErrArtifactInvalidInput", err)
	}

	// Rollback append restores v1 content and sets pinned_owner=true & restored_from_version=1.
	v3, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:          artID,
		ArtifactKind:        assistantwire.ArtifactKindMemoryFile,
		Scope:               "default",
		Name:                "dreaming.md",
		Source:              assistantwire.ProvenanceSourceOwnerRollback,
		Author:              "owner",
		ContentDigest:       v1.ContentDigest,
		ContentText:         v1.ContentText,
		RestoredFromVersion: 1,
		ExpectedVersion:     2,
		Note:                "rollback to v1",
	})
	if err != nil {
		t.Fatalf("append rollback v3: %v", err)
	}
	if v3.Version != 3 || !v3.PinnedOwner || v3.RestoredFromVersion != 1 || v3.PrevDigest != v2.ContentDigest {
		t.Fatalf("unexpected v3: %+v", v3)
	}

	// Read queries: Latest, Get, ListArtifacts, ListHistory.
	latest, err := st.LatestArtifactProvenanceVersion(ctx, artID)
	if err != nil || latest.Version != 3 || latest.ContentText != "owner-v1" {
		t.Fatalf("latest = %+v err=%v", latest, err)
	}
	gotV2, err := st.GetArtifactProvenanceVersion(ctx, artID, 2)
	if err != nil || gotV2.ContentText != "auto-v2" {
		t.Fatalf("get v2 = %+v err=%v", gotV2, err)
	}
	history, err := st.ListArtifactProvenanceHistory(ctx, artID, 10)
	if err != nil || len(history) != 3 || history[0].Version != 3 || history[2].Version != 1 {
		t.Fatalf("history = %+v err=%v", history, err)
	}
	listed, err := st.ListArtifactProvenanceArtifacts(ctx, ArtifactProvenanceFilter{ArtifactKind: assistantwire.ArtifactKindMemoryFile})
	if err != nil || len(listed) != 1 || listed[0].ArtifactID != artID || listed[0].Version != 3 {
		t.Fatalf("listed = %+v err=%v", listed, err)
	}

	// Create staged row while writer lease is valid, then test superseded writer_epoch fencing.
	staged, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindMemoryFile,
		Scope:           "default",
		Name:            "dreaming.md",
		Source:          assistantwire.ProvenanceSourceAutomatedRetro,
		BaseVersion:     3,
		BaseDigest:      v3.ContentDigest,
		ProposedContent: "staged-auto-v4",
		Author:          "memory_dream",
		Reason:          "owner-pinned",
	})
	if err != nil || staged.Status != assistantwire.ProvenanceStagePending {
		t.Fatalf("create staged: %+v err=%v", staged, err)
	}
	// ListArtifactProvenanceStaged MUST return summaries omitting proposed_content, while Get returns full payload.
	listedStaged, err := st.ListArtifactProvenanceStaged(ctx, assistantwire.ProvenanceStagePending, 10)
	if err != nil || len(listedStaged) != 1 || listedStaged[0].ProposedContent != "" || listedStaged[0].ProposedDigest != ArtifactContentDigest("staged-auto-v4") {
		t.Fatalf("ListArtifactProvenanceStaged summary: %+v err=%v", listedStaged, err)
	}
	fullStaged, err := st.GetArtifactProvenanceStaged(ctx, staged.StageID)
	if err != nil || fullStaged.ProposedContent != "staged-auto-v4" {
		t.Fatalf("GetArtifactProvenanceStaged: %+v err=%v", fullStaged, err)
	}

	// ListArtifactProvenanceArtifacts MUST filter outside DISTINCT ON so old-scope rows don't ghost-match.
	reScopedID := assistantwire.ProvenanceArtifactID("memory_file:rescoped:test.md")
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID: reScopedID, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "old-scope", Name: "test.md",
		Source: assistantwire.ProvenanceSourceOwnerManual, ContentText: "v1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID: reScopedID, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "new-scope", Name: "test.md",
		Source: assistantwire.ProvenanceSourceOwnerManual, ContentText: "v2",
	}); err != nil {
		t.Fatal(err)
	}
	if oldMatches, err := st.ListArtifactProvenanceArtifacts(ctx, ArtifactProvenanceFilter{Scope: "old-scope"}); err != nil || len(oldMatches) != 0 {
		t.Fatalf("expected old-scope filter to return 0 rows, got %+v err=%v", oldMatches, err)
	}
	if newMatches, err := st.ListArtifactProvenanceArtifacts(ctx, ArtifactProvenanceFilter{Scope: "new-scope"}); err != nil || len(newMatches) != 1 || newMatches[0].Version != 2 {
		t.Fatalf("expected new-scope filter to return v2, got %+v err=%v", newMatches, err)
	}

	// T5 fencing: superseded lease epoch MUST be rejected fail-closed with ErrWriterLeaseLost (including VerifyWriterLease and atomic approve).
	leaseA, err := d.AcquireManagerWriterLease(ctx, "prov-writer-a", 10*time.Second)
	if err != nil || leaseA == nil {
		t.Fatalf("AcquireManagerWriterLease: %+v err=%v", leaseA, err)
	}
	d.SetWriterLease(leaseA)
	t.Cleanup(func() { d.SetWriterLease(nil) })
	if err := st.VerifyWriterLease(ctx); err != nil {
		t.Fatalf("active lease VerifyWriterLease: %v", err)
	}
	leaseB, err := d.TakeoverManagerWriterLease(ctx, "prov-writer-b", 10*time.Second)
	if err != nil || leaseB == nil {
		t.Fatalf("TakeoverManagerWriterLease: %+v err=%v", leaseB, err)
	}
	if err := st.VerifyWriterLease(ctx); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("stale lease VerifyWriterLease: got %v, want ErrWriterLeaseLost", err)
	}

	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   artID,
		ArtifactKind: assistantwire.ArtifactKindMemoryFile,
		Scope:        "default",
		Name:         "dreaming.md",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		ContentText:  "fenced-write",
	}); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("stale epoch AppendArtifactProvenanceVersion: got %v, want ErrWriterLeaseLost", err)
	}
	if _, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindMemoryFile,
		Scope:           "default",
		Name:            "dreaming.md",
		Source:          assistantwire.ProvenanceSourceAutomatedRetro,
		ProposedContent: "fenced-stage",
	}); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("stale epoch CreateArtifactProvenanceStaged: got %v, want ErrWriterLeaseLost", err)
	}
	if _, err := st.DecideArtifactProvenanceStaged(ctx, staged.StageID, assistantwire.ProvenanceStagePending, assistantwire.ProvenanceStageApproved, "owner"); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("stale epoch DecideArtifactProvenanceStaged: got %v, want ErrWriterLeaseLost", err)
	}
	if _, _, err := st.ApproveAndAppendArtifactProvenanceStaged(ctx, staged.StageID, "owner", ArtifactProvenanceAppend{
		ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "default", Name: "dreaming.md",
		Source: assistantwire.ProvenanceSourceAutomatedRetro, ContentText: "staged-auto-v4", ExpectedVersion: 3,
	}); !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("stale epoch ApproveAndAppendArtifactProvenanceStaged: got %v, want ErrWriterLeaseLost", err)
	}
}

func TestArtifactProvenanceConcurrentRollbackCASAndStagedDecision(t *testing.T) {
	_, st := openDBAndStore(t)
	ctx := context.Background()
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "race.md")

	v1, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   artID,
		ArtifactKind: assistantwire.ArtifactKindMemoryFile,
		Scope:        "default",
		Name:         "race.md",
		Source:       assistantwire.ProvenanceSourceOwnerManual,
		ContentText:  "v1-body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
		ArtifactID:   artID,
		ArtifactKind: assistantwire.ArtifactKindMemoryFile,
		Scope:        "default",
		Name:         "race.md",
		Source:       assistantwire.ProvenanceSourceAutomatedRetro,
		ContentText:  "v2-body",
	}); err != nil {
		t.Fatal(err)
	}

	// T8 DB-level CAS: 8 concurrent rollbacks with identical expected_version=2 -> strictly 1 succeeds, 7 conflict.
	const workers = 8
	var okCount, conflictCount atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			<-start
			_, err := st.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
				ArtifactID:          artID,
				ArtifactKind:        assistantwire.ArtifactKindMemoryFile,
				Scope:               "default",
				Name:                "race.md",
				Source:              assistantwire.ProvenanceSourceOwnerRollback,
				ContentDigest:       v1.ContentDigest,
				ContentText:         v1.ContentText,
				RestoredFromVersion: 1,
				ExpectedVersion:     2,
			})
			switch {
			case err == nil:
				okCount.Add(1)
			case errors.Is(err, ErrArtifactVersionConflict):
				conflictCount.Add(1)
			default:
				t.Errorf("unexpected rollback error: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
	if okCount.Load() != 1 || conflictCount.Load() != workers-1 {
		t.Fatalf("concurrent rollback CAS: ok=%d conflict=%d, want 1 and %d", okCount.Load(), conflictCount.Load(), workers-1)
	}

	// Atomic staged decision: 8 concurrent approve/reject -> strictly 1 succeeds, 7 receive ErrArtifactStagedAlreadyDecided.
	staged, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindMemoryFile,
		Scope:           "default",
		Name:            "race.md",
		Source:          assistantwire.ProvenanceSourceAutomatedRetro,
		BaseVersion:     3,
		BaseDigest:      v1.ContentDigest,
		ProposedContent: "proposed-v4",
	})
	if err != nil {
		t.Fatal(err)
	}
	var decOK, decConflict atomic.Int32
	startDec := make(chan struct{})
	for i := range workers {
		nextStatus := assistantwire.ProvenanceStageApproved
		if i%2 == 1 {
			nextStatus = assistantwire.ProvenanceStageRejected
		}
		wg.Go(func() {
			<-startDec
			_, err := st.DecideArtifactProvenanceStaged(ctx, staged.StageID, assistantwire.ProvenanceStagePending, nextStatus, "owner")
			switch {
			case err == nil:
				decOK.Add(1)
			case errors.Is(err, ErrArtifactStagedAlreadyDecided):
				decConflict.Add(1)
			default:
				t.Errorf("unexpected staged decide error: %v", err)
			}
		})
	}
	close(startDec)
	wg.Wait()
	if decOK.Load() != 1 || decConflict.Load() != workers-1 {
		t.Fatalf("concurrent staged decide: ok=%d conflict=%d, want 1 and %d", decOK.Load(), decConflict.Load(), workers-1)
	}

	// Single-tx ApproveAndAppendArtifactProvenanceStaged vs Reject race + stale-base rejection.
	stagedRace, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "default", Name: "race.md",
		Source: assistantwire.ProvenanceSourceAutomatedRetro, BaseVersion: 3, BaseDigest: v1.ContentDigest,
		ProposedContent: "atomic-v4",
	})
	if err != nil {
		t.Fatal(err)
	}
	var atomOK, atomConflict atomic.Int32
	startAtom := make(chan struct{})
	for i := range workers {
		approve := i%2 == 0
		wg.Go(func() {
			<-startAtom
			var err error
			if approve {
				_, _, err = st.ApproveAndAppendArtifactProvenanceStaged(ctx, stagedRace.StageID, "owner", ArtifactProvenanceAppend{
					ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "default", Name: "race.md",
					Source: assistantwire.ProvenanceSourceAutomatedRetro, ContentText: "atomic-v4", ExpectedVersion: 3,
				})
			} else {
				_, err = st.DecideArtifactProvenanceStaged(ctx, stagedRace.StageID, assistantwire.ProvenanceStagePending, assistantwire.ProvenanceStageRejected, "owner")
			}
			switch {
			case err == nil:
				atomOK.Add(1)
			case errors.Is(err, ErrArtifactStagedAlreadyDecided), errors.Is(err, ErrArtifactVersionConflict):
				atomConflict.Add(1)
			default:
				t.Errorf("unexpected atomic approve/reject error: %v", err)
			}
		})
	}
	close(startAtom)
	wg.Wait()
	if atomOK.Load() != 1 || atomConflict.Load() != workers-1 {
		t.Fatalf("atomic approve vs reject race: ok=%d conflict=%d, want 1 and %d", atomOK.Load(), atomConflict.Load(), workers-1)
	}
	// Verify DB state never split between staged status and version chain.
	finalStaged, err := st.GetArtifactProvenanceStaged(ctx, stagedRace.StageID)
	if err != nil {
		t.Fatal(err)
	}
	latestAfterRace, err := st.LatestArtifactProvenanceVersion(ctx, artID)
	if err != nil {
		t.Fatal(err)
	}
	if finalStaged.Status == assistantwire.ProvenanceStageApproved && latestAfterRace.Version != 4 {
		t.Fatalf("approved staged row missing appended v4: latest=%+v", latestAfterRace)
	}
	if finalStaged.Status == assistantwire.ProvenanceStageRejected && latestAfterRace.Version != 3 {
		t.Fatalf("rejected staged row unexpectedly appended version: latest=%+v", latestAfterRace)
	}

	// Stale staged base_version MUST fail with ErrArtifactVersionConflict without marking staged approved.
	staleStage, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "default", Name: "race.md",
		Source: assistantwire.ProvenanceSourceAutomatedRetro, BaseVersion: 1, BaseDigest: v1.ContentDigest,
		ProposedContent: "stale-proposal",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApproveAndAppendArtifactProvenanceStaged(ctx, staleStage.StageID, "owner", ArtifactProvenanceAppend{
		ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "default", Name: "race.md",
		Source: assistantwire.ProvenanceSourceAutomatedRetro, ContentText: "stale-proposal", ExpectedVersion: 1,
	}); !errors.Is(err, ErrArtifactVersionConflict) {
		t.Fatalf("stale staged approve: err=%v, want ErrArtifactVersionConflict", err)
	}
	stillPending, err := st.GetArtifactProvenanceStaged(ctx, staleStage.StageID)
	if err != nil || stillPending.Status != assistantwire.ProvenanceStagePending {
		t.Fatalf("failed stale approve must leave staged pending: %+v err=%v", stillPending, err)
	}
}

func TestArtifactProvenanceStagedIdempotentLineageReuse(t *testing.T) {
	_, st := openDBAndStore(t)
	ctx := context.Background()
	artID := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindRulebook, "", "idem-rules")

	// Sequential & concurrent retries with identical (artifact_id, lineage_id, base_version) reuse 1 pending row.
	first, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindRulebook,
		Scope:           "default",
		Name:            "idem-rules",
		Source:          assistantwire.ProvenanceSourceAgentProposal,
		BaseVersion:     2,
		BaseDigest:      "sha256:v2",
		ProposedContent: `{"format":"rulebook_op_v1","action":"write"}`,
		LineageID:       "rulebook:write:entry_abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID:      artID,
		ArtifactKind:    assistantwire.ArtifactKindRulebook,
		Scope:           "default",
		Name:            "idem-rules",
		Source:          assistantwire.ProvenanceSourceAgentProposal,
		BaseVersion:     2,
		BaseDigest:      "sha256:v2",
		ProposedContent: `{"format":"rulebook_op_v1","action":"write"}`,
		LineageID:       "rulebook:write:entry_abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.StageID != first.StageID {
		t.Fatalf("expected pending stage reuse: first=%s second=%s", first.StageID, second.StageID)
	}

	// Concurrent retries for a new lineage also collapse to strictly 1 pending row.
	const racers = 6
	ids := make([]assistantwire.ProvenanceStageID, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			<-start
			staged, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
				ArtifactID:      artID,
				ArtifactKind:    assistantwire.ArtifactKindRulebook,
				Scope:           "default",
				Name:            "idem-rules",
				Source:          assistantwire.ProvenanceSourceAgentProposal,
				BaseVersion:     2,
				BaseDigest:      "sha256:v2",
				ProposedContent: `{"format":"rulebook_op_v1","action":"withdraw"}`,
				LineageID:       "rulebook:withdraw:entry_xyz",
			})
			if err != nil {
				t.Errorf("concurrent stage create: %v", err)
				return
			}
			ids[i] = staged.StageID
		})
	}
	close(start)
	wg.Wait()
	for i := 1; i < racers; i++ {
		if ids[i] != ids[0] || ids[0] == "" {
			t.Fatalf("concurrent idempotent stage ids diverged: %v", ids)
		}
	}

	// Empty lineage never deduplicates.
	noLin1, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindRulebook, Scope: "default", Name: "idem-rules",
		Source: assistantwire.ProvenanceSourceAgentProposal, BaseVersion: 2, ProposedContent: "no-lineage",
	})
	if err != nil {
		t.Fatal(err)
	}
	noLin2, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindRulebook, Scope: "default", Name: "idem-rules",
		Source: assistantwire.ProvenanceSourceAgentProposal, BaseVersion: 2, ProposedContent: "no-lineage",
	})
	if err != nil {
		t.Fatal(err)
	}
	if noLin1.StageID == noLin2.StageID {
		t.Fatalf("empty lineage must not deduplicate: %s", noLin1.StageID)
	}

	// Rejecting first allows a subsequent retry with the same lineage to create a new pending stage.
	if _, err := st.DecideArtifactProvenanceStaged(ctx, first.StageID, assistantwire.ProvenanceStagePending, assistantwire.ProvenanceStageRejected, "owner"); err != nil {
		t.Fatal(err)
	}
	afterReject, err := st.CreateArtifactProvenanceStaged(ctx, ArtifactProvenanceStageCreate{
		ArtifactID: artID, ArtifactKind: assistantwire.ArtifactKindRulebook, Scope: "default", Name: "idem-rules",
		Source: assistantwire.ProvenanceSourceAgentProposal, BaseVersion: 2, ProposedContent: "retry-after-reject",
		LineageID: "rulebook:write:entry_abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if afterReject.StageID == first.StageID {
		t.Fatalf("retry after reject reused rejected stage %s", first.StageID)
	}
}
