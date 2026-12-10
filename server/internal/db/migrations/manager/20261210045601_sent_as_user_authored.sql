-- Expand-only provenance columns on sent_as_user (#28305): who wrote a row's text and which tone card, if any, the
-- composing path used. Both are nullable so N-1 managers keep reading and writing unchanged during rolling upgrades,
-- and rows written before this migration stay NULL (readers derive their authorship from let_through).
--
-- Go contract types:
--   authored:  proto.SentAuthored (server/internal/proto/sent_authored.go)
--   tone_card: proto.ToneCardID (server/internal/proto/sent_authored.go, at most 64 characters, as a core tone card id)
ALTER TABLE sent_as_user
    ADD COLUMN IF NOT EXISTS authored TEXT CHECK (authored IS NULL OR authored IN ('model', 'model_edited', 'owner')),
    ADD COLUMN IF NOT EXISTS tone_card TEXT CHECK (tone_card IS NULL OR char_length(tone_card) BETWEEN 1 AND 64);
