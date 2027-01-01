Save the independent optional metrics board for a direction. Metrics are not linked to key results and are never collected automatically. Omitted fields are kept; metrics merge by id and arrays replace when provided; remove_metric_ids removes definitions; table replaces the small manual table (columns and row widths must match) and null clears it. Pass revision only for optimistic concurrency.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string"},
    "revision": {"type": "integer", "minimum": 0},
    "enabled": {"type": "boolean"},
    "metrics": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "id": {"type": "string"},
          "title": {"type": "string"},
          "unit": {"type": "string"},
          "baseline": {"type": ["number", "null"]},
          "target": {"type": ["number", "null"]}
        }
      }
    },
    "remove_metric_ids": {"type": "array", "items": {"type": "string"}},
    "table": {
      "type": ["object", "null"],
      "additionalProperties": false,
      "properties": {
        "title": {"type": "string"},
        "columns": {"type": "array", "items": {"type": "string"}},
        "rows": {"type": "array", "items": {"type": "array", "items": {"type": "string"}}}
      }
    }
  }
}
```
