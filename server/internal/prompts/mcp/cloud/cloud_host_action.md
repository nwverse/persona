Act on the cloud server a computer is bound to; `action` must be one its host lists in cloud_hosts. `read` actions run at once (`snapshot_list` answers the snapshots); others first ask the user to approve on the phone, and a declined or unanswered card does nothing. `reconnect` with `start` reconnects the computer once its server runs. Linking a computer to a server is the user's to do in the app. `create` makes a new server from an offer of cloud_hosts with `offers` (give `provider`, `account`, `offer`): only an offer whose `cost` is `free` and that is not `blocked`; never retry a create whose outcome is unknown before reading cloud_hosts again. `delete` removes a server and everything on it for good (give `machine`, or `provider`, `account` and `instance`); the card tells the user what would be lost.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["action"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "computer id or name (every action but create)"
    },
    "action": {
      "type": "string",
      "enum": ["start", "stop", "reboot", "hard_reset", "force_stop", "sync_ip", "snapshot_list", "snapshot_create", "console", "custom", "create", "delete"]
    },
    "id": {
      "type": "string",
      "description": "the custom action's id (action custom)"
    },
    "name": {
      "type": "string",
      "description": "the new snapshot's name (snapshot_create) or the new server's (create)"
    },
    "extension": {
      "type": "string",
      "description": "the provider's extension, when two offer the same provider id"
    },
    "provider": {
      "type": "string",
      "description": "the provider id (create, or delete without machine)"
    },
    "account": {
      "type": "string",
      "description": "the provider's account (create, or delete without machine)"
    },
    "offer": {
      "type": "string",
      "description": "the offer id (create)"
    },
    "instance": {
      "type": "string",
      "description": "the server's id (delete without machine)"
    },
    "reconnect": {
      "type": "boolean",
      "description": "start only: reconnect the computer once it runs"
    }
  }
}
```
