package extension

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"pgregory.net/rapid"
)

// AutoAdoptPlan takes a row over only when it is there, on, granted all the package asks for, and no uninstalled
// generation left settings in its slot; the explicit install keeps its own rule. Each refusal writes nothing.
func TestAutoAdoptPlan(t *testing.T) {
	more := func(m map[string]any) {
		m["permissions"] = map[string]any{"network": []any{"more.example.com"}}
	}
	plain := func(m map[string]any) { delete(m, "permissions") }
	for _, tc := range []struct {
		name          string
		row, on, kept bool
		pkg           func(map[string]any)
		auto          error
	}{
		{"on and nothing more", true, true, false, plain, nil},
		{"asks for more", true, true, false, more, ErrIdentity},
		{"off", true, false, false, plain, ErrIdentity},
		{"settings an uninstall left", true, true, true, plain, ErrIdentity},
		{"no row", false, true, false, plain, ErrIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, store, dir := t.Context(), newMemStore(), t.TempDir()
			if tc.row {
				b := moduleBuild(t, dir, store, dormantBuiltin(t, nil), false)
				ownerChoices(t, b)
				if err := b.SetEnabled(ctx, dormantID, tc.on, "test"); err != nil {
					t.Fatal(err)
				}
			}
			r := moduleBuild(t, dir, store, nil, false)
			r.store = &retainedMemStore{memStore: store, kept: tc.kept}
			if p := r.Orphan(dormantID); (p != nil) != tc.row || len(r.Orphans()) != map[bool]int{true: 1}[tc.row] || tc.row && p.Record.Enabled != tc.on {
				t.Fatalf("orphan = %+v", p)
			}
			rows, secrets := storeState(store)
			pv, err := officialTestMarket(t).preview(t, r, "", dormantManifest("9.0.0", tc.pkg))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.AutoAdoptPlan(ctx, pv.ID, "", "test"); err == nil {
				t.Fatal("adopted without the digest")
			}
			p, err := r.AutoAdoptPlan(ctx, pv.ID, pv.Digest, "test")
			if !errors.Is(err, tc.auto) {
				t.Fatalf("err = %v, want %v", err, tc.auto)
			}
			if tc.auto != nil {
				unchanged(t, r, store, rows, secrets)
				if tc.row && !tc.kept { // the owner can still confirm it
					if p, err := r.InstallPlan(ctx, pv.ID, pv.Digest, nil, "test"); err != nil || p.Record.Enabled != tc.on || !p.Record.VerifiedLegacyDataOwner() {
						t.Fatalf("confirmed: %+v, %v", p, err)
					}
				}
				return
			}
			if !p.Record.VerifiedLegacyDataOwner() || !p.Record.InstalledAt.Equal(rows[dormantID].InstalledAt) || r.Orphan(dormantID) != nil {
				t.Fatalf("adopted %+v", p.Record)
			}
		})
	}
}

// A retired entry that reserves its orphan takeover for explicit owner
// confirmation is refused by the unattended AutoAdoptPlan even when the row is
// on, the package asks for nothing more and the slot is clean. The manual
// InstallPlan path is unchanged and still adopts it.
func TestAutoAdoptPlanRefusesConsentMarkedRetiredBuiltin(t *testing.T) {
	saveRetiredBuiltins(t)
	// adoptDormant reads only the marker for held.ID; the frozen manifest bytes
	// are not parsed on this branch.
	SetRetiredBuiltins(map[string]RetiredBuiltin{
		dormantID: NewRetiredBuiltin(json.RawMessage(`{"id":"` + dormantID + `"}`)).WithConsentRequired(),
	}, func(string) bool { return false })

	ctx, store, dir := t.Context(), newMemStore(), t.TempDir()
	b := moduleBuild(t, dir, store, dormantBuiltin(t, nil), false)
	ownerChoices(t, b)
	if err := b.SetEnabled(ctx, dormantID, true, "test"); err != nil {
		t.Fatal(err)
	}
	r := moduleBuild(t, dir, store, nil, false)
	if p := r.Orphan(dormantID); p == nil {
		t.Fatal("expected an orphan row")
	}
	rows, secrets := storeState(store)
	pv, err := officialTestMarket(t).preview(t, r, "", dormantManifest("9.0.0", func(m map[string]any) { delete(m, "permissions") }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.AutoAdoptPlan(ctx, pv.ID, pv.Digest, "test"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("AutoAdoptPlan err = %v, want ErrIdentity", err)
	}
	unchanged(t, r, store, rows, secrets)
	if p, err := r.InstallPlan(ctx, pv.ID, pv.Digest, nil, "test"); err != nil || p.Record.Source != SourceInstalled {
		t.Fatalf("manual install must still adopt the consent-marked orphan: %+v, %v", p, err)
	}
}

// A row of a module that is switched off, or of a built-in this build has, is no orphan.
func TestOrphanIsOnlyALeftover(t *testing.T) {
	for name, tc := range map[string]struct{ builtin, off bool }{"module off": {false, true}, "built in": {true, false}} {
		store, dir := newMemStore(), t.TempDir()
		b := dormantBuiltin(t, nil)
		ownerChoices(t, moduleBuild(t, dir, store, b, false))
		if !tc.builtin {
			b = nil
		}
		if p := moduleBuild(t, dir, store, b, tc.off).Orphan(dormantID); p != nil {
			t.Fatalf("%s: %+v", name, p.Record)
		}
	}
}

// OffersEvery holds exactly when every needed contribution is among the offered ones.
func TestOffersEvery(t *testing.T) {
	ids := []string{"a", "b", "c"}
	rapid.Check(t, func(rt *rapid.T) {
		offered := rapid.SliceOfDistinct(rapid.SampledFrom(ids), rapid.ID[string]).Draw(rt, "offered")
		needed := rapid.SliceOfDistinct(rapid.SampledFrom(ids), rapid.ID[string]).Draw(rt, "needed")
		have, want := map[string]bool{}, true
		items := []UIItem{}
		for _, id := range offered {
			have[id] = true
			items = append(items, UIItem{ID: id, Title: id, Placement: "extension_page"})
		}
		for _, id := range needed {
			want = want && have[id]
		}
		raw, err := json.Marshal(items)
		if err != nil {
			rt.Fatal(err)
		}
		if got := OffersEvery(map[string][]string{"ui": needed}, &Manifest{Contributes: map[string]json.RawMessage{"ui": raw}}); got != want {
			rt.Fatalf("offers = %v, want %v", got, want)
		}
	})
}

type retainedMemStore struct {
	*memStore
	kept bool
}

func (s *retainedMemStore) RetainedSlotExists(context.Context, string) (bool, error) {
	return s.kept, nil
}
