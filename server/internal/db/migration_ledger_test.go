package db

import (
	"context"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestStartupCompatibilityRefusesBeforeSchemaWrites(t *testing.T) {
	t.Parallel()
	current := CurrentCompatibility(HubMigrationTrack())
	next := current
	generation := int64(BaselineGeneration + 1)
	next.Read, next.Write = GenerationRange{generation, generation}, GenerationRange{generation, generation}
	for _, tc := range []struct {
		status, setup string
		policy        CompatibilityPolicy
	}{
		{"untracked", `CREATE TABLE legacy_items (id int)`, current},
		{"too_new", `CREATE TABLE schema_migrations (version integer PRIMARY KEY, name text, part text);
			INSERT INTO schema_migrations VALUES (-2, 'upgrade:split-example', 'upgrade:hub')`, current},
		{"too_old", `CREATE TABLE legacy_items (id int);
			CREATE TABLE schema_migrations (version integer PRIMARY KEY, name text);
			INSERT INTO schema_migrations VALUES (419, '0419_managers.sql')`, next},
	} {
		t.Run(tc.status, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			url := freshDatabase(t)
			conn, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			if _, err := conn.Exec(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			before := startupDatabaseSnapshot(t, conn)
			d, err := Open(ctx, url, HubSet, WithMigrationCompatibility(tc.policy))
			if err == nil {
				d.Close()
				t.Fatal("incompatible Hub opened the database")
			}
			if !errors.Is(err, ErrUnsupportedGeneration) || !strings.Contains(err.Error(), ": "+tc.status+",") {
				t.Fatalf("Open returned %v, want %s compatibility refusal", err, tc.status)
			}
			if after := startupDatabaseSnapshot(t, conn); after != before {
				t.Fatalf("startup changed a refused database:\n before: %+v\n after: %+v", before, after)
			}
		})
	}
}

// Snapshot the fixture's schema and every ledger row, including the legacy layout before a part column exists.
func startupDatabaseSnapshot(t *testing.T, conn *pgx.Conn) (snapshot struct{ schema, ledger string }) {
	t.Helper()
	var hasLedger bool
	if err := conn.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'relations', (SELECT jsonb_agg(ROW(c.relname, c.relkind) ORDER BY c.relname)
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public'),
		'columns', (SELECT jsonb_agg(to_jsonb(c) ORDER BY c.table_name, c.ordinal_position)
			FROM information_schema.columns c WHERE c.table_schema = 'public'),
		'constraints', (SELECT jsonb_agg(pg_get_constraintdef(c.oid) ORDER BY c.conrelid, c.conname)
			FROM pg_constraint c WHERE c.connamespace = 'public'::regnamespace),
		'indexes', (SELECT jsonb_agg(indexdef ORDER BY indexname) FROM pg_indexes WHERE schemaname = 'public')
	)::text, to_regclass('public.schema_migrations') IS NOT NULL`).Scan(&snapshot.schema, &hasLedger); err != nil {
		t.Fatal(err)
	}
	if hasLedger {
		if err := conn.QueryRow(t.Context(), `SELECT coalesce(jsonb_agg(to_jsonb(m) ORDER BY to_jsonb(m))::text, '[]')
			FROM public.schema_migrations m`).Scan(&snapshot.ledger); err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}

type migrationLedgerCheck struct {
	policy     CompatibilityPolicy
	status     string
	generation int64
	latest     int64
	readable   bool
	writable   bool
	missing    []string
}

func assertLedgerCompatibility(t *testing.T, ledger MigrationLedger, want migrationLedgerCheck) {
	t.Helper()
	got, err := ledger.Classify(want.policy)
	if err != nil || got.Status.String() != want.status || got.Generation != want.generation ||
		got.LatestMigration != want.latest || got.Readable != want.readable || got.Writable != want.writable ||
		!slices.Equal(got.MissingMigrations, want.missing) {
		t.Errorf("%s compatibility = %+v, %v. Want %+v", want.policy.Track, got, err, want)
	}
}

func TestClassifyMigrationLedger(t *testing.T) {
	t.Parallel()
	hub, manager := HubMigrationTrack(), ManagerMigrationTrack()
	withMilestones := func(track MigrationTrack, names ...string) CompatibilityPolicy {
		p := CurrentCompatibility(track)
		p.RequiredMigrations = names
		return p
	}
	row := func(track MigrationTrack, name string) schemaRecord {
		return schemaRecord{name: name, part: pgtype.Text{String: track.String(), Valid: true}}
	}
	for _, tc := range []struct {
		name   string
		ledger MigrationLedger
		checks []migrationLedgerCheck
	}{
		{"fresh", MigrationLedger{records: schemaRecords{}}, []migrationLedgerCheck{
			{CurrentCompatibility(hub), "fresh", 1, 0, true, true, nil},
		}},
		{"NULL at and after the split", MigrationLedger{records: schemaRecords{
			419: {{name: "0419_managers.sql"}},
			421: {{name: "0421_machine_usage.sql"}},
			424: {{name: "0424_device_relay_error.sql"}},
		}}, []migrationLedgerCheck{
			{withMilestones(hub, "0419_managers.sql"), "compatible", 1, 424, true, true, nil},
			{withMilestones(hub, "0421_hub_settings.sql"), "too_old", 1, 424, false, false, []string{"0421_hub_settings.sql"}},
			{withMilestones(hub, "0421_machine_usage.sql"), "too_old", 1, 424, false, false, []string{"0421_machine_usage.sql"}},
			{withMilestones(manager, "0421_machine_usage.sql"), "compatible", 1, 421, true, true, nil},
			{withMilestones(manager, "0424_device_relay_error.sql"), "too_old", 1, 421, false, false, []string{"0424_device_relay_error.sql"}},
		}},
		{"same version, different tracks and files", MigrationLedger{records: schemaRecords{
			421: {row(hub, "0421_hub_settings.sql"), row(manager, "0421_machine_usage.sql")},
		}}, []migrationLedgerCheck{
			{withMilestones(hub, "0421_hub_settings.sql"), "compatible", 1, 421, true, true, nil},
			{withMilestones(manager, "0421_machine_usage.sql"), "compatible", 1, 421, true, true, nil},
			{withMilestones(manager, "0421_hub_settings.sql"), "too_old", 1, 421, false, false, []string{"0421_hub_settings.sql"}},
		}},
		{"historical renumbers including a timestamp", MigrationLedger{records: schemaRecords{
			492: {row(hub, "0492_client_password.sql"), row(manager, "0492_agent_shares.sql")},
			520: {row(manager, "0520_task_workspaces.sql")},
		}}, []migrationLedgerCheck{
			{withMilestones(hub, "0505_client_password.sql"), "compatible", 1, 505, true, true, nil},
			{withMilestones(manager, "0492_agent_shares.sql", "20261119163935_task_workspaces.sql"), "compatible", 1, 20261119163935, true, true, nil},
			{withMilestones(manager, "0520_task_workspaces.sql"), "too_old", 1, 20261119163935, false, false, []string{"0520_task_workspaces.sql"}},
		}},
		{"a high version cannot satisfy a missing milestone", MigrationLedger{records: schemaRecords{
			20261119163935: {row(manager, "20261119163935_task_workspaces.sql")},
		}}, []migrationLedgerCheck{
			{withMilestones(manager, "0428_manager_moved.sql"), "too_old", 1, 20261119163935, false, false, []string{"0428_manager_moved.sql"}},
		}},
		{"future additive migration", MigrationLedger{records: schemaRecords{
			20400101000000: {row(hub, "20400101000000_add_column.sql")},
		}}, []migrationLedgerCheck{
			{CurrentCompatibility(hub), "compatible_ahead", 1, 20400101000000, true, true, nil},
		}},
		{"bidirectional generation windows", MigrationLedger{
			records:  schemaRecords{421: {row(hub, "0421_hub_settings.sql"), row(manager, "0421_machine_usage.sql")}},
			receipts: map[MigrationTrack][]MigrationReceipt{manager: {{Track: manager, UnitID: "split-example", Generation: 2}}},
		}, []migrationLedgerCheck{
			{CurrentCompatibility(hub), "compatible", 1, 421, true, true, nil},
			{CurrentCompatibility(manager), "too_new", 2, 421, false, false, nil},
			{CompatibilityPolicy{Track: manager, Read: GenerationRange{1, 2}, Write: GenerationRange{1, 1}}, "too_new", 2, 421, true, false, nil},
			{CompatibilityPolicy{Track: manager, Read: GenerationRange{1, 2}, Write: GenerationRange{2, 2}}, "compatible", 2, 421, true, true, nil},
			{CompatibilityPolicy{Track: hub, Read: GenerationRange{2, 2}, Write: GenerationRange{2, 2}}, "too_old", 1, 421, false, false, nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.ledger.normalizeRenumbered()
			for _, want := range tc.checks {
				assertLedgerCompatibility(t, tc.ledger, want)
			}
		})
	}
}

func TestReadMigrationLedgerWithReadOnlyRole(t *testing.T) {
	t.Parallel()
	hub := HubMigrationTrack()
	legacy := CurrentCompatibility(hub)
	legacy.RequiredMigrations = []string{"0419_managers.sql", "0505_client_password.sql"}
	role := newLedgerReader(t)
	for _, tc := range []struct {
		name, setup string
		grant       bool
		sqlState    string
		want        migrationLedgerCheck
	}{
		{"data outside the role's search path", `CREATE SCHEMA private_data; CREATE TABLE private_data.items (id int)`, false, "",
			migrationLedgerCheck{CurrentCompatibility(ManagerMigrationTrack()), "untracked", 1, 0, false, false, nil}},
		{"legacy integer ledger without part", `CREATE TABLE schema_migrations (version int PRIMARY KEY, name text);
			INSERT INTO schema_migrations VALUES (419, '0419_managers.sql'), (492, '0492_client_password.sql')`, true, "",
			migrationLedgerCheck{legacy, "compatible", 1, 505, true, true, nil}},
		{"ledger SELECT denied", `CREATE TABLE schema_migrations (version bigint, name text, part text)`, false, "42501", migrationLedgerCheck{}},
		{"malformed ledger", `CREATE TABLE schema_migrations (version bigint, part text)`, true, "42703", migrationLedgerCheck{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			ownerURL := freshDatabase(t)
			owner, err := pgx.Connect(ctx, ownerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close(context.Background())
			if _, err := owner.Exec(ctx, `REVOKE CREATE ON SCHEMA public FROM PUBLIC`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			if tc.grant {
				if _, err := owner.Exec(ctx, `GRANT SELECT ON schema_migrations TO `+pgx.Identifier{role}.Sanitize()); err != nil {
					t.Fatal(err)
				}
			}
			readerURL, err := url.Parse(ownerURL)
			if err != nil {
				t.Fatal(err)
			}
			readerURL.User = url.UserPassword(role, ledgerReaderPassword)
			d, err := Attach(ctx, readerURL.String(), AllSets)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			var user string
			var canCreate bool
			if err := d.QueryRow(ctx, `SELECT current_user, has_schema_privilege(current_user, 'public', 'CREATE')`).Scan(&user, &canCreate); err != nil || user != role || canCreate {
				t.Fatalf("reader role %q, CREATE = %t, error = %v", user, canCreate, err)
			}
			if tc.grant {
				var canWrite bool
				if err := d.QueryRow(ctx, `SELECT has_table_privilege(current_user, 'schema_migrations', 'INSERT, UPDATE, DELETE, TRUNCATE')`).Scan(&canWrite); err != nil || canWrite {
					t.Fatalf("ledger write privileges = %t, error = %v", canWrite, err)
				}
			}
			ledger, err := ReadMigrationLedger(ctx, d)
			if tc.sqlState != "" {
				var pe *pgconn.PgError
				if !errors.As(err, &pe) || pe.Code != tc.sqlState {
					t.Fatalf("ledger read error = %v, want SQLSTATE %s", err, tc.sqlState)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertLedgerCompatibility(t, ledger, tc.want)
		})
	}
}

func TestReadMigrationLedgerRequiresUsageOnTargetSchema(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	role := newLedgerReader(t)
	ownerURL := freshDatabase(t)
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	const schema = `"Migration, ""Archive"""`
	if _, err := owner.Exec(ctx, `CREATE SCHEMA `+schema+`;
		CREATE TABLE `+schema+`.schema_migrations (version bigint, name text, part text);
		INSERT INTO `+schema+`.schema_migrations VALUES (421, '0421_hub_settings.sql', 'hub');
		CREATE TABLE public.schema_migrations (version bigint, name text, part text);
		GRANT SELECT ON `+schema+`.schema_migrations, public.schema_migrations TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	readerURL, err := url.Parse(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	readerURL.User = url.UserPassword(role, ledgerReaderPassword)
	query := readerURL.Query()
	query.Set("search_path", `"$user", missing_schema, `+schema+`, public`)
	readerURL.RawQuery = query.Encode()
	read := func() (MigrationLedger, error) {
		d, err := Attach(ctx, readerURL.String(), HubSet)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		return ReadMigrationLedger(ctx, d)
	}
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "USAGE on target schema") {
		t.Fatalf("ledger read error = %v, want a schema USAGE error", err)
	}
	if _, err := owner.Exec(ctx, `GRANT USAGE ON SCHEMA `+schema+` TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	ledger, err := read()
	if err != nil || !ledger.HasMigration(HubMigrationTrack(), "0421_hub_settings.sql") {
		t.Fatalf("expected milestone in the configured schema, got %v", err)
	}
}

const ledgerReaderPassword = "ledger-fixture-only"

func newLedgerReader(t *testing.T) string {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	owner, err := pgx.Connect(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	role := dbtest.Scratch(base)
	quoted := pgx.Identifier{role}.Sanitize()
	if _, err := owner.Exec(t.Context(), `CREATE ROLE `+quoted+` LOGIN PASSWORD '`+ledgerReaderPassword+`'`); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "42501" {
			t.Skip("fixture role needs CREATEROLE for an independent read-only login")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := owner.Exec(context.Background(), `DROP ROLE `+quoted); err != nil {
			t.Error(err)
		}
	})
	return role
}
