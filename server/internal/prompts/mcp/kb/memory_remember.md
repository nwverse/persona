Save a lasting fact, preference or correction when the owner asks. Project decisions and engineering rules default to shared with workers in that project. Use shared for general engineering rules that apply across projects. Personal notes default to private. Use private for sensitive information or when the owner requests privacy. Never share private information or credentials. Use id to revise a saved memory or operation_id to retry a new one.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["text"],
  "properties": {
    "text": { "type": "string" },
    "visibility": {"type": "string", "enum": ["private", "shared", "assistant_only", "owner_only", "shared_with_workers"]},
    "title": {"type": "string"},
    "id": {"type": "string"},
    "operation_id": {"type": "string"}
  }
}
```
