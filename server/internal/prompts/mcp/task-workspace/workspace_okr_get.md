Read one direction's lightweight OKR, its progress notes, and the independent optional metrics board. The OKR is incremental context (objective, boundaries, key results); it is not an approval or control engine. Use include to select all, okr or metrics; kr_id and metric_id are mutually exclusive and page their notes or readings newest-first with cursor/limit (default 20, max 100). The response also carries legacy_changed when the frozen old records changed after import; report that honestly and never overwrite the current records automatically. The lead can read disabled but retained data.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string"},
    "include": {"type": "string", "enum": ["all", "okr", "metrics"]},
    "kr_id": {"type": "string"},
    "metric_id": {"type": "string"},
    "cursor": {"type": "string"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 100}
  }
}
```
