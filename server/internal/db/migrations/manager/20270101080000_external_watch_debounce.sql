-- Add optional per-(watch, source/account/container) trailing debounce window (debounce_seconds)
-- to assistant_external_watches. Existing rows keep 0 for N-1 expand-only compatibility.
ALTER TABLE assistant_external_watches
    ADD COLUMN IF NOT EXISTS debounce_seconds integer NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS assistant_external_inbox_debounce_scope
    ON assistant_external_inbox_events (
        (external_ref->>'provider'),
        (COALESCE(external_ref->>'channel', '')),
        (COALESCE(external_ref->'container'->>'kind', '')),
        (COALESCE(external_ref->'container'->>'id', '')),
        received_at,
        id
    )
    WHERE NOT completed;
