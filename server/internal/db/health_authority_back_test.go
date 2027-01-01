package db

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// releasedGuardCount is what a build released before health_offline_snapshots counts as it starts, word for word. That
// build stops with "installed %d of %d triggers" unless it is releasedGuards.
const releasedGuardCount = `SELECT count(*) FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND t.tgname LIKE 'health_authority_%_guard'
		AND t.tgname NOT IN ('health_authority_row_guard', 'health_authority_no_truncate')
		AND NOT t.tgisinternal`

// releasedGuards: two for each of that build's twelve tables, and two on settings.
const releasedGuards = 26

func TestAnOlderBuildStartsOnTheGuardsOfThisOne(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	count := func() (n int) {
		t.Helper()
		if err := d.pool.QueryRow(ctx, releasedGuardCount).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != releasedGuards {
		t.Fatalf("an older build finds %d guards and stops: it wants %d", n, releasedGuards)
	}
	// A database guarded under the older names, which a build without this rule left, is put right by a start.
	if _, err := d.pool.Exec(ctx, `CREATE TRIGGER health_authority_health_offline_snapshots_guard
		BEFORE INSERT OR UPDATE OR DELETE ON health_offline_snapshots FOR EACH ROW EXECUTE FUNCTION health_authority_write_guard_v3();
		CREATE TRIGGER health_authority_health_offline_snapshots_truncate_guard
		BEFORE TRUNCATE ON health_offline_snapshots FOR EACH STATEMENT EXECUTE FUNCTION health_authority_truncate_guard()`); err != nil {
		t.Fatal(err)
	}
	if err := d.InstallHealthAuthorityGuards(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != releasedGuards {
		t.Fatalf("after a second start an older build finds %d guards, want %d", n, releasedGuards)
	}
	if err := d.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(healthLegacyTables) - len(healthLaterTables); 2*n+2 != releasedGuards {
		t.Errorf("%d tables carry the older names: a table added since belongs in healthLaterTables", n)
	}
	for _, table := range healthLaterTables {
		if !slices.Contains(healthLegacyTables, table) {
			t.Errorf("%s is not guarded", table)
		}
	}
}

// The names are different, the guard is not: a disabled one stops a start, and a frozen authority closes TRUNCATE. The
// blocked writes are TestHealthAuthorityAllLegacyWritesBlockedOutsideLegacy's, which has these tables too.
func TestALaterHealthTableIsGuardedLikeTheOthers(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	for _, table := range healthLaterTables {
		for _, name := range []string{healthTriggerName(table), healthTruncateTriggerName(table)} {
			on, id := pgx.Identifier{table}.Sanitize(), pgx.Identifier{name}.Sanitize()
			if _, err := d.pool.Exec(ctx, `ALTER TABLE `+on+` DISABLE TRIGGER `+id); err != nil {
				t.Fatal(err)
			}
			if d.CheckHealthAuthorityStartup(ctx) == nil {
				t.Errorf("a start goes on without %s", name)
			}
			if _, err := d.pool.Exec(ctx, `ALTER TABLE `+on+` ENABLE TRIGGER `+id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := d.CheckHealthAuthorityStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for _, table := range healthLaterTables {
		if _, err := d.pool.Exec(ctx, `TRUNCATE `+pgx.Identifier{table}.Sanitize()); err == nil || !strings.Contains(err.Error(), "health legacy TRUNCATE is closed") {
			t.Errorf("TRUNCATE on %s was not blocked by its guard: %v", table, err)
		}
	}
}

// A snapshot's pg_dump can hold ACCESS SHARE on every table for minutes, and the manager starts again during it. A
// statement that wants ACCESS EXCLUSIVE waits for all of that even when it changes nothing (DROP TRIGGER IF EXISTS,
// ALTER TABLE ... IF NOT EXISTS), and every reader queues behind it.
func TestManagerStartsWhileADumpHoldsItsTables(t *testing.T) {
	d, ctx := open(t), t.Context()
	lease := enableHealthAuthorityForTest(t, d)
	dump, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer dump.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := dump.Exec(ctx, `DO $$ DECLARE target text; BEGIN
		FOR target IN SELECT format('%I.%I', schemaname, tablename) FROM pg_tables WHERE schemaname = current_schema() LOOP
			EXECUTE 'LOCK TABLE ' || target || ' IN ACCESS SHARE MODE';
		END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	// The migration connection drops the pool's own lock_timeout, so bound the whole start as well.
	start, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	again, err := Open(start, os.Getenv("PERSONA_TEST_DATABASE_URL"), AllSets,
		WithSessionTimeouts(time.Minute, 300*time.Millisecond))
	if err != nil {
		t.Fatalf("open waited for the dump: %v", err)
	}
	defer again.Close()
	again.SetWriterLease(lease)
	if err := again.EnableHealthAuthority(start); err != nil {
		t.Fatalf("the Health guards waited for the dump: %v", err)
	}
	if err := again.CheckHealthAuthorityStartup(start); err != nil {
		t.Fatal(err)
	}
	if err := again.PutSetting(start, "fixture.during_dump", "written"); err != nil {
		t.Fatal(err)
	}
	var got string
	if ok, err := again.Setting(start, "fixture.during_dump", &got); err != nil || !ok || got != "written" {
		t.Fatalf("setting = %q, %t, %v", got, ok, err)
	}
}
