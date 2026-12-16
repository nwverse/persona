-- How far the information tagging of each assistant conversation got (docs/assistant/health.md "How often turns are
-- tagged"). through_seq is the last transcript seq a tagging covered (0 when none is known): the next tagging reads the
-- items after it, so no turn is skipped however many end before it runs. pending_since is when the oldest turn no
-- tagging covered yet ended (NULL when none waits): a manager that restarts takes those conversations as waiting to be
-- tagged again instead of tagged. turn_ends counts the turn ends, so a tagging clears pending_since only when no turn
-- ended while it ran. machine_id is the computer the conversation runs on, for the tagging a restart starts.
CREATE TABLE IF NOT EXISTS assistant_info_tag_turns (
    session_id    text PRIMARY KEY,
    machine_id    text NOT NULL DEFAULT '',
    through_seq   bigint NOT NULL DEFAULT 0 CHECK (through_seq >= 0),
    turn_ends     bigint NOT NULL DEFAULT 0 CHECK (turn_ends >= 0),
    pending_since timestamptz,
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS assistant_info_tag_turns_pending
    ON assistant_info_tag_turns (pending_since) WHERE pending_since IS NOT NULL;
