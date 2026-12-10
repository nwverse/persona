# N-1 compatibility gates

Blue-green cutover and rolling upgrades run the previous stable release (N-1) against the schema and settings this
checkout writes. Three gates keep that true. Each one states what it does not cover.

## 1. Migration gap rules

`scripts/ci/migration_contract_check.py` and `server/internal/db/migration_contract.go` (`CheckEmbeddedMigrations`) apply
the expand-only rules to every migration. Since the gap rules were introduced they also reject, for migrations whose
version is above `GAP_RULES_AFTER` (`migrationGapRulesAfter` in Go, mirrored by a test):

| Rule | Form rejected |
| --- | --- |
| `add_constraint_unique_fk_exclude` | `ADD CONSTRAINT ... UNIQUE / FOREIGN KEY / EXCLUDE` on a table N-1 reads |
| `add_check_constraint` | a new `CHECK`, as `ADD CONSTRAINT`, or inline in `ADD COLUMN`, on such a table |
| `create_unique_index` | `CREATE UNIQUE INDEX` on such a table |
| `create_trigger` | `CREATE TRIGGER` on such a table |
| `replace_function`, `drop_function_or_trigger` | `CREATE OR REPLACE FUNCTION/PROCEDURE`, `DROP FUNCTION/TRIGGER` |
| `data_delete` | `DELETE FROM` such a table |
| `data_update` | `UPDATE` of a column the same migration did not add |

"Such a table" is one N-1 may already read. A table is exempt only in the file that creates it: a later migration that
alters it is checked, because the creating migration may have shipped by then.

The grandfathered set (every migration at or below `GAP_RULES_AFTER`, 315 of them, pinned by `GRANDFATHERED_COUNT`) is
closed by these checks, all run by `scripts/ci/migration_contract_check.py` (the base is the tip of `CI_BASE_SHA`, else the
default branch):

- **Count, without a base:** the number of migrations at or below the watermark must equal `GRANDFATHERED_COUNT`. A file
  added with an old-looking version fails here.
- **New files sort above the watermark:** every migration the base does not have must be named above `GAP_RULES_AFTER`.
  This closes backdating: the runner applies unrecorded migrations in version order, so an old-numbered file would run on
  live databases while passing the gap rules.
- **Watermark may not fall:** a lower value than the base's fails.
- **Watermark may rise only to shipped migrations:** a raise is allowed up to the newest migration the base already has.
  A higher value would exempt unshipped migrations, so raising past them fails.
- **Freshness is per file:** a table created in one migration is exempt only in that migration (checked in both Python and
  Go).

The base is the ref tip, not the merge-base: a PR from an older main could otherwise lower the watermark to a value that is
not lower than its own merge-base. The base-dependent checks need a base; CI always has one (`CI_BASE_SHA`, or the default
branch), and the script fails without one. The count check still applies without a base.

Not covered: an `INSERT ... ON CONFLICT DO UPDATE` (it is an insert to the rules), a `DO` block the parser cannot
read (its DDL is checked as far as it can be split), and whether a new constraint's data actually conflicts.

## 2. The N-1 job

`scripts/ci/n1_compat.py` runs in the `build` lane of `scripts/ci/server.sh`:

1. Picks the previous stable release (`N1_PREVIOUS_TAG`, else the newest `vX.Y.Z` tag not at HEAD). Tags must be fetched.
2. Starts a disposable Postgres (or uses `PERSONA_N1_DATABASE_URL`).
3. This checkout migrates a fresh database (`TestN1CompatMigrate`).
4. The previous release's tree, in a temporary worktree, gets `server/internal/db/n1_compat_test.go` and runs
   `TestN1CompatProbe`: `db.Open` on the migrated database must succeed (the older build keeps running on newer
   migrations) and `SettingsPrefix` must read.

Not covered: the previous release's full `server/internal/db` test suite against this schema (its test runner creates its own
database), the manager start smoke test, the hub, and any write path beyond reading settings. Those need a runner that can
target an existing database and are the next step.

## 3. Settings shapes

Settings values are JSON. An older build that reads a value into a struct and writes it back drops the members it does not
know (`db.Setting` decodes into the caller's type). `server/internal/settingshape` fixes this going forward:
`settingshape.Preserving[T]` keeps the undeclared members verbatim and writes them back.

- Wired so far: `assistant.rule_suggestions` (`ruleSuggestBook`, read and written through `settingshape.Preserving` in
  `rule_suggest.go`, so a read-modify-write keeps members a newer build wrote beside `not_now`).
- `settingshape.CheckRoundTrip[T](fixture)` is the contract check for a registered key: a golden fixture must round-trip
  exactly, and a member the type does not declare must survive. The registry (key, type, fixture) is not in the tree yet:
  the `assistant` root package is at its test-line limit (`archguard` `TestAssistantRootOnlyShrinks`), so its test has to
  live in a component package once `ruleSuggestBook` can move there. That is the next step.
- Not yet wired: the other struct-typed settings in `server/internal/assistant` (outbound identity, task review dismissals,
  agent archives, origins, card ledgers).

Not covered: a build that is already released (N-1 itself) still drops unknown members when it writes a value. That is why
the hot-rollback claim stays off until the N-1 release carries the wrapper. The registry does not run against that
release's types.
