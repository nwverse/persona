package db

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// From the tables of v0.28.0, the release that has owners without their extension: the rows there are stay as they were,
// and that release's own statements go on working after the update, as they must when it runs beside or after this one.
func TestMigrateCapabilityOwnerExtension(t *testing.T) {
	const released = 20261227133000 // the last manager migration of v0.28.0
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v <= released }, nil)); err != nil {
		t.Fatal(err)
	}
	savedExt := func() (id string) {
		t.Helper()
		if err := d.pool.QueryRow(ctx, `SELECT extension_id FROM capability_owners WHERE capability = $1`, larksyncwire.CapabilitySync).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	at := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	if _, err := d.pool.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation, updated_at) VALUES ($1, 'builtin', 3, $2)`, larksyncwire.CapabilitySync, at); err != nil {
		t.Fatal(err)
	}
	if err := d.migrateFrom(ctx, buildOf(t, func(int64) bool { return true }, nil)); err != nil {
		t.Fatal(err)
	}
	was := capabilitywire.Tenure{Owner: capabilitywire.OwnerBuiltin, Generation: 3}
	var updated time.Time
	if err := d.pool.QueryRow(ctx, `SELECT updated_at FROM capability_owners`).Scan(&updated); err != nil || !updated.Equal(at) {
		t.Fatalf("the row was written at %s, %v", updated, err)
	}
	if now, err := d.CapabilityTenure(ctx, larksyncwire.CapabilitySync); err != nil || now != was || savedExt() != "" {
		t.Fatalf("%+v, %v", now, err)
	}

	theirs, err := d.ChangeCapabilityOwner(ctx, larksyncwire.CapabilitySync, was, capabilitywire.OwnerExtension, "example", func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	// v0.28.0 takes it back: it does not know the column and leaves the id behind.
	tag, err := d.pool.Exec(ctx, `UPDATE capability_owners SET owner = $2, generation = $3, updated_at = now()
			WHERE capability = $1 AND owner <> $2 AND generation = $4`, larksyncwire.CapabilitySync, "builtin", theirs.Generation+1, theirs.Generation)
	if err != nil || tag.RowsAffected() != 1 || savedExt() != "example" {
		t.Fatalf("taken back by v0.28.0: %v, %v", tag, err)
	}
	ours := capabilitywire.Tenure{Owner: capabilitywire.OwnerBuiltin, Generation: theirs.Generation + 1}
	if now, err := d.CapabilityTenure(ctx, larksyncwire.CapabilitySync); err != nil || now != ours {
		t.Fatalf("what it left behind counts: %+v, %v", now, err)
	}
	// And the first row, which it adds when the sync never changed hands.
	if _, err := d.pool.Exec(ctx, `DELETE FROM capability_owners`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, $3)
			ON CONFLICT (capability) DO NOTHING`, larksyncwire.CapabilitySync, "builtin", 1); err != nil {
		t.Fatal(err)
	}
	if now, err := d.CapabilityTenure(ctx, larksyncwire.CapabilitySync); err != nil || now != capabilitywire.FirstTenure() {
		t.Fatalf("%+v, %v", now, err)
	}
}
