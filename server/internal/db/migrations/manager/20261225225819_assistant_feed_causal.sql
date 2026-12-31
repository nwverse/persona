-- U7 chat timeline causal anchors for assistant_feed (#40625, Wave 5 PR 2).
-- Expand-only: older managers keep inserting feed rows without naming these columns and
-- read the existing columns unchanged. Legacy rows keep NULL turn_id / after_item_id /
-- causal_seq so no false anchor is fabricated from wall clock time or body text; the
-- epoch defaults to the pre-causal watermark 0 for rows an older build inserts.
ALTER TABLE assistant_feed
    ADD COLUMN IF NOT EXISTS turn_id text,
    ADD COLUMN IF NOT EXISTS after_item_id text,
    ADD COLUMN IF NOT EXISTS causal_seq bigint,
    ADD COLUMN IF NOT EXISTS causal_epoch bigint DEFAULT 0;

CREATE INDEX IF NOT EXISTS assistant_feed_causal ON assistant_feed (conversation, causal_seq)
    WHERE causal_seq IS NOT NULL;

-- Per-conversation causal allocation: next_causal_seq is strictly increasing; causal_epoch
-- advances on an authoritative rewrite (direction clear or historical branch rewind).
-- clear_epoch is the causal_epoch of the latest committed direction clear and
-- clear_before_seq is the highest pre-clear feed causal_seq recorded in that transaction;
-- both form the persisted clear fence, which is independent of transcript clear_floor_seq.
CREATE TABLE IF NOT EXISTS assistant_feed_causal_state (
    conversation     text PRIMARY KEY,
    next_causal_seq  bigint NOT NULL DEFAULT 1 CHECK (next_causal_seq >= 1),
    causal_epoch     bigint NOT NULL DEFAULT 1 CHECK (causal_epoch >= 1),
    clear_epoch      bigint NOT NULL DEFAULT 0 CHECK (clear_epoch >= 0),
    clear_before_seq bigint NOT NULL DEFAULT 0 CHECK (clear_before_seq >= 0),
    updated_at       timestamptz NOT NULL DEFAULT now()
);

-- Safe backfill: only the causal epoch watermark is filled for legacy rows (0 means the
-- pre-causal generation). turn_id, after_item_id and causal_seq stay NULL; state rows are
-- seeded at the first unallocated sequence without claiming any legacy row as anchored.
UPDATE assistant_feed SET causal_epoch = 0 WHERE causal_epoch IS NULL;

INSERT INTO assistant_feed_causal_state (conversation, next_causal_seq, causal_epoch, updated_at)
SELECT conversation, COALESCE(MAX(causal_seq), 0) + 1, 1, now()
FROM assistant_feed
GROUP BY conversation
ON CONFLICT (conversation) DO NOTHING;
