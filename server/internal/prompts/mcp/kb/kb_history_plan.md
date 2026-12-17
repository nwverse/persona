Show/change a source's history import. Selection follows daily ingestion; `set` also changes daily rules. Without `set`/`back_days`, refresh and list chats by size with ids/settings. `set` uses id or unique exact name; `read:false` skips, `read:true,store:true` keeps all (days/rules), `read:true,store:false` keeps own messages/mentions, `reset:true` restores rules. Ambiguous names are refused. `back_days` bounds history; null keeps rule retention. Reading more needs kb_history_resume approval again; reading less does not. Listing/setting never starts import: show the list, apply named exceptions, show the result, and call kb_history_resume only after the user says start. Needs `kb.history.enabled`.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "source": {
      "type": "string",
      "description": "connector id from kb.history.sources; omitted: every configured source (required with set or back_days)"
    },
    "set": {
      "type": "array",
      "description": "per-chat settings to change, all or none",
      "items": {
        "type": "object",
        "required": ["chat"],
        "properties": {
          "chat": {
            "type": "string",
            "description": "the chat's id, or its exact name"
          },
          "read": {
            "type": "boolean",
            "description": "false: never read it (required unless reset)"
          },
          "store": {
            "type": "boolean",
            "description": "true: keep the whole chat; false: only the user's messages and mentions"
          },
          "days": {
            "type": ["integer", "null"],
            "description": "with store: how many days its lines are kept (null: as the rules say)"
          },
          "reset": {
            "type": "boolean",
            "description": "remove the chat's setting: the rules decide again"
          }
        }
      }
    },
    "back_days": {
      "type": ["integer", "null"],
      "description": "how many days back the import goes for this source; null: as far as the rules keep messages"
    }
  }
}
```
