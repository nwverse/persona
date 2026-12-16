{{if .Sota}}Find Persona conversations by title, tags, or last message. Results give IDs in newest activity order and mark this conversation.{{else}}Find Persona chats by title, last message or tag. Newest first with IDs, status and previews. Current chat marked. Set scope=space with a space slug.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "case-insensitive match on title or last message"
    },
    "tag": {
      "type": "string",
      "description": "exact tag to match"
    },
    "include_archived": {
      "type": "boolean",
      "description": "include archived conversations (marked as such)"
    },
    "former_main": {
      "type": "boolean",
      "description": "Main chat only: main chats replaced by Clear context or New main chat, newest first (max 10). IDs and times only; conversation_read if needed."
    },
    "limit": {
      "type": "integer",
      "description": "default 30, max 100"
    },
    "scope": {
      "type": "string",
      "enum": [
        "own",
        "space",
        "main",
        "all"
      ]
    },
    "space": {
      "type": "string"
    }
  }
}
```
