Remember an owner-stated preference, correction, rule or durable fact. Use this instead of local memory/*.md when a primary memory engine is enabled. One call per durable item; do not repeat it for ordinary conversation context. The words pass the same owner-main-space, sensitive-content and credential checks as kb_update. `id` updates an earlier remember; omit it for a new one. `operation_id` is an optional stable retry id: reuse the same value and payload after a lost reply, never for a different memory. Returns the archive document id and revision; the revision is also queued as a durable source event for the configured primary memory writer, with retries and purge fences handled by the host.
{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["text"],
  "properties": {
    "text": {
      "type": "string",
      "description": "The durable memory in the owner's wording, with the rule and when it applies; 1-8000 bytes."
    },
    "id": {
      "type": "string",
      "description": "An existing memory_remember document id to revise; omit for a new memory."
    },
    "title": {
      "type": "string",
      "description": "Short title; required only when creating and the first words are not a suitable title."
    },
    "operation_id": {
      "type": "string",
      "description": "Optional idempotency key from the caller, 8-128 [A-Za-z0-9._-] characters."
    }
  },
  "additionalProperties": false
}
```
