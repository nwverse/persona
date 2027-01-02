{{if .Sota}}Agent IDs, waits. Let ultracode work.{{else}}List Agents by state with machine, session_id, project, title, latest message/update, launcher, usage_limit (resets_at if known, use agent_switch) and ultracode (on: multi-agent, wait without nudging, absent: unknown). Done/muted show known conclusions. Default: head, tail and launcher health (9000 bytes). Page in order with contiguous=true and offset/limit.

Answer by interaction_id via interaction_answer. Approve in the app.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "properties": {
    "state": {
      "type": "string",
      "enum": ["active", "needs_you", "user_needs_you", "working", "unread", "idle", "done", "muted", "archived", "all"],
      "description": "{{if .Sota}}active=needs_you+working+unread; user_needs_you=badge; done=24h.{{else}}needs_you: all waits, even supervisor-held. user_needs_you: badge incl. terminal waits, folds children, excludes held-only, quiet and muted. active (default): needs_you+working+unread (finished unseen). done: last 24h. all includes archived.{{end}}"
    },
    "machine": {
      "type": "string"
    },
    "query": {
      "type": "string"{{if not .Sota}},
      "description": "filter by title / project / directory"{{end}}
    },
    "limit": {
      "type": "integer"
    },
    "offset": {
      "type": "integer"
    },
    "contiguous": {
      "type": "boolean"
    },
    "max_bytes": {
      "type": "integer",
      "default": 9000
    }
  }
}
```
