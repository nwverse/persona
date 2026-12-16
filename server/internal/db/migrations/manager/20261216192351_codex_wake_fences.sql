-- Wake fences for confirmed Codex goal resumes must survive a manager restart / hot deploy: the
-- in-memory fence used to be lost and the reconnect reconciliation could re-pause an active wake
-- turn (#33849). A separate table keeps fence writes out of the recovery episode's full-row upsert.
CREATE TABLE codex_wake_fences (
    machine_id TEXT NOT NULL CHECK (machine_id <> ''),
    session_id TEXT NOT NULL CHECK (session_id <> ''),
    fence_generation TEXT NOT NULL CHECK (fence_generation <> ''),
    expires_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (machine_id, session_id)
);

CREATE INDEX codex_wake_fences_expiry ON codex_wake_fences(expires_at);
