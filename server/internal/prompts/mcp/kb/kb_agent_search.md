Search owner-shared project archive notes, timeline notes and topic knowledge for a case-insensitive literal query. A missing scope searches both projects and topics. Use returned paths with kb_agent_read. A truncated result covers only part of the collection.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["query"],
  "properties": {
    "query": {"type": "string"},
    "scope": {"type": "string", "enum": ["projects", "topics"]}
  }
}
```
