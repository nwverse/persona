import subprocess
import sys
import tempfile
from pathlib import Path
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import migration_contract_check as mcc  # noqa: E402


class ContractDDLUnitTests(unittest.TestCase):
    def _check(self, *migrations, part="manager"):
        files = [("2026120400000{0}_m{0}.sql".format(i), sql) for i, sql in enumerate(migrations, 1)]
        return mcc.check_sql_files(part, files)

    def test_repository_migrations_pass(self):
        violations = mcc.check(mcc.ROOT)
        self.assertEqual([], violations, "\n".join(violations))

    def test_expand_only_migrations_pass(self):
        v = self._check(
            """
            -- DROP TABLE mentioned in a comment must not trigger.
            /* ALTER TABLE foo DROP COLUMN bar; */
            CREATE TABLE items (
                id text PRIMARY KEY,
                status text NOT NULL CHECK (status IN ('open', 'closed')),
                note text NOT NULL DEFAULT 'DROP TABLE literal'
            );
            """,
            """
            ALTER TABLE items
                ADD COLUMN IF NOT EXISTS priority int NOT NULL DEFAULT 0,
                ADD COLUMN IF NOT EXISTS extra text,
                ADD COLUMN IF NOT EXISTS computed int GENERATED ALWAYS AS (priority + 1) STORED;
            CREATE TEMP TABLE scratch_ids (id text);
            DROP TABLE scratch_ids;
            """,
            """
            ALTER TABLE items DROP CONSTRAINT items_status_check;
            ALTER TABLE items ADD CONSTRAINT items_status_check CHECK (status IN ('open', 'closed', 'archived'));
            """,
            """
            ALTER TABLE items ADD COLUMN registered_at timestamptz;
            UPDATE items SET registered_at = now();
            ALTER TABLE items ALTER COLUMN registered_at SET NOT NULL;
            ALTER TABLE items ALTER COLUMN registered_at SET DEFAULT now();
            """,
            """
            CREATE OR REPLACE FUNCTION items_guard() RETURNS trigger LANGUAGE plpgsql AS $$
            BEGIN
                -- Function bodies are not top-level DDL.
                RETURN NEW;
            END $$;
            """,
        )
        self.assertEqual([], v)

    def test_drop_table_blocked(self):
        v = self._check(
            "CREATE TABLE legacy (id text PRIMARY KEY);",
            "DROP TABLE IF EXISTS legacy;",
        )
        self.assertEqual(["drop_table"], [item[2] for item in v])

    def test_truncate_table_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY);",
            "TRUNCATE TABLE items;",
        )
        self.assertEqual(["truncate_table"], [item[2] for item in v])

    def test_drop_column_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, old_col text);",
            "ALTER TABLE items DROP COLUMN IF EXISTS old_col;",
        )
        self.assertEqual(["drop_column"], [item[2] for item in v])

    def test_alter_column_type_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, payload text);",
            "ALTER TABLE items ALTER COLUMN payload SET DATA TYPE jsonb USING payload::jsonb;",
        )
        self.assertEqual(["alter_column_type"], [item[2] for item in v])

    def test_rename_table_and_column_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, title text);",
            "ALTER TABLE items RENAME COLUMN title TO name;",
            "ALTER TABLE items RENAME TO records;",
        )
        self.assertEqual(["rename_column", "rename_table"], [item[2] for item in v])

    def test_add_not_null_without_default_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY);",
            "ALTER TABLE items ADD COLUMN required_col text NOT NULL;",
        )
        self.assertEqual(["add_not_null_no_default"], [item[2] for item in v])

    def test_set_not_null_without_default_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, opt text);",
            "ALTER TABLE items ALTER COLUMN opt SET NOT NULL;",
        )
        self.assertEqual(["set_not_null_no_default"], [item[2] for item in v])

    def test_set_not_null_with_prior_default_allowed(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, opt text DEFAULT '');",
            "ALTER TABLE items ALTER COLUMN opt SET NOT NULL;",
        )
        self.assertEqual([], v)

    def test_drop_primary_key_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY);",
            "ALTER TABLE items DROP CONSTRAINT items_pkey;",
        )
        self.assertEqual(["drop_primary_key"], [item[2] for item in v])

    def test_narrow_check_constraint_blocked(self):
        v = self._check(
            "CREATE TABLE blockers (id text PRIMARY KEY, state text NOT NULL CHECK (state IN ('waiting', 'active', 'done')));",
            """
            ALTER TABLE blockers DROP CONSTRAINT blockers_state_check;
            ALTER TABLE blockers ADD CONSTRAINT blockers_state_check CHECK (state IN ('active', 'done'));
            """,
        )
        self.assertEqual(["narrow_check_constraint"], [item[2] for item in v])

    def test_destructive_ddl_inside_do_block_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, old_col text);",
            """
            DO $$
            BEGIN
                IF to_regclass('items') IS NOT NULL THEN
                    ALTER TABLE items DROP COLUMN old_col;
                END IF;
            END $$;
            """,
        )
        self.assertEqual(["drop_column"], [item[2] for item in v])

    def test_destructive_ddl_inside_do_elsif_loop_and_exception_blocked(self):
        v = self._check(
            "CREATE TABLE items (id text PRIMARY KEY, a text, b text, c text, d text);",
            """
            DO $$
            BEGIN
                IF false THEN
                    NULL;
                ELSIF to_regclass('items') IS NOT NULL THEN
                    ALTER TABLE items DROP COLUMN a;
                ELSEIF true THEN
                    ALTER TABLE items DROP COLUMN b;
                END IF;
                FOR i IN 1..1 LOOP
                    ALTER TABLE items DROP COLUMN c;
                END LOOP;
            EXCEPTION WHEN others THEN
                ALTER TABLE items DROP COLUMN d;
            END $$;
            """,
        )
        self.assertEqual(["drop_column", "drop_column", "drop_column", "drop_column"], [item[2] for item in v])

    def test_set_not_null_after_or_before_drop_default_in_same_migration_blocked(self):
        cases = (
            """
            ALTER TABLE items ALTER COLUMN opt SET DEFAULT '';
            ALTER TABLE items ALTER COLUMN opt DROP DEFAULT;
            ALTER TABLE items ALTER COLUMN opt SET NOT NULL;
            """,
            """
            ALTER TABLE items ALTER COLUMN opt SET NOT NULL;
            ALTER TABLE items ALTER COLUMN opt SET DEFAULT '';
            ALTER TABLE items ALTER COLUMN opt DROP DEFAULT;
            """,
            """
            ALTER TABLE items ALTER COLUMN opt SET DEFAULT '';
            ALTER TABLE items ALTER COLUMN opt SET NOT NULL;
            ALTER TABLE items ALTER COLUMN opt DROP DEFAULT;
            """,
        )
        for sql in cases:
            with self.subTest(sql=sql.strip()):
                v = self._check("CREATE TABLE items (id text PRIMARY KEY, opt text);", sql)
                self.assertEqual(["set_not_null_no_default"], [item[2] for item in v])

    def test_base_option_catches_edited_historical_migration(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            mig = repo / "server/internal/db/migrations/hub/20261204000001_init.sql"
            mig.parent.mkdir(parents=True)
            mig.write_text("CREATE TABLE items (id text PRIMARY KEY);\n", encoding="utf-8")
            subprocess.run(["git", "-C", tmp, "init", "-q"], check=True)
            subprocess.run(["git", "-C", tmp, "add", "-A"], check=True)
            subprocess.run(
                ["git", "-C", tmp, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "base"],
                check=True,
            )
            base_sha = subprocess.check_output(["git", "-C", tmp, "rev-parse", "HEAD"], text=True).strip()
            mig.write_text("CREATE TABLE items (id text PRIMARY KEY, extra text);\n", encoding="utf-8")
            violations = mcc.check(repo, base=base_sha)
            self.assertTrue(any("was edited" in line for line in violations), violations)




OLD = "20261209000000_old.sql"  # at or below GAP_RULES_AFTER: shipped, exempt from the gap rules
NEW = "20261215000001_new.sql"  # above it: checked by the gap rules


def _rules(*files):
    """Rules of violations for an ordered list of (name, sql)."""
    return [v[2] for v in mcc.check_sql_files("manager", list(files))]


class GapRuleTests(unittest.TestCase):
    OLD_TABLE = ("items", "CREATE TABLE items (id text PRIMARY KEY, a text, b text);")

    def _gap(self, sql, setup=OLD_TABLE[1]):
        return _rules((OLD, setup), (NEW, sql))

    def test_watermark_is_raised_only_and_matches_go(self):
        self.assertGreaterEqual(mcc.GAP_RULES_AFTER, 20261209163043)
        import re as _re
        go = (Path(mcc.ROOT) / "server/internal/db/migration_contract.go").read_text(encoding="utf-8")
        match = _re.search(r"migrationGapRulesAfter\s*=\s*(\d+)", go)
        self.assertIsNotNone(match, "migrationGapRulesAfter missing in migration_contract.go")
        self.assertEqual(int(match.group(1)), mcc.GAP_RULES_AFTER)

    def test_shipped_migrations_are_exempt(self):
        # An OLD-named file with gap forms passes: it was checked before these rules existed.
        self.assertEqual([], _rules((OLD, self.OLD_TABLE[1]), (OLD, "CREATE UNIQUE INDEX ON items (a);")))

    def test_unique_index_on_existing_table_blocked(self):
        self.assertEqual(["create_unique_index"], self._gap("CREATE UNIQUE INDEX items_a ON items (a);"))

    def test_plain_index_allowed(self):
        self.assertEqual([], self._gap("CREATE INDEX items_a ON items (a);"))

    def test_add_unique_fk_exclude_on_existing_table_blocked(self):
        self.assertEqual(["add_constraint_unique_fk_exclude"],
                         self._gap("ALTER TABLE items ADD CONSTRAINT items_a_key UNIQUE (a);"))
        self.assertEqual(["add_constraint_unique_fk_exclude"],
                         self._gap("ALTER TABLE items ADD CONSTRAINT items_b_fk FOREIGN KEY (b) REFERENCES other (id);"))

    def test_add_check_on_existing_table_blocked(self):
        self.assertEqual(["add_check_constraint"],
                         self._gap("ALTER TABLE items ADD CONSTRAINT items_a_ok CHECK (length(a) > 0);"))

    def test_add_column_with_check_on_existing_table_blocked(self):
        self.assertEqual(["add_check_constraint"],
                         self._gap("ALTER TABLE items ADD COLUMN c text CHECK (c IN ('x', 'y'));"))

    def test_trigger_on_existing_table_blocked(self):
        self.assertEqual(["create_trigger"], self._gap(
            "CREATE TRIGGER items_touch BEFORE UPDATE ON items FOR EACH ROW EXECUTE FUNCTION touch();"))

    def test_replace_and_drop_function_blocked(self):
        self.assertEqual(["replace_function"], self._gap(
            "CREATE OR REPLACE FUNCTION touch() RETURNS trigger AS $$ BEGIN RETURN NEW; END $$ LANGUAGE plpgsql;"))
        self.assertEqual(["drop_function_or_trigger"], self._gap("DROP FUNCTION touch();"))

    def test_plain_function_allowed(self):
        self.assertEqual([], self._gap(
            "CREATE FUNCTION fresh_fn() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql;"))

    def test_delete_on_existing_table_blocked(self):
        self.assertEqual(["data_delete"], self._gap("DELETE FROM items WHERE a = 'x';"))

    def test_update_of_existing_column_blocked(self):
        self.assertEqual(["data_update"], self._gap("UPDATE items SET b = 'y' WHERE a = 'x';"))

    def test_update_of_column_added_in_same_file_allowed(self):
        self.assertEqual([], _rules((OLD, self.OLD_TABLE[1]), (NEW, """
            ALTER TABLE items ADD COLUMN registered_at timestamptz;
            UPDATE items SET registered_at = now();
        """)))

    def test_new_table_is_exempt(self):
        # A table this chain creates (in a gap-checked file) is new to N-1, so its constraints, triggers and rows are fine.
        self.assertEqual([], _rules((NEW, """
            CREATE TABLE fresh (id text PRIMARY KEY, a text);
            CREATE UNIQUE INDEX fresh_a ON fresh (a);
            ALTER TABLE fresh ADD CONSTRAINT fresh_a_check CHECK (length(a) > 0);
            CREATE TRIGGER fresh_touch BEFORE UPDATE ON fresh FOR EACH ROW EXECUTE FUNCTION touch();
            DELETE FROM fresh;
            UPDATE fresh SET a = 'x';
        """)))

    def test_gap_rules_inside_do_block_checked(self):
        self.assertEqual(["data_delete"], self._gap("""
            DO $$ BEGIN
                IF to_regclass('items') IS NOT NULL THEN DELETE FROM items; END IF;
            END $$;
        """))


class FreshnessIsPerFileTests(unittest.TestCase):
    def test_later_file_altering_a_table_created_earlier_is_checked(self):
        # The first file is new (the table is fresh there); the second may ship after the first, so it is an ALTER of
        # an existing table and is checked.
        self.assertEqual(["add_constraint_unique_fk_exclude"], _rules(
            (NEW, "CREATE TABLE fresh (id text PRIMARY KEY, a text);"),
            ("20261215000002_next.sql", "ALTER TABLE fresh ADD CONSTRAINT fresh_a_key UNIQUE (a);"),
        ))

    def test_same_file_creation_and_alteration_stays_exempt(self):
        self.assertEqual([], _rules((NEW, """
            CREATE TABLE fresh (id text PRIMARY KEY, a text);
            ALTER TABLE fresh ADD CONSTRAINT fresh_a_key UNIQUE (a);
        """)))


class WatermarkRuleTests(unittest.TestCase):
    def test_lowering_is_refused(self):
        self.assertIsNotNone(mcc.watermark_problem(100, 200, 99))

    def test_raise_past_base_migrations_is_refused(self):
        # A raise to a version no migration on the base reaches would exempt unshipped migrations.
        self.assertIsNotNone(mcc.watermark_problem(100, 150, 151))

    def test_raise_to_shipped_version_is_allowed(self):
        self.assertIsNone(mcc.watermark_problem(100, 150, 150))

    def test_base_without_watermark_and_unchanged_are_allowed(self):
        self.assertIsNone(mcc.watermark_problem(None, 0, 150))
        self.assertIsNone(mcc.watermark_problem(100, 100, 100))

    def test_unshipped_migration_below_watermark_is_refused(self):
        keys = {"manager/20261208000000_old_looking.sql", "manager/20261215000001_fine.sql", "hub/0551_x.sql"}
        self.assertEqual(["hub/0551_x.sql", "manager/20261208000000_old_looking.sql"],
                         mcc.unshipped_below_watermark(keys))

    def test_grandfathered_count_is_pinned(self):
        self.assertIsNone(mcc.grandfathered_count_problem(mcc.GRANDFATHERED_COUNT))
        self.assertIsNotNone(mcc.grandfathered_count_problem(mcc.GRANDFATHERED_COUNT + 1))


if __name__ == "__main__":
    unittest.main()

