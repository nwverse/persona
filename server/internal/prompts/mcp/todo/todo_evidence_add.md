Copy one explicit image into this task's private decision evidence. Requires task review permission. Use only a path inside the task agent bound Cwd, configured artifact root or manager scratch; no directory listing or cross-task read. Returns evidence_id for visual_evidence.screenshots[].evidence_id in task_review(needs_user).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "path"],
  "properties": {
    "todo_id": {"type": "string"},
    "path": {"type": "string"},
    "machine_id": {"type": "string"},
    "label": {"type": "string"}
  },
  "additionalProperties": false
}
```
