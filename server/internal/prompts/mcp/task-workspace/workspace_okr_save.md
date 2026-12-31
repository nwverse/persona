Create or update a direction's lightweight OKR by stable key-result id. The first objective must be created with enabled true and a non-empty objective; missing criteria, evidence, commits, linked tasks or revision never block a write. Omitted fields are kept; arrays replace the whole list when provided ([] clears it); remove_kr_ids removes KRs without deleting their history notes. A new KR needs a non-empty title. Pass revision only to guard against concurrent edits; on revision_conflict read the current record and merge instead of overwriting. Returns the new revision and updated_at.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string"},
    "revision": {"type": "integer", "minimum": 0},
    "enabled": {"type": "boolean"},
    "objective": {"type": "string"},
    "guardrails": {"type": "array", "items": {"type": "string"}},
    "out_of_scope": {"type": "array", "items": {"type": "string"}},
    "key_results": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "id": {"type": "string"},
          "title": {"type": "string"},
          "scale": {"type": ["string", "null"]},
          "status": {"type": ["string", "null"], "enum": ["met", "partial", "not_met", "paused", null]},
          "criteria": {"type": "array", "items": {"type": "string"}},
          "linked_task_ids": {"type": "array", "items": {"type": "string"}}
        }
      }
    },
    "remove_kr_ids": {"type": "array", "items": {"type": "string"}}
  }
}
```
