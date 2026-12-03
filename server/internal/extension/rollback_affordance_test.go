package extension

import (
	"testing"
)

// TestRollbackTargetForAffordance pins the server-computed rollback affordance to the exact
// acceptance of Registry.Rollback. The web admin gates its Roll back button on this detail field
// instead of inferring it from PreviousVersion, which is empty in the anchor-less built-in
// predecessor state even though rollback succeeds (#21926, Observation 4 of #16263).
func TestRollbackTargetForAffordance(t *testing.T) {
	ctx := t.Context()
	b := dormantBuiltin(t, nil)
	store := newMemStore()
	dir := t.TempDir()
	official := officialTestMarket(t)

	withModule := moduleBuild(t, dir, store, b, false)

	// Built-in 9.0.0 handed over to the official package 1.0.0: the row is anchored to the
	// built-in (PreviousVersion/PreviousOrigin) and the built-in is yielded by this build.
	pv, err := official.preview(t, withModule, dormantID, dormantManifest("1.0.0", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := withModule.UpgradePlan(ctx, dormantID, pv.ID, pv.Digest, nil, "test"); err != nil {
		t.Fatal(err)
	}
	anchored := withModule.Snapshot(dormantID)
	if got, ok := withModule.RollbackTargetFor(anchored); !ok || !got.Builtin || got.Version != "9.0.0" {
		t.Fatalf("anchored hand-off target = %+v ok=%v, want builtin 9.0.0", got, ok)
	}

	// A package-to-package upgrade replaces the built-in anchor with the immediate previous
	// package version: rollback restores package 1.0.0, not the built-in.
	pv, err = official.preview(t, withModule, dormantID, dormantManifest("2.0.0", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := withModule.Upgrade(ctx, dormantID, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	upgraded := withModule.Snapshot(dormantID)
	if got, ok := withModule.RollbackTargetFor(upgraded); !ok || got.Builtin || got.Version != "1.0.0" {
		t.Fatalf("package upgrade target = %+v ok=%v, want previous package 1.0.0", got, ok)
	}

	// On a build without the built-in, rolling 2.0.0 back to 1.0.0 drops the anchor: the row
	// is anchor-less (PreviousVersion/PreviousOrigin empty, BuiltinPredecessor still verified)
	// but this registry has no yielded built-in, so Rollback cannot reach the built-in and the
	// affordance must say unavailable (the second Rollback in the cross-build test fails too).
	without := moduleBuild(t, dir, store, nil, false)
	if _, err := without.Rollback(ctx, dormantID, "test"); err != nil {
		t.Fatal(err)
	}
	anchorlessNoBuiltin := without.Snapshot(dormantID)
	if anchorlessNoBuiltin.Record.PreviousVersion != "" || anchorlessNoBuiltin.Record.PreviousOrigin != "" {
		t.Fatalf("expected the anchor dropped, got %+v", anchorlessNoBuiltin.Record)
	}
	if got, ok := without.RollbackTargetFor(anchorlessNoBuiltin); ok {
		t.Fatalf("anchor-less row on a build without the built-in must not offer rollback, got %+v", got)
	}

	// Back on a build that ships the built-in, Load yields it again: the anchor-less row now
	// offers rollback to the compiled-in 9.0.0, and the same target is what Rollback restores.
	again := moduleBuild(t, dir, store, b, false)
	anchorless := again.Snapshot(dormantID)
	if got, ok := again.RollbackTargetFor(anchorless); !ok || !got.Builtin || got.Version != "9.0.0" {
		t.Fatalf("anchor-less with yielded built-in target = %+v ok=%v, want builtin 9.0.0", got, ok)
	}
	back, err := again.Rollback(ctx, dormantID, "test")
	if err != nil {
		t.Fatalf("the affordance promised a rollback that failed: %v", err)
	}
	if back.Record.Source != SourceBuiltin || back.Record.Version != "9.0.0" {
		t.Fatalf("rollback restored %s %s, want builtin 9.0.0", back.Record.Source, back.Record.Version)
	}

	// After the rollback the snapshot is the built-in itself: no rollback affordance.
	if got, ok := again.RollbackTargetFor(again.Snapshot(dormantID)); ok {
		t.Fatalf("a built-in source must not offer rollback, got %+v", got)
	}

	// A nil snapshot and a fresh installed package with no previous version offer nothing.
	if _, ok := again.RollbackTargetFor(nil); ok {
		t.Fatal("nil snapshot must not offer rollback")
	}
	fresh := moduleBuild(t, t.TempDir(), newMemStore(), nil, false)
	pv, err = official.preview(t, fresh, "", dormantManifest("1.0.0", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if got, ok := fresh.RollbackTargetFor(fresh.Snapshot(dormantID)); ok {
		t.Fatalf("fresh install with no previous version must not offer rollback, got %+v", got)
	}
}
