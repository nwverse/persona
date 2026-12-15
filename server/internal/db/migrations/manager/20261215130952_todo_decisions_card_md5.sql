DROP INDEX IF EXISTS todo_decisions_card;
CREATE UNIQUE INDEX IF NOT EXISTS todo_decisions_card
  ON todo_decisions (todo_id, source_message, md5(question))
  WHERE source_message <> '';
