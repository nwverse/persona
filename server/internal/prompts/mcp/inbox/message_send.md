Send IM text (group/DM/reply/thread), not via CLI/ask_user. Uses owner approval or plain oc_ bot-group grant; never auto-switches identity. Reuse idempotency_key on retries; verify uncertain delivery.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "channel": { "type": "string" },
    "target": { "type": "string", "description": "oc_/ou_/feedId; resolve first." },
    "text": { "type": "string", "minLength": 1, "description": "Max 16000 UTF-8 bytes." },
    "reply_to": { "type": "string" },
    "reply_in_thread": { "type": "boolean" },
    "source_account": { "type": "string" },
    "idempotency_key": { "type": "string", "minLength": 1, "maxLength": 200 }
  },
  "required": ["channel", "target", "text", "idempotency_key"],
  "additionalProperties": false
}
```
