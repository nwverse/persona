-- Empty cursors identify legacy arrays. The hot columns keep their original shape.
ALTER TABLE todo_supervision ADD COLUMN IF NOT EXISTS history_cursor bytea;
ALTER TABLE task_briefs ADD COLUMN IF NOT EXISTS history_cursor bytea;

-- An immutable batch is identified by its parent's version. Each row holds one
-- displaced event. Position is its original order across batches and pinned
-- entries, independent of event time, which can repeat or move backwards.
CREATE TABLE IF NOT EXISTS todo_history_segments (
    kind text NOT NULL CHECK (kind IN ('review', 'brief')),
    todo_id text REFERENCES todos(id) ON DELETE CASCADE,
    brief_id text REFERENCES task_briefs(id) ON DELETE CASCADE,
    entity_id text GENERATED ALWAYS AS (coalesce(todo_id, brief_id)) STORED,
    version bigint NOT NULL CHECK (version > 0),
    seq integer NOT NULL CHECK (seq >= 0),
    position bigint NOT NULL CHECK (position > 0),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    digest bytea NOT NULL CHECK (digest = sha256(convert_to(payload::text, 'UTF8'))),
    CHECK ((kind = 'review' AND todo_id IS NOT NULL AND brief_id IS NULL)
        OR (kind = 'brief' AND brief_id IS NOT NULL AND todo_id IS NULL)),
    PRIMARY KEY (kind, entity_id, version, seq),
    UNIQUE (kind, entity_id, position)
);
CREATE INDEX IF NOT EXISTS todo_history_segments_round
    ON todo_history_segments (brief_id, (payload->>'round_id'), (payload->>'kind'))
    WHERE brief_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS todo_history_segments_todo
    ON todo_history_segments (todo_id) WHERE todo_id IS NOT NULL;
