CREATE TABLE operation_receipts (
    tenant_scope text NOT NULL CHECK (tenant_scope <> ''),
    origin_op_id text NOT NULL CHECK (octet_length(origin_op_id) BETWEEN 1 AND 256),
    payload_sha text NOT NULL CHECK (payload_sha <> ''),
    request_hash bytea NOT NULL CHECK (octet_length(request_hash) = 32),
    entity_kind text NOT NULL CHECK (entity_kind IN ('todo', 'page', 'page_action')),
    result_ref text NOT NULL CHECK (result_ref <> ''),
    result_version bigint NOT NULL,
    terminal_status text NOT NULL CHECK (
        (entity_kind = 'page_action' AND terminal_status = 'pending') OR terminal_status = 'committed'
    ),
    PRIMARY KEY (tenant_scope, origin_op_id)
);

CREATE UNIQUE INDEX operation_receipts_page_action ON operation_receipts (result_ref)
    WHERE entity_kind = 'page_action';
