{{if .Sota}}Find conversations by title, tag or last message; newest activity first, this one marked.{{else}}List your conversations, newest activity first: id, title, tags, last activity, main/running/this marks, last-message gist. Find one here before acting on it.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "{{if .Sota}}title or last message{{else}}title or last message, any case{{end}}"
    },
    "tag": {
      "type": "string",
      "description": "exact tag"
    },
    "include_archived": {
      "type": "boolean",
      "description": "include archived"
    },
    "former_main": {
      "type": "boolean",
      "description": "{{if .Sota}}Main chat only: replaced main chats, newest first (max 10).{{else}}Main chat only: main chats replaced by Clear context or New main chat, newest first (max 10). IDs and times only; conversation_read if needed.{{end}}"
    },
    "limit": {
      "type": "integer",
      "description": "default 30, max 100"
    }
  }
}
```
