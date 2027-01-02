Withdraw this chat's pending question, watch or approval by ID, including connector and settings cards. Supply a reason for `message_send`. Cannot undo a decision.{{template "shared/mcp_language" .}}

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
