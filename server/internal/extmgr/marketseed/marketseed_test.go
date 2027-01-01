package marketseed

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

type memStore struct {
	settings map[string]json.RawMessage
	markets  map[string]extension.MarketRecord
	failKey  string
}

func newMemStore() *memStore {
	return &memStore{
		settings: map[string]json.RawMessage{},
		markets:  map[string]extension.MarketRecord{},
	}
}

func (s *memStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *memStore) PutSetting(_ context.Context, key string, value any) error {
	if s.failKey != "" && key == s.failKey {
		return errors.New("synthetic setting write failure")
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.settings[key] = b
	return nil
}

func (s *memStore) PutExtensionMarket(_ context.Context, rec extension.MarketRecord) error {
	if s.failKey != "" && rec.SigningKey == s.failKey {
		return errors.New("synthetic market write failure")
	}
	s.markets[rec.ID] = rec
	return nil
}

type captureHooks struct {
	updated  []extension.MarketRecord
	cleared  []bool
	inserted []extension.MarketRecord
}

func (h *captureHooks) RecordUpdated(rec extension.MarketRecord, clearIndex bool) {
	h.updated = append(h.updated, rec)
	h.cleared = append(h.cleared, clearIndex)
}

func (h *captureHooks) RecordInserted(rec extension.MarketRecord) {
	h.inserted = append(h.inserted, rec)
}

func testKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return extension.FormatSigningKey(pub)
}

func withOfficial(t *testing.T, o extension.OfficialMarket) {
	t.Helper()
	was := extension.Official
	extension.Official = o
	t.Cleanup(func() { extension.Official = was })
}

// Existing legacy official market rows keep their persisted ID, Spec, TokenSealed, AddedAt, and marker unchanged so
// rolling back to an N-1 binary against the same Postgres database preserves official identity, pin, and provenance.
// A refresh is queued so the upgraded binary reads from Official.Spec (github:nwverse/persona@catalog) immediately.
func TestRunPreservesLegacyRowAndMarkerForRollbackWhileQueueingRefresh(t *testing.T) {
	key := testKey(t)
	o := extension.OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  key,
	}
	withOfficial(t, o)
	st := newMemStore()
	legacySpec, _ := extension.ParseMarket("github:example/persona-extensions")
	legacyID := extension.MarketID(legacySpec)
	addedAt := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	rec := extension.MarketRecord{
		ID:          legacyID,
		Spec:        legacySpec.String(),
		TokenSealed: "sealed-token-blob",
		SigningKey:  key,
		AddedAt:     addedAt,
		Index:       json.RawMessage(`{"payload":"{}","signatures":[]}`),
		Signature:   extension.MarketSignature{State: extension.SigSigned, KeyID: extension.MarketKeyID(key)},
	}
	_ = st.PutExtensionMarket(t.Context(), rec)
	_ = st.PutSetting(t.Context(), "extension_official_market", map[string]string{"spec": legacySpec.String()})

	hooks := &captureHooks{}
	ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
		map[string]extension.MarketRecord{legacyID: rec}, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != legacyID {
		t.Fatalf("refresh ids = %v, want [%s]", ids, legacyID)
	}
	if len(hooks.updated) != 0 || len(hooks.inserted) != 0 {
		t.Fatalf("expected rollback-safe no-rewrite on legacy row, got updated=%v inserted=%v", hooks.updated, hooks.inserted)
	}
	got := st.markets[legacyID]
	if got.ID != legacyID || got.Spec != legacySpec.String() || got.TokenSealed != "sealed-token-blob" || !got.AddedAt.Equal(addedAt) {
		t.Fatalf("persisted legacy record changed unexpectedly: %+v", got)
	}
	var marker struct {
		Spec string `json:"spec"`
	}
	if ok, err := st.Setting(t.Context(), "extension_official_market", &marker); err != nil || !ok || marker.Spec != legacySpec.String() {
		t.Fatalf("marker = %+v (ok=%v err=%v), want preserved legacy spec for N-1 rollback", marker, ok, err)
	}
}

