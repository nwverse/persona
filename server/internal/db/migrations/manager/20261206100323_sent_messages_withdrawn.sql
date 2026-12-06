-- A send whose turn Claude Code took back before answering it (#24231) is kept with state 'withdrawn': RecordEcho sets
-- it when the node's session.echo says the message was withdrawn. Widens the check of 20261127190731 by that value.
-- NOT VALID enforces writes without scanning existing rows.
ALTER TABLE sent_messages
    DROP CONSTRAINT IF EXISTS sent_messages_state_check,
    ADD CONSTRAINT sent_messages_state_check
        CHECK (state IN ('sending', 'delivered', 'unknown', 'later', 'withdrawn')) NOT VALID;
