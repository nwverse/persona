{{if .Sota}}Finish a supervision wake-up: silent if nothing to show, or user quietly (shown cannot become silent). After silent, output one short closing sentence restating summary, then stop; never empty (Gemini/Antigravity error; folded, not pushed).{{else}}Finish a supervision wake-up (not normal chats). For visibility="silent", summarize; then output one short closing sentence and stop — never empty (Gemini/Antigravity error; folded, not pushed). visibility="user" shows quietly; notify_user/ask_user/task_review cards promote it and cannot revert to silent.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": ["visibility", "summary"],
  "properties": {
    "visibility": {"type": "string", "enum": ["silent", "user"]},
    "summary": {"type": "string", "minLength": 1, "maxLength": 1000}
  },
  "additionalProperties": false
}
```
