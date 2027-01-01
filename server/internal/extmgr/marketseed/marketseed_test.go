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
	failSpec string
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
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.settings[key] = b
	return nil
}

func (s *memStore) PutExtensionMarket(_ context.Context, rec extension.MarketRecord) error {
	if s.failSpec != "" && rec.Spec == s.failSpec {
		return errors.New("synthetic write failure")
	}
	s.markets[rec.ID] = rec
	return nil
}

type captureHooks struct {
	t        *testing.T
	updated  []extension.MarketRecord
	inserted []extension.MarketRecord
}

func (h *captureHooks) RecordUpdated(rec extension.MarketRecord, clearIndex bool) {
	if clearIndex {
		h.t.Error("spec migration unexpectedly cleared cached index")
	}
	h.updated = append(h.updated, rec)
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

func TestRunMigratesLegacySpecInPlacePreservingIDTokenAndAddedAt(t *testing.T) {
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

	hooks := &captureHooks{t: t}
	ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
		map[string]extension.MarketRecord{legacyID: rec}, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != legacyID {
		t.Fatalf("refresh ids = %v, want [%s]", ids, legacyID)
	}
	if len(hooks.updated) != 1 || hooks.updated[0].Spec != o.Spec || hooks.updated[0].ID != legacyID ||
		hooks.updated[0].TokenSealed != "sealed-token-blob" || !hooks.updated[0].AddedAt.Equal(addedAt) {
		t.Fatalf("updated record = %+v", hooks.updated)
	}
	got := st.markets[legacyID]
	if got.Spec != o.Spec || got.TokenSealed != "sealed-token-blob" {
		t.Fatalf("persisted record = %+v", got)
	}
	var marker struct {
		Spec string `json:"spec"`
	}
	if ok, err := st.Setting(t.Context(), "extension_official_market", &marker); err != nil || !ok || marker.Spec != o.Spec {
		t.Fatalf("marker = %+v (ok=%v err=%v)", marker, ok, err)
	}
}

func TestRunRespectsLegacyRemovalWithoutReAdding(t *testing.T) {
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
	if ok, err := st.Setting(t.Context(), "extension_official_market", &marker); err != nil || !ok || marker.Spec != o.Spec {
		t.Fatalf("marker = %+v (ok=%v err=%v)", marker, ok, err)
	}
}

func TestRunWriteFailureIsRetryableAndAvoidsDuplicateCurrentSpec(t *testing.T) {
	key := testKey(t)
	o := extension.OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  key,
	}
	withOfficial(t, o)

	t.Run("retryable write failure", func(t *testing.T) {
		st := newMemStore()
		st.failSpec = o.Spec
		rec := extension.MarketRecord{ID: "old-id", Spec: "github:example/persona-extensions", SigningKey: key}
		st.markets[rec.ID] = rec
		if _, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
			map[string]extension.MarketRecord{rec.ID: rec}, nil); err == nil {
			t.Fatal("expected error on failed migration write")
		}
		if st.markets[rec.ID].Spec != "github:example/persona-extensions" {
			t.Fatalf("failed write mutated persisted spec: %+v", st.markets[rec.ID])
		}
		st.failSpec = ""
		if ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
			map[string]extension.MarketRecord{rec.ID: rec}, nil); err != nil || len(ids) != 1 || st.markets[rec.ID].Spec != o.Spec {
			t.Fatalf("retry failed: ids=%v err=%v rec=%+v", ids, err, st.markets[rec.ID])
		}
	})

	t.Run("does not create duplicate spec when current official already exists", func(t *testing.T) {
		st := newMemStore()
		cur := extension.MarketRecord{ID: "cur-id", Spec: o.Spec, SigningKey: key}
		old := extension.MarketRecord{ID: "old-id", Spec: "github:example/persona-extensions", SigningKey: key}
		st.markets[cur.ID], st.markets[old.ID] = cur, old
		ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
			map[string]extension.MarketRecord{cur.ID: cur, old.ID: old}, nil)
		if err != nil || len(ids) != 0 {
			t.Fatalf("unexpected migration: ids=%v err=%v", ids, err)
		}
		if st.markets[old.ID].Spec != "github:example/persona-extensions" {
			t.Fatalf("legacy row was overwritten with duplicate spec: %+v", st.markets[old.ID])
		}
	})
}

func TestRunSeedsFreshOfficialMarketWithCatalogBranch(t *testing.T) {
	key := testKey(t)
	o := extension.OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  key,
	}
	withOfficial(t, o)
	st := newMemStore()
	hooks := &captureHooks{t: t}
	ids, err := Run(t.Context(), o, "extension_official_market", "", "rotated", st,
		map[string]extension.MarketRecord{}, hooks)
	if err != nil {
		t.Fatal(err)
	}
	wantSpec, _ := extension.ParseMarket(o.Spec)
	wantID := extension.MarketID(wantSpec)
	if len(ids) != 1 || ids[0] != wantID || len(hooks.inserted) != 1 || hooks.inserted[0].Spec != o.Spec {
		t.Fatalf("seeded = ids:%v inserted:%+v", ids, hooks.inserted)
	}
}

func TestRunLegacyMigrationCombinedWithApprovedPinRotation(t *testing.T) {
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
	var cleared bool
	hooks := &rotationHooks{onUpdate: func(_ extension.MarketRecord, clear bool) {
		if clear {
			cleared = true
		}
	}}
	ids, err := Run(t.Context(), o, "extension_official_market", "", "pin rotated", st,
		map[string]extension.MarketRecord{rec.ID: rec}, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "legacy-id" || !cleared {
		t.Fatalf("combined migration+rotation = ids:%v cleared:%v", ids, cleared)
	}
	got := st.markets["legacy-id"]
	if got.Spec != o.Spec || got.SigningKey != newKey || got.TokenSealed != "sealed-tok" ||
		got.Signature.State != extension.SigKeyChanged {
		t.Fatalf("persisted combined record = %+v", got)
	}
}

type rotationHooks struct {
	onUpdate func(extension.MarketRecord, bool)
}

func (h *rotationHooks) RecordUpdated(rec extension.MarketRecord, clearIndex bool) {
	if h.onUpdate != nil {
		h.onUpdate(rec, clearIndex)
	}
}
func (h *rotationHooks) RecordInserted(extension.MarketRecord) {}
