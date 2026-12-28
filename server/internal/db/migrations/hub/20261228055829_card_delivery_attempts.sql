-- One row per transport attempt, including retries. No device identifiers or error text.
CREATE TABLE card_delivery_attempts (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    manager text NOT NULL,
    occurrence text NOT NULL,
    attempted_at timestamptz NOT NULL,
    channel text NOT NULL,
    status text NOT NULL,
    error_code text NOT NULL
);
CREATE INDEX card_delivery_by_manager ON card_delivery_attempts (manager, occurrence, seq);
