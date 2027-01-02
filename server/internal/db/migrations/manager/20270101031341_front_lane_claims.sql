-- Who took each message the owner sent to the main conversation with the front lane on (#52083). The row is written
-- before anything acts on the message and never changes its claim: a retry, or a manager that restarted, reads it
-- instead of deciding again. said and answer are kept for an answered message only, to show the answer and to tell the
-- main conversation of it with the owner's next message (told_by: that message's id).
CREATE TABLE IF NOT EXISTS assistant_front_lane_claims (
    conversation  text NOT NULL CHECK (conversation <> ''),
    client_msg_id text NOT NULL CHECK (client_msg_id <> ''),
    part          integer NOT NULL DEFAULT 0 CHECK (part >= 0),
    claim         text NOT NULL CHECK (claim IN ('main', 'front', 'lead', 'steer')),
    said          text NOT NULL DEFAULT '',
    answer        text NOT NULL DEFAULT '',
    told_by       text NOT NULL DEFAULT '',
    at            timestamptz NOT NULL,
    PRIMARY KEY (conversation, client_msg_id, part),
    CHECK ((claim = 'front') = (answer <> ''))
);

CREATE INDEX IF NOT EXISTS assistant_front_lane_claims_at ON assistant_front_lane_claims (conversation, at);
