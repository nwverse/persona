-- A send whose turn Claude Code took back before answering it (#24231) is kept with state 'withdrawn': RecordEcho sets
-- it when the node's session.echo says the message was withdrawn. The check of 20261127190731 is replaced by one under a new
-- name that also allows that value (db.TestStorageChecksMatchTheCode reads one migration per constraint name).
-- NOT VALID enforces writes without scanning existing rows.
ALTER TABLE sent_messages
    DROP CONSTRAINT IF EXISTS sent_messages_state_check,
    DROP CONSTRAINT IF EXISTS sent_messages_send_state_check,
    ADD CONSTRAINT sent_messages_send_state_check
        CHECK (state IN ('sending', 'delivered', 'unknown', 'later', 'withdrawn')) NOT VALID;