func TestRunRespectsLegacyRemovalWithoutReAddingOrBreakingRollbackMarker(t *testing.T) {
	o := extension.OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  testKey(t),
	}
	withOfficial(t, o)
	st := newMemStore()
	_ = st.PutSetting(t.Context(), "extension_official_market", map[string]string{"spec": "github:example/persona-extensions"})

	ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
		map[string]extension.MarketRecord{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 || len(st.markets) != 0 {
		t.Fatalf("removed legacy official market was re-added: ids=%v markets=%v", ids, st.markets)
	}
	var marker struct {
		Spec string `json:"spec"`
	}
	if ok, err := st.Setting(t.Context(), "extension_official_market", &marker); err != nil || !ok || marker.Spec != "github:example/persona-extensions" {
		t.Fatalf("marker = %+v (ok=%v err=%v), want preserved legacy removal marker", marker, ok, err)
	}
}

func TestRunSeedsFreshOfficialMarketWithRollbackSafeSeedSpec(t *testing.T) {
	key := testKey(t)
	o := extension.OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  key,
	}
	withOfficial(t, o)
	st := newMemStore()
	hooks := &captureHooks{}
	ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
		map[string]extension.MarketRecord{}, hooks)
	if err != nil {
		t.Fatal(err)
	}
	wantSpec, _ := extension.ParseMarket(o.SeedSpec())
	wantID := extension.MarketID(wantSpec)
	if len(ids) != 1 || ids[0] != wantID || len(hooks.inserted) != 1 || hooks.inserted[0].Spec != o.SeedSpec() {
		t.Fatalf("seeded = ids:%v inserted:%+v, want spec %q", ids, hooks.inserted, o.SeedSpec())
	}
	var marker struct {
		Spec string `json:"spec"`
	}
	if ok, err := st.Setting(t.Context(), "extension_official_market", &marker); err != nil || !ok || marker.Spec != o.SeedSpec() {
		t.Fatalf("marker = %+v (ok=%v err=%v), want %q", marker, ok, err, o.SeedSpec())
	}
}

func TestRunSeedsCanonicalSpecWhenNoLegacySpecsConfigured(t *testing.T) {
	key := testKey(t)
	o := extension.OfficialMarket{
		Spec:       "github:example/persona@catalog",
		SigningKey: key,
	}
	withOfficial(t, o)
	st := newMemStore()
	hooks := &captureHooks{}
	ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
		map[string]extension.MarketRecord{}, hooks)
	if err != nil {
		t.Fatal(err)
	}
	wantSpec, _ := extension.ParseMarket(o.Spec)
	wantID := extension.MarketID(wantSpec)
	if len(ids) != 1 || ids[0] != wantID || len(hooks.inserted) != 1 || hooks.inserted[0].Spec != o.Spec {
		t.Fatalf("seeded = ids:%v inserted:%+v, want spec %q", ids, hooks.inserted, o.Spec)
	}
}

func TestRunRotatesApprovedPinOnLegacyRowWhileKeepingSpec(t *testing.T) {
	oldKey, newKey := testKey(t), testKey(t)
	o := extension.OfficialMarket{
		Spec:                "github:example/persona@catalog",
		LegacySpecs:         []string{"github:example/persona-extensions"},
		SigningKey:          newKey,
		PreviousSigningKeys: []string{oldKey},
	}
	withOfficial(t, o)
	st := newMemStore()
	rec := extension.MarketRecord{
		ID:          "legacy-id",
		Spec:        "github:example/persona-extensions",
		TokenSealed: "sealed-tok",
		SigningKey:  oldKey,
	}
	st.markets[rec.ID] = rec
	hooks := &captureHooks{}
	ids, err := Run(t.Context(), o, "extension_official_market", "", "pin rotated", st,
		map[string]extension.MarketRecord{rec.ID: rec}, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "legacy-id" || len(hooks.cleared) != 1 || !hooks.cleared[0] {
		t.Fatalf("rotation = ids:%v cleared:%v", ids, hooks.cleared)
	}
	got := st.markets["legacy-id"]
	if got.Spec != "github:example/persona-extensions" || got.SigningKey != newKey ||
		got.TokenSealed != "sealed-tok" || got.Signature.State != extension.SigKeyChanged {
		t.Fatalf("persisted rotated record = %+v", got)
	}
}
