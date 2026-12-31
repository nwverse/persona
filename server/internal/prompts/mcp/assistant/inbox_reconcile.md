Reconcile (mark done) or undo an Inbox item with optimistic version locking, an optional audit trail, a follow-up watermark check, and safety guards. Use `action: "done"` (default) when the matter is finished enough to close: supply `item_id`, the item's current `version`, and a concise `reason`. `evidence_url` or `evidence_ref` and an RFC 3339 `resolved_at` are optional; omit `resolved_at` to record the closure time now. When supplied, `resolved_at` must not be in the future and must be at or after the item's latest message time. Reconciliation fails closed if the item changed, an explicit `resolved_at` predates a newer update, a handling turn is active, a suggestion awaits confirmation, or the owner's response is still unjudged. If an external reply or promised follow-up is still owed, closure still succeeds and the result includes a `warning`; pass that reminder to the owner instead of claiming the conversation was fully answered. Use `action: "undo"` with `item_id` (and optional `reconcile_id` from the `undo` handle) to reopen a reconciled item.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["item_id"],
  "properties": {
    "action": {
      "type": "string",
      "enum": ["done", "undo"],
      "description": "Operation to perform: done (default) or undo"
    },
    "item_id": {
      "type": "string",
      "description": "Inbox item id"
    },
    "version": {
      "type": "string",
      "description": "Expected optimistic-lock version of the item (required for done)"
    },
    "reason": {
      "type": "string",
      "description": "Auditable single-line reason why the item is resolved (required for done)"
    },
    "evidence_url": {
      "type": "string",
      "description": "Optional auditable http(s) evidence URL proving resolution"
    },
    "evidence_ref": {
      "type": "string",
      "description": "Optional auditable single-line external reference proving resolution"
    },
    "resolved_at": {
      "type": "string",
      "description": "Optional RFC 3339 timestamp when resolution occurred; defaults to now and, when supplied, must be at or after the item's latest message timestamp"
    },
    "reconcile_id": {
      "type": "string",
      "description": "Chain entry id returned in undo when reversing a specific reconciliation"
    }
  }
}
```
