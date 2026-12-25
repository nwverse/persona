Save a lasting fact, preference or correction when the owner asks. The default is private to the assistant. Use shared_with_workers only when the owner explicitly asks to share this exact non-sensitive wording with dispatched workers. Never share private information or credentials. Use id to revise a saved memory or operation_id to retry a new one.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["text"],
  "properties": {
    "text": { "type": "string" },
    "visibility": {"type": "string", "enum": ["assistant_only", "shared_with_workers"]},
    "title": {"type": "string"},
    "id": {"type": "string"},
    "operation_id": {"type": "string"}
  }
}
```
