Start a coding Agent for part of your supervised task on the same computer and directory, under the same to-do and supervisor. Use task_spawn for scoped handoffs. Unknown permission stays read-only. Do not retry a start with an uncertain result.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "title": {
      "type": "string",
      "description": "Short title for this part of the existing task"
    },
    "prompt": {
      "type": "string",
      "description": "Self-contained assignment within the current task; include what evidence to return"
    }
  },
  "required": ["title", "prompt"],
  "additionalProperties": false
}
```
