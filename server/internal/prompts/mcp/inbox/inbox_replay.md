On explicit request, recover 1-10 exact om_ IDs from one oc_ chat over up to one hour (RFC3339). Inbox routing includes main-chat bot handoff. No Lark sends or global cursor changes. read_only=true reads retained items by latest message ID without fetching or replay.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["chat_id", "start", "end", "message_ids"],
  "properties": {
    "chat_id": {
      "type": "string"
    },
    "start": {
      "type": "string",
      "format": "date-time"
    },
    "end": {
      "type": "string",
      "format": "date-time"
    },
    "message_ids": {
      "type": "array",
      "minItems": 1,
      "maxItems": 10,
      "uniqueItems": true,
      "items": {
        "type": "string"
      }
    },
    "read_only": {
      "type": "boolean",
      "default": false
    }
  },
  "additionalProperties": false
}
```
