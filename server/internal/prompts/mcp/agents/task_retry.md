After clearing the blocker, retry a failed task in its kept or a new tab. Optional launcher keeps its computer/workspace. Main conversation: any task; others: supervised tasks only. Auto retries capped. Returns at once; supervision reports the result. History records the reason.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "reason"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "the task's id, from the 督办 message"
    },
    "reason": {
      "type": "string",
      "minLength": 1,
      "maxLength": 300,
      "description": "Non-blank retry reason in user's language; ≤300 characters."
    },
    "launcher": {
      "type": "string",
      "description": "optional: another launcher of that computer, as the 督办 message lists"
    },
    "model": {
      "type": "string",
      "description": "with launcher: a model id (default: its own)"
    }
  }
}
```
