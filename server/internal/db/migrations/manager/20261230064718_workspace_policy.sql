-- A NULL policy preserves ordinary and pre-upgrade bindings. Keep the pin
-- after invalidation so a direct send cannot bypass a revoked workspace.
ALTER TABLE extension_conversation_bindings ADD COLUMN workspace_policy jsonb
    CHECK (workspace_policy IS NULL OR jsonb_typeof(workspace_policy) = 'object');

CREATE INDEX extension_protected_conversation ON extension_conversation_bindings
    (machine_ref, logical_conversation_id) WHERE workspace_policy IS NOT NULL;
