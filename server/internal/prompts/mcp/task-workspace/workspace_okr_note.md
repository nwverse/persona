Append one progress note to an existing key result. Notes are append-only history; this tool never changes KR status. Provide a stable id for idempotent retries: repeating the same id and content returns the original result with replayed true and no version bump; the same id with different content is rejected. Pass revision only for optimistic concurrency; on revision_conflict read first.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "kr_id", "id", "text"],
  "properties": {
    "direction_id": {"type": "string"},
    "kr_id": {"type": "string"},
    "id": {"type": "string"},
    "text": {"type": "string"},
    "at": {"type": "string", "format": "date-time"},
    "revision": {"type": "integer", "minimum": 0}
  }
}
```
