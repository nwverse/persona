Record one reading for an existing metric. A value of zero is valid and retained; values must be finite. Provide a stable id for idempotent retries (same id and content replays without a version bump; same id different content is rejected). Omit at to stamp the current time; pass revision only for optimistic concurrency.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "metric_id", "id", "value"],
  "properties": {
    "direction_id": {"type": "string"},
    "metric_id": {"type": "string"},
    "id": {"type": "string"},
    "value": {"type": "number"},
    "at": {"type": "string", "format": "date-time"},
    "note": {"type": "string"},
    "revision": {"type": "integer", "minimum": 0}
  }
}
```
