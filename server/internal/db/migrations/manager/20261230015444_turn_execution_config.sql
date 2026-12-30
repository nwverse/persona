-- Per-turn resolved execution configuration for restart resume. The column is
-- nullable on purpose: rows recorded before this migration keep the legacy
-- segment-based recovery behavior, and historical conversations are never
-- backfilled.
ALTER TABLE conversation_turn_executions
    ADD COLUMN execution_config jsonb;
