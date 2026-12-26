-- Durable inbox for persist-first user message sends: the hub writes the send before answering HTTP and delivers it
-- asynchronously in per-session FIFO order, recovering unfinished rows after a process restart.
-- opaque: payload holds the normalized message parameters JSON forwarded to SendParams and session.send.
-- opaque: meta holds the serialized caller/provenance metadata JSON needed to reconstruct async delivery context.
CREATE TABLE IF NOT EXISTS hub_fast_sends (
    seq            bigserial UNIQUE NOT NULL,
    client_msg_id  text PRIMARY KEY,
    machine_id     text NOT NULL,
    session_id     text NOT NULL,
    payload        jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    meta           jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(meta) = 'object'),
    state          text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'delivering', 'done', 'failed', 'later', 'unknown')),
    attempts       integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_retry_at  timestamptz NOT NULL DEFAULT now(),
    last_error     text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS hub_fast_sends_pending_idx
    ON hub_fast_sends (machine_id, session_id, seq)
    WHERE state IN ('queued', 'delivering');

CREATE INDEX IF NOT EXISTS hub_fast_sends_created_idx
    ON hub_fast_sends (created_at);
