-- What a receipt's caller was attested as (mcpdedup authzDigest), version-prefixed such as 'v1:<sha256>'. digest keeps
-- its N-1 meaning, so a retry still matches across an upgrade or a rollback. NULL: the receipt was claimed by a manager
-- that does not record it; it is replayed on digest alone until it expires.
ALTER TABLE mcp_call_ops ADD COLUMN IF NOT EXISTS authz_digest text;
