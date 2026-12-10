-- Tone cards and their bindings (docs/assistant/tone-cards.md): one row per revision, each the whole set of cards and
-- bindings as saved (assistantwire.ToneCard and ToneBinding as JSON). A revision never changes: a save, a rollback
-- included, appends revision base + 1, and two saves on one base meet at the primary key, so the later one is stale.
CREATE TABLE assistant_tone_sets (
 revision bigint PRIMARY KEY CHECK (revision BETWEEN 1 AND 9007199254740991),
 at timestamptz NOT NULL,
 base bigint NOT NULL,
 cards jsonb NOT NULL CHECK (jsonb_typeof(cards) = 'array'),
 bindings jsonb NOT NULL CHECK (jsonb_typeof(bindings) = 'array'),
 by_extension text NOT NULL DEFAULT '',
 reason text NOT NULL DEFAULT '',
 CHECK (base = revision - 1)
);
CREATE FUNCTION assistant_tone_sets_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'assistant tone sets are append-only' USING ERRCODE = '55000';
END;
$$;
CREATE TRIGGER assistant_tone_sets_no_update BEFORE UPDATE OR DELETE ON assistant_tone_sets
 FOR EACH ROW EXECUTE FUNCTION assistant_tone_sets_immutable();
