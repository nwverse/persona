-- Code handoffs (docs/server/code-handoff.md): one row per commit's files sent from one of the user's computers to
-- another, kept after the copy is deleted as the record of what went where. Names, counts and hashes only: never a
-- file's content, its path inside the repository or a credential.
--   phase: where it stands (devicewire.CodeHandoffPhase). revision: each write names the one it read, so two steps of
--   one handoff cannot both win. detail: the rest (internal/devices/codehandoff), as JSON.
CREATE TABLE IF NOT EXISTS code_handoffs (
    id             text PRIMARY KEY,
    phase          text NOT NULL CONSTRAINT code_handoffs_phase_check
                   CHECK (phase IN ('preparing', 'sent', 'returning', 'closing', 'closed', 'deleting', 'deleted', 'failed')),
    todo_id        text NOT NULL,
    source_machine text NOT NULL,
    target_machine text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    expires_at     timestamptz NOT NULL,
    revision       bigint NOT NULL DEFAULT 1,
    detail         jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS code_handoffs_created_at ON code_handoffs (created_at);
CREATE INDEX IF NOT EXISTS code_handoffs_open ON code_handoffs (expires_at) WHERE phase NOT IN ('deleted', 'failed');
