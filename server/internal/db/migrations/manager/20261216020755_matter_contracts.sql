-- Contracts belong to task roots. A handoff is attached to the receiving step.
CREATE TABLE matter_contracts (
    todo_id text PRIMARY KEY REFERENCES todos(id) ON DELETE CASCADE,
    owner_due_at timestamptz,
    self_contained boolean NOT NULL DEFAULT false,
    park_streak int NOT NULL DEFAULT 0 CHECK (park_streak >= 0),
    invariant_state text NOT NULL DEFAULT 'ok'
        CHECK (invariant_state IN ('ok', 'violation', 'escalated', 'closed')),
    slip_log jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(slip_log) = 'array'),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE matter_handoffs (
    todo_id text PRIMARY KEY REFERENCES todos(id) ON DELETE CASCADE,
    from_conversation text NOT NULL DEFAULT '',
    to_conversation text NOT NULL DEFAULT '',
    acked_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS todos_matter_children ON todos(part_of) WHERE part_of <> '';

-- Keep old and new writers on the same projection. Never refresh an owner's
-- deadline from an edit, a scope change or a reopen.
CREATE FUNCTION project_matter_contract() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.part_of <> '' THEN
        UPDATE matter_contracts SET self_contained = false, updated_at = now()
        WHERE todo_id = NEW.part_of AND self_contained;
    END IF;
    IF NEW.part_of <> '' OR NEW.item_type = 'personal' OR NEW.kind = 'concern'
        OR starts_with(NEW.id, 'todo_ask_') OR NEW.done_at IS NOT NULL THEN
        UPDATE matter_contracts SET invariant_state = 'closed', updated_at = now()
        WHERE todo_id = NEW.id AND invariant_state <> 'closed';
    ELSIF NEW.item_type = 'task' OR NEW.origin <> '' OR NEW.plan_id <> '' OR NEW.kind = 'task'
        OR cardinality(NEW.after_ids) > 0 OR NEW.waiting_kind <> ''
        OR EXISTS (SELECT 1 FROM matter_contracts WHERE todo_id = NEW.id) THEN
        INSERT INTO matter_contracts (todo_id, self_contained, owner_due_at)
        VALUES (NEW.id, NOT EXISTS (SELECT 1 FROM todos WHERE part_of = NEW.id),
            CASE WHEN TG_OP = 'INSERT' THEN NEW.due_at END)
        ON CONFLICT (todo_id) DO UPDATE SET invariant_state = 'ok', updated_at = now()
        WHERE matter_contracts.invariant_state = 'closed';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER matter_contract_lifecycle
AFTER INSERT OR UPDATE OF part_of, done_at, item_type, origin, plan_id ON todos
FOR EACH ROW EXECUTE FUNCTION project_matter_contract();

-- Legacy tasks with a brief may have been rescheduled by either brief
-- estimation or task_scope. Preserve that observation without asserting intent.
INSERT INTO matter_contracts (todo_id, self_contained, owner_due_at, slip_log)
SELECT t.id, NOT EXISTS (SELECT 1 FROM todos c WHERE c.part_of = t.id),
       CASE WHEN b.todo_id IS NULL THEN t.due_at END,
       CASE WHEN b.todo_id IS NOT NULL AND t.due_at IS NOT NULL
            THEN jsonb_build_array(jsonb_build_object('source','legacy_brief','observed_due_at',t.due_at))
            ELSE '[]'::jsonb END
FROM todos t
LEFT JOIN task_brief_todos b ON b.todo_id = t.id
WHERE t.done_at IS NULL AND t.part_of = '' AND t.kind <> 'concern'
  AND NOT starts_with(t.id, 'todo_ask_') AND t.item_type IS DISTINCT FROM 'personal'
  AND (t.item_type = 'task' OR t.origin <> '' OR t.plan_id <> '' OR t.kind = 'task'
       OR cardinality(t.after_ids) > 0 OR t.waiting_kind <> '' OR b.todo_id IS NOT NULL
       OR EXISTS (SELECT 1 FROM todo_agents a WHERE a.todo_id = t.id)
       OR EXISTS (SELECT 1 FROM todo_supervision s WHERE s.todo_id = t.id
                  AND (s.supervisor <> '' OR s.done_when <> '[]'::jsonb))
       OR EXISTS (SELECT 1 FROM todo_repository_sets r WHERE r.todo_id = t.id AND r.repositories <> '[]'::jsonb))
ON CONFLICT (todo_id) DO NOTHING;
