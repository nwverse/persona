Send email after phone approval (clear subject, text, optional html). Replies: set in_reply_to to original Message-ID and append it to space-separated references. attachments: same-account mail_read parts; confirm files and all recipients separately; never retry an uncertain send. Use verified names/links, plain words over raw IDs/enums (if unnamed, role + ID once; never invent names).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "account_id": {"type": "string"},
    "to": {"$ref": "#/$defs/addrs"},
    "cc": {"$ref": "#/$defs/addrs"},
    "bcc": {"$ref": "#/$defs/addrs"},
    "attachments": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "account_id": {"type": "string"},
          "mailbox": {"type": "string"},
          "uid": {"type": "integer", "minimum": 1},
          "attachment_id": {"type": "string"},
          "filename": {"type": "string"}
        },
        "required": ["account_id", "mailbox", "uid", "attachment_id", "filename"],
        "additionalProperties": false
      }
    },
    "subject": {"type": "string"},
    "text": {"type": "string"},
    "html": {"type": "string"},
    "in_reply_to": {"type": "string"},
    "references": {"type": "string"}
  },
  "required": ["account_id", "to", "subject", "text"],
  "$defs": {
    "addrs": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string"},
          "email": {"type": "string"}
        },
        "required": ["email"]
      }
    }
  },
  "additionalProperties": false
}
```
