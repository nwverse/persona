-- Expand-only: N-1 writers omit total_bytes and receive the zero default, while
-- N-1 readers use explicit column lists and ignore it. Leave the column in place
-- on rollback; older binaries neither read nor update it.
--
-- The N-1 migration rules reject a new CHECK on this existing table, so the
-- manager's insert boundary validates that totals are non-negative instead of
-- adding a constraint that could block a rolling upgrade.
ALTER TABLE assistant_memory_deliveries
    ADD COLUMN IF NOT EXISTS total_bytes integer NOT NULL DEFAULT 0;
