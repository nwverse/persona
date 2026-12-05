-- The pre-topology writer completes edges as resolved and binds PR waits as external_pr.
-- Keep those exact values readable by an N-1 build during rollback. Current readers
-- canonicalize them to satisfied/pr_merged at the DB scan boundary.
ALTER TABLE todo_blockers
    DROP CONSTRAINT todo_blockers_kind_check,
    DROP CONSTRAINT todo_blockers_state_check,
    ADD CONSTRAINT todo_blockers_kind_check CHECK (kind IN ('todo_done', 'external_pr', 'pr_merged', 'manual_wait')),
    ADD CONSTRAINT todo_blockers_state_check CHECK (state IN ('active', 'resolved', 'satisfied', 'cancelled'));

-- An N-1 upsert can reactivate a satisfied edge but does not know the completion
-- columns introduced by the topology migration. Match the current reactivation
-- contract instead of weakening todo_blockers_active_receipt_check.
CREATE FUNCTION todo_blockers_legacy_reactivation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.state <> 'active' AND NEW.edge_epoch = OLD.edge_epoch THEN
        NEW.edge_epoch = OLD.edge_epoch + 1;
    END IF;
    NEW.observed_at = NULL;
    NEW.resolved_at = NULL;
    NEW.wake_pending = false;
    RETURN NEW;
END
$$;

CREATE TRIGGER todo_blockers_legacy_reactivation
    BEFORE UPDATE OF state ON todo_blockers
    FOR EACH ROW WHEN (NEW.state = 'active')
    EXECUTE FUNCTION todo_blockers_legacy_reactivation();
