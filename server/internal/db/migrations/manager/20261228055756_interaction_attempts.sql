-- Attempts and replaced occurrences survive runtime ID reuse and outbox cleanup.
CREATE TABLE interaction_attempts (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurrence text NOT NULL,
    attempted_at timestamptz NOT NULL,
    channel text NOT NULL,
    status text NOT NULL,
    error_code text NOT NULL,
    devices integer NOT NULL,
    kept integer NOT NULL
);
CREATE INDEX interaction_attempts_card ON interaction_attempts (occurrence, seq);

CREATE TABLE interaction_prior_metadata (
    id text NOT NULL,
    occurrence_time text NOT NULL,
    created_at timestamptz NOT NULL,
    kind text NOT NULL,
    status text NOT NULL,
    resolved_at timestamptz,
    todo_id text NOT NULL,
    PRIMARY KEY (id, occurrence_time)
);
CREATE INDEX interaction_prior_created ON interaction_prior_metadata (created_at DESC);

CREATE FUNCTION keep_prior_interaction_metadata() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO interaction_prior_metadata
    VALUES (OLD.id, OLD.payload->>'created_at', OLD.created_at, OLD.kind, OLD.status, OLD.resolved_at,
            COALESCE(NULLIF(OLD.payload->>'todo_id', ''), OLD.todo_id, ''))
    ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$;

CREATE TRIGGER interaction_replaced BEFORE UPDATE OF created_at ON interactions
FOR EACH ROW WHEN (OLD.payload->>'created_at' IS DISTINCT FROM NEW.payload->>'created_at')
EXECUTE FUNCTION keep_prior_interaction_metadata();
