Withdraw this chat's pending question, watch or approval by ID, including connector and settings cards. `message_send` requires a reason.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["interaction_id"],
  "properties": {
    "interaction_id": {"type": "string"},
    "reason": {"type": "string"}
  }
}
```
